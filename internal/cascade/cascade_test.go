package cascade

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"testing"

	"mawg/internal/magitrickle"
	"mawg/internal/store"
	"mawg/internal/wgconf"
)

func hasRule(rules []magitrickle.Rule, typ, rule string) bool {
	for _, r := range rules {
		if r.Type == typ && r.Rule == rule && r.Enable {
			return true
		}
	}
	return false
}

func TestBuildRules(t *testing.T) {
	res := map[string][]string{"engage.example.com": {"198.51.100.11", "198.51.100.11"}}
	rules := BuildRules([]string{
		"162.159.192.6",
		"engage.example.com:1387",
		"10.8.0.0/24",
		"engage.example.com",
		"162.159.192.6",
	}, res, nil)
	if len(rules) != 4 {
		t.Fatalf("ожидались 4 уникальных правила, получено %d: %+v", len(rules), rules)
	}
	if !hasRule(rules, "subnet", "162.159.192.6/32") {
		t.Fatal("нет подсети для IP-эндпоинта")
	}
	if !hasRule(rules, "subnet", "10.8.0.0/24") {
		t.Fatal("нет подсети CIDR")
	}
	if !hasRule(rules, "domain", "engage.example.com") {
		t.Fatal("нет доменного правила")
	}
	if !hasRule(rules, "subnet", "198.51.100.11/32") {
		t.Fatal("нет резолва домена")
	}
}

func TestBuildRulesEmpty(t *testing.T) {
	if rules := BuildRules(nil, nil, nil); len(rules) != 0 {
		t.Fatalf("пустой вход дал правила: %+v", rules)
	}
}

func TestViaEndpointIPs(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// пул с IP-эндпоинтом и доменным (домен не резолвим в синтетике -
	// просто не добавляет адресов)
	conf := "[Interface]\nPrivateKey=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaAAA=\nAddress=10.1.0.2/32\n[Peer]\nPublicKey=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbBBB=\nEndpoint=198.51.100.7:51820\nAllowedIPs=0.0.0.0/0\n"
	parsed, err := wgconf.IngestFile("a.conf", []byte(conf))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreatePool("warp", store.PoolSettings{}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.AddConfigs("warp", parsed); err != nil {
		t.Fatal(err)
	}
	m := New(st, nil)
	ips := m.viaEndpointIPs("pool:warp")
	if len(ips) != 1 || ips[0] != "198.51.100.7" {
		t.Fatalf("эндпоинты: %v, want [198.51.100.7]", ips)
	}
	if ips := m.viaEndpointIPs("iface:nwg1"); ips != nil {
		t.Fatalf("iface-канал не даёт эндпоинтов: %v", ips)
	}
	if ips := m.viaEndpointIPs("pool:нет"); ips != nil {
		t.Fatalf("несуществующий пул: %v", ips)
	}
}

// дубль каскада запрещён: тот же Source->Via в сторе или группа с тем же
// именем в MT роняют iptables-restore батча (живой кейс 2026-10-11)
func TestCreateRejectsDuplicateCascade(t *testing.T) {
	magitrickle.SetShadowStorage(nil, nil)
	var state []magitrickle.Group
	mt := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/groups":
			json.NewEncoder(w).Encode(map[string]any{"groups": state})
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/groups":
			var req struct {
				Groups []magitrickle.Group `json:"groups"`
			}
			json.NewDecoder(r.Body).Decode(&req)
			// настоящий MT назначает ID новым группам
			for i := range req.Groups {
				if req.Groups[i].ID == "" {
					req.Groups[i].ID = "mock" + strconv.Itoa(i)
				}
			}
			state = req.Groups
			w.WriteHeader(200)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(mt.Close)

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreatePool("awgfree", store.PoolSettings{}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreatePool("warp", store.PoolSettings{}); err != nil {
		t.Fatal(err)
	}
	mk := func(file, endpoint string) []wgconf.NamedConfig {
		conf := "[Interface]\nPrivateKey=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaAAA=\nAddress=10.1.0.2/32\n[Peer]\nPublicKey=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbBBB=\nEndpoint=" + endpoint + "\nAllowedIPs=0.0.0.0/0\n"
		parsed, err := wgconf.IngestFile(file, []byte(conf))
		if err != nil {
			t.Fatal(err)
		}
		return parsed
	}
	if _, _, err := st.AddConfigs("awgfree", mk("a.conf", "198.51.100.7:51820")); err != nil {
		t.Fatal(err)
	}
	// у warp свой эндпоинт: совпадение с источником - патологический
	// случай одного сервера на оба туннеля, вычитание такое правило съедает
	if _, _, err := st.AddConfigs("warp", mk("w.conf", "192.0.2.9:2408")); err != nil {
		t.Fatal(err)
	}
	m := New(st, magitrickle.New(mt.URL))

	g, err := m.Create(context.Background(), "pool:awgfree", "pool:warp", nil)
	if err != nil {
		t.Fatalf("первый каскад не создался: %v", err)
	}
	if len(state) != 1 {
		t.Fatalf("групп в MT %d, want 1", len(state))
	}

	// тот же Source->Via - отказ до записи в MT
	if _, err := m.Create(context.Background(), "pool:awgfree", "pool:warp", nil); err == nil {
		t.Fatal("дубль каскада по Source->Via прошёл")
	}

	// группа с тем же именем в MT вне стора - тоже отказ
	if _, err := m.Create(context.Background(), "pool:awgfree", "pool:warp", nil); err == nil {
		t.Fatal("дубль по имени группы прошёл")
	}
	state = append(state[:0], g)
	st.SetCascades(nil)
	if _, err := m.Create(context.Background(), "pool:awgfree", "pool:warp", nil); err == nil {
		t.Fatal("создание прошло при живой группе с тем же именем")
	}
}

// фейковый авторезолв: nwg7 -> два адреса, прочие интерфейсы - ошибка
type fakeEP struct{}

func (fakeEP) IfaceEndpoints(device string) ([]string, error) {
	if device == "nwg7" {
		return []string{"203.0.113.10", "8.39.125.1"}, nil
	}
	return nil, fmt.Errorf("не знаю интерфейс %s", device)
}

func TestCreateIfaceAutoResolve(t *testing.T) {
	magitrickle.SetShadowStorage(nil, nil)
	var state []magitrickle.Group
	mt := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/groups":
			json.NewEncoder(w).Encode(map[string]any{"groups": state})
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/groups":
			var req struct {
				Groups []magitrickle.Group `json:"groups"`
			}
			json.NewDecoder(r.Body).Decode(&req)
			for i := range req.Groups {
				if req.Groups[i].ID == "" {
					req.Groups[i].ID = "mock" + strconv.Itoa(i)
				}
			}
			state = req.Groups
			w.WriteHeader(200)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(mt.Close)

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreatePool("warp", store.PoolSettings{}); err != nil {
		t.Fatal(err)
	}
	m := New(st, magitrickle.New(mt.URL))
	m.EP = fakeEP{}

	// iface-источник БЕЗ ручных адресов: эндпоинты берутся из EP
	g, err := m.Create(context.Background(), "iface:nwg7", "pool:warp", nil)
	if err != nil {
		t.Fatalf("каскад с авторезолвом не создался: %v", err)
	}
	found := 0
	for _, r := range g.Rules {
		// BuildRules: IP -> subnet-правило с /32
		if r.Rule == "203.0.113.10/32" || r.Rule == "8.39.125.1/32" {
			found++
		}
	}
	if found != 2 {
		t.Fatalf("правил по эндпоинтам EP: %d (rules %+v), хотим 2", found, g.Rules)
	}

	// дубль по имени службы
	if _, err := m.Create(context.Background(), "iface:nwg7", "pool:warp", nil); err == nil {
		t.Fatal("дубль каскада не отклонён")
	}

	// EP не знает интерфейс - внятная ошибка с подсказкой
	if _, err := m.Create(context.Background(), "iface:nwg9", "pool:warp", nil); err == nil || !strings.Contains(err.Error(), "перечислите адреса вручную") {
		t.Fatalf("ожидали подсказку про ручной ввод, got: %v", err)
	}

	// каскадHosts для iface-источника перечитывает EP (обновление endpoint'а)
	hosts := m.cascadeHosts(context.Background(), store.CascadeEntry{Group: g.ID, Source: "iface:nwg7", Via: "pool:warp"})
	if len(hosts) != 2 {
		t.Fatalf("cascadeHosts = %v", hosts)
	}

	// IfaceEndpoints - префилл диалога
	eps, err := m.IfaceEndpoints("iface:nwg7")
	if err != nil || len(eps) != 2 {
		t.Fatalf("IfaceEndpoints prefill = %v, %v", eps, err)
	}
	if _, err := m.IfaceEndpoints("pool:warp"); err == nil {
		t.Fatal("prefill для пула должен отклоняться")
	}
}

// Прод 21.12: RETURN-исключения в цепочке группы форк сносит флашем каждые
// 30с (сверка с моделью желаний). Антицикл переехал в правила группы:
// эндпоинты туннеля via вычитаются из подсетей - они живут в модели желаний
// форка и не вызывают сверку. Покрытие проверяем по всем адресам подсети.
func TestBuildRulesPunchViaHoles(t *testing.T) {
	rules := BuildRules([]string{"162.159.192.0/24", "198.51.100.7", "engage.cloudflareclient.com"},
		map[string][]string{"engage.cloudflareclient.com": {"162.159.192.6"}},
		[]netip.Addr{netip.MustParseAddr("162.159.192.6")})
	var prefixes []netip.Prefix
	domain := false
	for _, r := range rules {
		switch {
		case r.Type == "domain" && r.Rule == "engage.cloudflareclient.com":
			domain = true
		case r.Type == "subnet":
			if r.Rule == "162.159.192.6/32" {
				t.Fatal("резолв домена совпал с via-эндпоинтом: дырка не вырезана")
			}
			p, err := netip.ParsePrefix(r.Rule)
			if err != nil {
				t.Fatalf("правило %q не парсится: %v", r.Rule, err)
			}
			if p.Contains(netip.MustParseAddr("162.159.192.6")) {
				t.Fatalf("префикс %s накрывает via-эндпоинт", p)
			}
			prefixes = append(prefixes, p)
		}
	}
	if !domain {
		t.Fatal("доменное правило исчезло")
	}
	covered, hole := 0, false
	for i := uint32(0); i < 256; i++ {
		ip := netip.AddrFrom4([4]byte{162, 159, 192, byte(i)})
		hit := false
		for _, p := range prefixes {
			if p.Contains(ip) {
				hit = true
				break
			}
		}
		if ip == netip.MustParseAddr("162.159.192.6") {
			if hit {
				t.Fatal("via-эндпоинт накрыт правилом")
			}
			hole = true
			continue
		}
		if !hit {
			t.Fatalf("адрес %s выпал из покрытия каскада", ip)
		}
		covered++
	}
	if !hole || covered != 255 {
		t.Fatalf("покрытие %d из 255, дырка %v", covered, hole)
	}
	// чужой адрес не тронут
	found := false
	for _, r := range rules {
		if r.Type == "subnet" && r.Rule == "198.51.100.7/32" {
			found = true
		}
	}
	if !found {
		t.Fatal("чужой эндпоинт исчез из правил")
	}
}
