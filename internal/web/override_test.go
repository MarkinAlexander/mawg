package web

// Тесты IP Override (§14-§15 ТЗ переноса): разбор импорта sing-box и
// групповые endpoints поверх фейкового API MagiTrickle. Исполнительная
// часть - на стороне MT, MAWG только муттирует Group.IpOverride: здесь
// проверяются валидация до отправки, гейт версии, отсутствие конфликта
// CIDR между группами (§9.2) и единственность ответа импорта (старый
// пуловой хендлер писал JSON дважды - writeJSON + syncRelay).

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"mawg/internal/magitrickle"
	"mawg/internal/platform/fake"
	"mawg/internal/rotator"
	"mawg/internal/store"
)

func decodeRaw(t *testing.T, body string) []map[string]json.RawMessage {
	t.Helper()
	var raw []map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &raw); err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestParseSingboxRules(t *testing.T) {
	ok := `[{"ip_cidr":["149.154.175.100/32"],"action":"route-options","override_address":"2001:b28:f23d:f003::a"}]`
	rules, err := parseSingboxRules(decodeRaw(t, ok))
	if err != nil || len(rules) != 1 || rules[0].Target != "2001:b28:f23d:f003::a" {
		t.Fatalf("валидное правило: %v %v", rules, err)
	}

	bad := map[string]string{
		"неподдерживаемый параметр": `[{"ip_cidr":["1.2.3.4/32"],"override_address":"::1","strategy":"round-robin"}]`,
		"чужое действие":            `[{"ip_cidr":["1.2.3.4/32"],"action":"route","override_address":"::1"}]`,
		"неверный тип действия":     `[{"ip_cidr":["1.2.3.4/32"],"action":123,"override_address":"::1"}]`,
		"пустой ip_cidr":            `[{"ip_cidr":[],"override_address":"::1"}]`,
		"нет цели":                  `[{"ip_cidr":["1.2.3.4/32"]}]`,
	}
	for name, body := range bad {
		if _, err := parseSingboxRules(decodeRaw(t, body)); err == nil {
			t.Errorf("%s: ошибка не возвращена", name)
		}
	}
	if _, err := parseSingboxRules(nil); err == nil {
		t.Error("пустой список: ошибка не возвращена")
	}
}

func TestValidateOverrideRules(t *testing.T) {
	good := []magitrickle.OverrideRule{
		{Sources: []string{"149.154.175.100/32"}, Target: "2001:b28:f23d:f003::a"},
		{Sources: []string{"1.1.1.1", "8.8.8.0/24"}, Target: "93.184.216.100"},
	}
	if err := validateOverrideRules(good); err != nil {
		t.Fatalf("валидная таблица отклонена: %v", err)
	}
	bad := map[string][]magitrickle.OverrideRule{
		"пустые источники":  {{Sources: nil, Target: "::1"}},
		"ipv6-источник":     {{Sources: []string{"2001:db8::1/128"}, Target: "::1"}},
		"мусорный источник": {{Sources: []string{"мусор"}, Target: "::1"}},
		"нет цели":          {{Sources: []string{"1.1.1.1"}, Target: ""}},
		"мусорная цель":     {{Sources: []string{"1.1.1.1"}, Target: "не-адрес"}},
	}
	for name, rules := range bad {
		if err := validateOverrideRules(rules); err == nil {
			t.Errorf("%s: ошибка не возвращена", name)
		}
	}
}

// fakeMT - минимальный MagiTrickle: версия, чтение и bulk-запись списка
// групп (мутация MAWG идёт через GET+PUT, как в боевом клиенте).
type fakeMTOverrideAPI struct {
	mu       sync.Mutex
	groups   []magitrickle.Group
	rev      string
	putCalls int
	relay    magitrickle.RelayStatusRes
}

func (f *fakeMTOverrideAPI) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/version", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"version": f.rev})
	})
	mux.HandleFunc("/api/v1/groups", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch r.Method {
		case http.MethodGet:
			writeJSON(w, http.StatusOK, map[string]any{"groups": f.groups})
		case http.MethodPut:
			f.putCalls++
			var body struct {
				Groups []magitrickle.Group `json:"groups"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				writeErr(w, err)
				return
			}
			f.groups = body.Groups
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		default:
			http.Error(w, "method", http.StatusMethodNotAllowed)
		}
	})
	mux.HandleFunc("/api/v1/relay/status", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, f.relay)
	})
	return mux
}

func newOverrideTestServer(t *testing.T, rev string) (*httptest.Server, *fakeMTOverrideAPI) {
	t.Helper()
	// тень групп - пакетное состояние magitrickle: мутации этого теста
	// иначе «воскресили» бы g1/g2 в repairFromShadow последующих тестов
	// пакета (кейс poolrefs_test); сброс до и после - как в cascade-тестах
	magitrickle.SetShadowStorage(nil, nil)
	t.Cleanup(func() { magitrickle.SetShadowStorage(nil, nil) })
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fb := fake.New()
	mt := &fakeMTOverrideAPI{rev: rev, groups: []magitrickle.Group{
		{ID: "g1", Name: "Telegram", Interface: "nwg0", Enable: true},
		{ID: "g2", Name: "Other", Interface: "nwg1", Enable: true},
	}}
	mtTS := httptest.NewServer(mt.handler())
	t.Cleanup(mtTS.Close)
	client := magitrickle.New(mtTS.URL)
	e := rotator.New(st, fb, client)
	srv := New(st, e, fb, client, "test", nil)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts, mt
}

// payload mt/groups несёт ipv6Status группы: для группы с v6-целями
// привязки на интерфейсе без v6-маршрутов - not_configured (чип
// «привязка деактивирована» строится на этом поле, слово владельца
// 17.12.2026)
func TestMtGroupsPayloadCarriesIPv6Status(t *testing.T) {
	ts, mt := newOverrideTestServer(t, "0.8.2-rev27-mawg-dev")
	mt.mu.Lock()
	mt.groups[0].IpOverride = &magitrickle.GroupOverride{Enabled: true, Rules: []magitrickle.OverrideRule{{
		Sources: []string{"149.154.175.100/32"}, Target: "2001:4860:4860::8888",
	}}}
	mt.mu.Unlock()

	resp, err := http.Get(ts.URL + "/api/v1/mt/groups")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out struct {
		Groups []struct {
			ID         string `json:"id"`
			Ipv6Status string `json:"ipv6Status"`
		} `json:"groups"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if len(out.Groups) != 2 {
		t.Fatalf("groups = %d, хочу 2", len(out.Groups))
	}
	if out.Groups[0].ID != "g1" {
		t.Fatalf("первая группа %q, хочу g1", out.Groups[0].ID)
	}
	if out.Groups[0].Ipv6Status != rotator.IPv6StatusNotConfigured {
		t.Fatalf("ipv6Status группы с v6-целями = %q, хочу %q (фейк без v6-маршрутов)", out.Groups[0].Ipv6Status, rotator.IPv6StatusNotConfigured)
	}
	if out.Groups[1].Ipv6Status == "" {
		t.Fatal("ipv6Status отсутствует в payload у группы без привязки")
	}
}

func TestRelayStatusProxyPreservesActiveIPv6Connection(t *testing.T) {	ts, mt := newOverrideTestServer(t, "0.8.2-rev27-mawg-dev")
	mt.relay = magitrickle.RelayStatusRes{
		Running: true,
		Active:  1,
		Groups: []magitrickle.RelayGroupStatus{{
			GroupID: "g1",
			Active:  1,
			Connections: []magitrickle.RelayConnectionStatus{{
				Original: "192.0.2.1:443",
				Target:   "[2606:4700:4700::1111]:443",
				Device:   "warpv6",
				Family:   "ipv6",
			}},
		}},
	}
	code, body := httpDo(t, ts.URL, "GET", "/api/v1/relay/status", "")
	if code != http.StatusOK {
		t.Fatalf("relay status: %d %s", code, body)
	}
	var got magitrickle.RelayStatusRes
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("relay status JSON: %v", err)
	}
	if len(got.Groups) != 1 || len(got.Groups[0].Connections) != 1 {
		t.Fatalf("connection details dropped by MAWG proxy: %+v", got)
	}
	conn := got.Groups[0].Connections[0]
	if conn.Family != "ipv6" || conn.Device != "warpv6" || conn.Target != "[2606:4700:4700::1111]:443" {
		t.Fatalf("wrong proxied connection: %+v", conn)
	}
}

func TestOverridePutCombinesCoverageSubnetsInOneGroupWrite(t *testing.T) {
	ts, mt := newOverrideTestServer(t, "0.8.2-rev27-mawg-dev")
	body := `{"enabled":true,"rules":[{"sources":["149.154.175.100/32"],"target":"2001:b28:f23d:f003::a"}],"addGroupSubnets":["149.154.175.100/32"]}`
	if code, raw := httpDo(t, ts.URL, "PUT", "/api/v1/mt/groups/g1/override", body); code != http.StatusOK {
		t.Fatalf("combined override PUT: %d %s", code, raw)
	}
	mt.mu.Lock()
	group, putCalls := mt.groups[0], mt.putCalls
	mt.mu.Unlock()
	if putCalls != 1 {
		t.Fatalf("expected one atomic group write, got %d", putCalls)
	}
	if group.IpOverride == nil || !group.IpOverride.Enabled || len(group.IpOverride.Rules) != 1 {
		t.Fatalf("override missing from group write: %+v", group.IpOverride)
	}
	if len(group.Rules) != 1 || group.Rules[0].Type != "subnet" || group.Rules[0].Rule != "149.154.175.100/32" {
		t.Fatalf("coverage subnet missing from same group write: %+v", group.Rules)
	}
}

func TestOverridePutRejectsCoverageSubnetsWhenOverrideIsDisabled(t *testing.T) {
	ts, mt := newOverrideTestServer(t, "0.8.2-rev27-mawg-dev")
	body := `{"enabled":false,"rules":[],"addGroupSubnets":["149.154.175.100/32"]}`
	if code, raw := httpDo(t, ts.URL, "PUT", "/api/v1/mt/groups/g1/override", body); code != http.StatusBadRequest {
		t.Fatalf("disabled coverage PUT: %d %s", code, raw)
	}
	mt.mu.Lock()
	group, putCalls := mt.groups[0], mt.putCalls
	mt.mu.Unlock()
	if putCalls != 0 || len(group.Rules) != 0 || group.IpOverride != nil {
		t.Fatalf("invalid disabled update mutated MT: writes=%d group=%+v", putCalls, group)
	}
}

func TestOverrideImportPreviewDoesNotMutateGroup(t *testing.T) {
	ts, mt := newOverrideTestServer(t, "0.8.2-rev27-mawg-dev")
	imp := `[{"ip_cidr":["149.154.175.100/32"],"action":"route-options","override_address":"2001:b28:f23d:f003::a"}]`
	code, raw := httpDo(t, ts.URL, "POST", "/api/v1/mt/groups/g1/override/import?preview=true", imp)
	if code != http.StatusOK {
		t.Fatalf("preview: %d %s", code, raw)
	}
	var got struct {
		Imported int                        `json:"imported"`
		Rules    []magitrickle.OverrideRule `json:"rules"`
	}
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatal(err)
	}
	if got.Imported != 1 || len(got.Rules) != 1 {
		t.Fatalf("preview result: %+v", got)
	}
	mt.mu.Lock()
	group, putCalls := mt.groups[0], mt.putCalls
	mt.mu.Unlock()
	if putCalls != 0 || group.IpOverride != nil {
		t.Fatalf("preview mutated MT: putCalls=%d override=%+v", putCalls, group.IpOverride)
	}
}

func TestOverrideImportPreviewRejectsUnknownGroup(t *testing.T) {
	ts, mt := newOverrideTestServer(t, "0.8.2-rev27-mawg-dev")
	imp := `[{"ip_cidr":["149.154.175.100/32"],"action":"route-options","override_address":"2001:b28:f23d:f003::a"}]`
	code, raw := httpDo(t, ts.URL, "POST", "/api/v1/mt/groups/missing/override/import?preview=true", imp)
	if code != http.StatusNotFound {
		t.Fatalf("preview for unknown group: %d %s, want 404", code, raw)
	}
	mt.mu.Lock()
	putCalls := mt.putCalls
	mt.mu.Unlock()
	if putCalls != 0 {
		t.Fatalf("unknown-group preview mutated MT: putCalls=%d", putCalls)
	}
}

func TestGroupOverrideEndpoints(t *testing.T) {
	ts, mt := newOverrideTestServer(t, "0.8.2-rev27-mawg-dev")

	// сохранение правил группы
	body := `{"enabled":true,"rules":[{"sources":["149.154.167.151/32"],"target":"2001:67c:4e8:f002::b"}]}`
	req, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/v1/mt/groups/g1/override", strings.NewReader(body))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT override: %d", resp.StatusCode)
	}

	// чтение: правило на месте, включено; вторая группа не тронута
	gresp, err := http.Get(ts.URL + "/api/v1/mt/groups/g1/override")
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Enabled    bool                       `json:"enabled"`
		Rules      []magitrickle.OverrideRule `json:"rules"`
		IPv6Status string                     `json:"ipv6Status"`
	}
	json.NewDecoder(gresp.Body).Decode(&got)
	gresp.Body.Close()
	if !got.Enabled || len(got.Rules) != 1 || got.Rules[0].Target != "2001:67c:4e8:f002::b" || got.IPv6Status != "not_configured" {
		t.Fatalf("GET override: %+v", got)
	}
	mt.mu.Lock()
	if mt.groups[1].IpOverride != nil {
		t.Fatalf("правка g1 затронула IpOverride g2: %+v", mt.groups[1].IpOverride)
	}
	mt.mu.Unlock()

	// та же таблица во ВТОРОЙ группе - не конфликт: глобального запрета
	// пересечения CIDR между группами нет (§9.2), у групп есть приоритеты
	// и ограничения по источникам
	conflict := `{"enabled":true,"rules":[{"sources":["149.154.167.151/32"],"target":"2001:67c:4e8:f002::b"}]}`
	creq, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/v1/mt/groups/g2/override", strings.NewReader(conflict))
	cresp, err := http.DefaultClient.Do(creq)
	if err != nil {
		t.Fatal(err)
	}
	cresp.Body.Close()
	if cresp.StatusCode != http.StatusOK {
		t.Fatalf("пересечение CIDR между группами должно быть разрешено, получен %d", cresp.StatusCode)
	}

	// битая таблица отклоняется до мутации (быстрая локальная валидация)
	badReq, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/v1/mt/groups/g1/override",
		strings.NewReader(`{"enabled":true,"rules":[{"sources":["2001:db8::1/128"],"target":"::1"}]}`))
	badResp, err := http.DefaultClient.Do(badReq)
	if err != nil {
		t.Fatal(err)
	}
	badResp.Body.Close()
	if badResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("битая таблица должна отклоняться, получен %d", badResp.StatusCode)
	}

	// импорт sing-box JSON: заменяет таблицу, включает функцию, ответ один
	imp := `[{"ip_cidr":["149.154.175.100/32"],"action":"route-options","override_address":"2001:b28:f23d:f003::a"}]`
	iresp, err := http.Post(ts.URL+"/api/v1/mt/groups/g1/override/import", "application/json", strings.NewReader(imp))
	if err != nil {
		t.Fatal(err)
	}
	var imported struct {
		Saved    bool `json:"saved"`
		Imported int  `json:"imported"`
	}
	json.NewDecoder(iresp.Body).Decode(&imported)
	iresp.Body.Close()
	if iresp.StatusCode != http.StatusOK || !imported.Saved || imported.Imported != 1 {
		t.Fatalf("импорт: %d %+v", iresp.StatusCode, imported)
	}
	gresp2, err := http.Get(ts.URL + "/api/v1/mt/groups/g1/override")
	if err != nil {
		t.Fatal(err)
	}
	var got2 struct {
		Enabled bool                       `json:"enabled"`
		Rules   []magitrickle.OverrideRule `json:"rules"`
	}
	json.NewDecoder(gresp2.Body).Decode(&got2)
	gresp2.Body.Close()
	if !got2.Enabled || len(got2.Rules) != 1 || got2.Rules[0].Sources[0] != "149.154.175.100/32" {
		t.Fatalf("после импорта: %+v", got2)
	}

	// relay status проксируется с MT
	sresp, err := http.Get(ts.URL + "/api/v1/relay/status")
	if err != nil {
		t.Fatal(err)
	}
	sresp.Body.Close()
	if sresp.StatusCode != http.StatusOK {
		t.Fatalf("relay status: %d", sresp.StatusCode)
	}
}

func TestGroupOverrideDraftLifecycle(t *testing.T) {
	ts, mt := newOverrideTestServer(t, "0.8.2-rev27-mawg-dev")
	if code, raw := httpDo(t, ts.URL, "POST", "/api/v1/mt/autosave", `{"enable":false}`); code != http.StatusOK {
		t.Fatalf("autosave off: %d %s", code, raw)
	}

	body := `{"enabled":false,"rules":[{"sources":["149.154.175.100/32"],"target":"2001:b28:f23d:f003::a"}]}`
	if code, raw := httpDo(t, ts.URL, "PUT", "/api/v1/mt/groups/g1/override", body); code != http.StatusOK {
		t.Fatalf("draft override PUT: %d %s", code, raw)
	}

	// Черновик виден панели, но MT ещё не менялся; выключенное состояние
	// не должно выбрасывать сохранённые правила.
	code, raw := httpDo(t, ts.URL, "GET", "/api/v1/mt/groups/g1/override", "")
	if code != http.StatusOK {
		t.Fatalf("draft override GET: %d %s", code, raw)
	}
	var got struct {
		Enabled bool                       `json:"enabled"`
		Rules   []magitrickle.OverrideRule `json:"rules"`
	}
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatal(err)
	}
	if got.Enabled || len(got.Rules) != 1 || got.Rules[0].Target != "2001:b28:f23d:f003::a" {
		t.Fatalf("черновик override: %+v", got)
	}
	mt.mu.Lock()
	unchanged := mt.groups[0].IpOverride == nil
	mt.mu.Unlock()
	if !unchanged {
		t.Fatal("override дошёл до MT при выключенном автосохранении")
	}

	if code, raw := httpDo(t, ts.URL, "POST", "/api/v1/mt/apply-draft", ""); code != http.StatusOK {
		t.Fatalf("apply disabled override: %d %s", code, raw)
	}
	mt.mu.Lock()
	appliedDisabled := mt.groups[0].IpOverride
	mt.mu.Unlock()
	if appliedDisabled == nil || appliedDisabled.Enabled || len(appliedDisabled.Rules) != 1 {
		t.Fatalf("выключенный override не применён с правилами: %+v", appliedDisabled)
	}

	// Повторная правка и отмена оставляют ранее сохранённое выключенное
	// состояние и его правила.
	enabledBody := `{"enabled":true,"rules":[{"sources":["149.154.175.100/32"],"target":"2001:b28:f23d:f003::a"}]}`
	if code, raw := httpDo(t, ts.URL, "PUT", "/api/v1/mt/groups/g1/override", enabledBody); code != http.StatusOK {
		t.Fatalf("draft override re-enable: %d %s", code, raw)
	}
	if code, raw := httpDo(t, ts.URL, "POST", "/api/v1/mt/discard-draft", ""); code != http.StatusOK {
		t.Fatalf("discard: %d %s", code, raw)
	}
	code, raw = httpDo(t, ts.URL, "GET", "/api/v1/mt/groups/g1/override", "")
	if code != http.StatusOK {
		t.Fatalf("GET after discard: %d %s", code, raw)
	}
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatal(err)
	}
	if got.Enabled || len(got.Rules) != 1 {
		t.Fatalf("discard не восстановил сохранённый override: %+v", got)
	}

	// Импорт также идёт в тот же черновик и до apply не меняет MT.
	imp := `[{"ip_cidr":["149.154.175.100/32"],"action":"route-options","override_address":"2001:b28:f23d:f003::a"}]`
	if code, raw := httpDo(t, ts.URL, "POST", "/api/v1/mt/groups/g1/override/import", imp); code != http.StatusOK {
		t.Fatalf("draft override import: %d %s", code, raw)
	}
	if code, raw := httpDo(t, ts.URL, "POST", "/api/v1/mt/apply-draft", ""); code != http.StatusOK {
		t.Fatalf("apply: %d %s", code, raw)
	}
	mt.mu.Lock()
	applied := mt.groups[0].IpOverride
	mt.mu.Unlock()
	if applied == nil || !applied.Enabled || len(applied.Rules) != 1 {
		t.Fatalf("override не применён из черновика: %+v", applied)
	}
}

func TestGroupOverrideUnsupportedMT(t *testing.T) {
	ts, mt := newOverrideTestServer(t, "0.8.2-rev26")

	// rev26: функция недоступна - явный отказ с пояснением, а не тихая
	// потеря поля и не отправка ipOverride в старый API (§15)
	req, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/v1/mt/groups/g1/override",
		strings.NewReader(`{"enabled":true,"rules":[{"sources":["1.1.1.1"],"target":"::1"}]}`))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Error string `json:"error"`
	}
	json.NewDecoder(resp.Body).Decode(&out)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(out.Error, "rev27") {
		t.Fatalf("rev26 должен отказывать с указанием rev27+, получен %d %+v", resp.StatusCode, out)
	}
	mt.mu.Lock()
	unchanged := mt.groups[0].IpOverride == nil
	mt.mu.Unlock()
	if !unchanged {
		t.Fatal("rev26: конфигурация не должна сохраняться на стороне MT")
	}
}
