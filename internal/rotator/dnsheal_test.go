package rotator

// Тесты самолечения dns-proxy MT: классификация трёхслойной пробы,
// поведение монитора при молчащих апстримах (рестарта нет, список
// дополняется страховыми по порогу и кулдауну).

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"mawg/internal/magitrickle"
	"mawg/internal/platform/fake"
	"mawg/internal/store"
)

// testDNSLayers - подменённые слои пробы: каждый отвечает заданным
// результатом, счётчики вызовов видны тесту.
type testDNSLayers struct {
	mu        sync.Mutex
	udp       bool
	dial      bool
	exchange  bool
	udpCalls  int
	dialCalls int
	exchCalls int
}

func stubDNSLayers(t *testing.T, s *testDNSLayers) {
	t.Helper()
	oldUDP, oldDial, oldExch := mtDNSUDPProbe, mtDNSTCPDial, mtDNSTCPExchange
	mtDNSUDPProbe = func() bool { s.mu.Lock(); defer s.mu.Unlock(); s.udpCalls++; return s.udp }
	mtDNSTCPDial = func() bool { s.mu.Lock(); defer s.mu.Unlock(); s.dialCalls++; return s.dial }
	mtDNSTCPExchange = func() bool { s.mu.Lock(); defer s.mu.Unlock(); s.exchCalls++; return s.exchange }
	t.Cleanup(func() { mtDNSUDPProbe, mtDNSTCPDial, mtDNSTCPExchange = oldUDP, oldDial, oldExch })
}

func TestMTDNSClassify(t *testing.T) {
	cases := []struct {
		name                       string
		udp, dial, exchange        bool
		want                       mtDNSState
		wantDial, wantExchange     int // вызовы слоёв: короткое замыкание
	}{
		{"udp жив - короткое замыкание", true, false, false, mtDNSOK, 0, 0},
		{"всё мертво - листенеры", false, false, false, mtDNSListenersDead, 1, 0},
		{"udp мёртв, tcp жив", false, true, true, mtDNSUDPOnly, 1, 1},
		{"dial есть, обмена нет - апстримы", false, true, false, mtDNSUpstreamsDead, 1, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := &testDNSLayers{udp: tc.udp, dial: tc.dial, exchange: tc.exchange}
			stubDNSLayers(t, s)
			if got := mtDNSClassify(); got != tc.want {
				t.Fatalf("classify = %d, хочу %d", got, tc.want)
			}
			if s.udpCalls != 1 || s.dialCalls != tc.wantDial || s.exchCalls != tc.wantExchange {
				t.Fatalf("вызовы слоёв: udp=%d dial=%d exch=%d, хочу udp=1 dial=%d exch=%d",
					s.udpCalls, s.dialCalls, s.exchCalls, tc.wantDial, tc.wantExchange)
			}
		})
	}
}

// dnsHealFixture - MT с апстримами: GET /dns/upstreams отдаёт список, PUT
// ловит запись; GET /groups отдаёт пару включённых групп для прохода
// монитора. Возвращает движок, стор и накопленные PUT-тела.
func dnsHealFixture(t *testing.T, ups []magitrickle.DnsUpstream) (*Engine, *store.Store, *fake.Fake, *clock, *[]string) {
	t.Helper()
	magitrickle.SetShadowStorage(nil, nil)
	t.Cleanup(func() { magitrickle.SetShadowStorage(nil, nil) })
	groups := []magitrickle.Group{{ID: "a", Name: "ga", Enable: true}, {ID: "b", Name: "gb", Enable: true}}
	var mu sync.Mutex
	var puts []string
	mt := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/groups":
			json.NewEncoder(w).Encode(map[string]any{"groups": groups})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/dns/upstreams":
			json.NewEncoder(w).Encode(map[string]any{
				"available": true,
				"health": map[string]any{
					"enabled": true, "interval": "5s", "timeout": "2s",
					"failCycles": 3, "restoreCycles": 2, "restoreGap": "60s",
				},
				"upstreams": ups,
			})
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/dns/upstreams":
			var body struct {
				Upstreams []string `json:"upstreams"`
			}
			json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			puts = append(puts, strings.Join(body.Upstreams, ","))
			mu.Unlock()
			json.NewEncoder(w).Encode(map[string]any{"ok": true})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(mt.Close)
	st, fb, cl := setup(t, store.FallbackDirect)
	e := newEngine(st.Store, fb, cl, mt.URL)
	fb.ShellFn = func(script string) (string, error) {
		if strings.Contains(script, "iptables -t mangle -S") {
			return "2\n", nil // цепочек хватает
		}
		return "", nil
	}
	old := lanDNSLookup
	lanDNSLookup = func(context.Context, string) ([]net.IP, error) {
		return []net.IP{net.IPv4(77, 88, 55, 77)}, nil
	}
	t.Cleanup(func() { lanDNSLookup = old })
	return e, st.Store, fb, cl, &puts
}

// monitorPasses - n проходов монитора с шагом 2 минуты (due внутри сверки).
func monitorPasses(e *Engine, cl *clock, n int) {
	for i := 0; i < n; i++ {
		cl.Add(2 * time.Minute)
		e.Clock = cl.Now
		e.monitorMagitrickle()
	}
}

func journalHas(st *store.Store, substr string) bool {
	for _, ev := range st.Events() {
		if strings.Contains(ev.Message, substr) {
			return true
		}
	}
	return false
}

func TestMonitorUpstreamsDeadHealsList(t *testing.T) {
	resetMTShadow(t)
	ups := []magitrickle.DnsUpstream{
		{Address: "tls://dns.comss.one:853"},
		{Address: "https://dns.comss.one/dns-query"},
	}
	s := &testDNSLayers{dial: true} // udp молчит, TCP-порт жив, обмена нет
	stubDNSLayers(t, s)
	e, st, fb, cl, puts := dnsHealFixture(t, ups)
	monitorPasses(e, cl, 4) // 1-й проход знакомит, 4-й дотягивает streak до порога
	if got := fb.MTRestarts(); got != 0 {
		t.Fatalf("рестартов MT %d - молчащие апстримы не повод рестартить", got)
	}
	if len(*puts) != 1 {
		t.Fatalf("PUTов %d, хочу 1: %v", len(*puts), *puts)
	}
	want := "tls://dns.comss.one:853,https://dns.comss.one/dns-query,8.8.8.8,1.1.1.1"
	if (*puts)[0] != want {
		t.Fatalf("PUT = %q, хочу %q (страховки в конце)", (*puts)[0], want)
	}
	auto := st.DnsAutoUpstreams()
	if len(auto) != 2 || auto[0] != "8.8.8.8" || auto[1] != "1.1.1.1" {
		t.Fatalf("маркер страховых = %v", auto)
	}
	if !journalHas(st, "рестарт не поможет") {
		t.Fatal("нет записи о мёртвых апстримах")
	}
	if !journalHas(st, "дописал страховые") {
		t.Fatal("нет записи о дописанных страховых")
	}
}

func TestHealCooldownAndDedup(t *testing.T) {
	resetMTShadow(t)
	// 8.8.8.8:53 уже в списке (форк отдаёт plain с портом) - дописывается
	// только 1.1.1.1; повторное лечение в пределах часа PUT не делает
	ups := []magitrickle.DnsUpstream{{Address: "8.8.8.8:53"}}
	s := &testDNSLayers{dial: true}
	stubDNSLayers(t, s)
	e, st, fb, cl, puts := dnsHealFixture(t, ups)
	monitorPasses(e, cl, 6)
	if got := fb.MTRestarts(); got != 0 {
		t.Fatalf("лишних рестартов MT %d", got)
	}
	if len(*puts) != 1 {
		t.Fatalf("PUTов %d, хочу 1 (кулдаун часа): %v", len(*puts), *puts)
	}
	if (*puts)[0] != "8.8.8.8:53,1.1.1.1" {
		t.Fatalf("PUT = %q, хочу дубль не добавленным", (*puts)[0])
	}
	if auto := st.DnsAutoUpstreams(); len(auto) != 1 || auto[0] != "1.1.1.1" {
		t.Fatalf("маркер страховых = %v", auto)
	}
}

func TestHealSkipsWhenRoutingOff(t *testing.T) {
	resetMTShadow(t)
	ups := []magitrickle.DnsUpstream{{Address: "tls://dns.comss.one:853"}}
	s := &testDNSLayers{dial: true}
	stubDNSLayers(t, s)
	e, st, fb, cl, puts := dnsHealFixture(t, ups)
	off := false
	if err := st.SetDnsRouting(&off); err != nil {
		t.Fatal(err)
	}
	monitorPasses(e, cl, 4)
	if got := fb.MTRestarts(); got != 0 {
		t.Fatalf("рестартов MT %d - режим «напрямую» не повод рестартить", got)
	}
	if len(*puts) != 0 {
		t.Fatalf("PUTов %d при выключенной маршрутизации DNS: %v", len(*puts), *puts)
	}
	if auto := st.DnsAutoUpstreams(); len(auto) != 0 {
		t.Fatalf("маркер страховых = %v, хочу пусто", auto)
	}
	if !journalHas(st, "рестарт не поможет") {
		t.Fatal("журнал о факте должен быть даже без правки списка")
	}
}

func TestHealWithoutUpstreamsAPI(t *testing.T) {
	resetMTShadow(t)
	s := &testDNSLayers{dial: true}
	stubDNSLayers(t, s)
	e, st, fb, cl, puts := dnsHealFixtureOldMT(t)
	monitorPasses(e, cl, 4)
	if got := fb.MTRestarts(); got != 0 {
		t.Fatalf("рестартов %d - и тут не рестартим", got)
	}
	if len(*puts) != 0 {
		t.Fatalf("PUTов %d, хочу 0: %v", len(*puts), *puts)
	}
	if !journalHas(st, "0.8.2-rev8+") {
		t.Fatal("нет подсказки про rev8+")
	}
}

// dnsHealFixtureOldMT - тот же стенд, но /api/v1/dns/upstreams не
// существует (старый форк до rev8).
func dnsHealFixtureOldMT(t *testing.T) (*Engine, *store.Store, *fake.Fake, *clock, *[]string) {
	t.Helper()
	magitrickle.SetShadowStorage(nil, nil)
	t.Cleanup(func() { magitrickle.SetShadowStorage(nil, nil) })
	groups := []magitrickle.Group{{ID: "a", Name: "ga", Enable: true}}
	var puts []string
	mt := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/api/v1/groups" {
			json.NewEncoder(w).Encode(map[string]any{"groups": groups})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(mt.Close)
	st, fb, cl := setup(t, store.FallbackDirect)
	e := newEngine(st.Store, fb, cl, mt.URL)
	fb.ShellFn = func(string) (string, error) { return "1\n", nil }
	old := lanDNSLookup
	lanDNSLookup = func(context.Context, string) ([]net.IP, error) {
		return []net.IP{net.IPv4(77, 88, 55, 77)}, nil
	}
	t.Cleanup(func() { lanDNSLookup = old })
	return e, st.Store, fb, cl, &puts
}

// Клин обработки: после самолечения проба молчит, но health форка
// показывает живой апстрим - демон рестартится (кейс 27.12), и наоборот:
// health с мёртвыми апстримами рестарта не даёт.
func TestWedgeRestartWhenUpstreamsAlive(t *testing.T) {
	resetMTShadow(t)
	ups := []magitrickle.DnsUpstream{{Address: "tls://dns.comss.one:853"}, {Address: "8.8.8.8:53", Alive: true, Active: true}}
	s := &testDNSLayers{dial: true}
	stubDNSLayers(t, s)
	e, st, fb, cl, puts := dnsHealFixture(t, ups)
	monitorPasses(e, cl, 5) // pass4 - правка списка, pass5 - клин-рестарт
	if len(*puts) != 1 {
		t.Fatalf("PUTов %d, хочу 1: %v", len(*puts), *puts)
	}
	if got := fb.MTRestarts(); got < 1 {
		t.Fatalf("рестартов MT %d - живой апстрим при молчащей пробе это клин", got)
	}
	if !journalHas(st, "заклинена обработка") {
		t.Fatal("нет записи о клине обработки")
	}
}

func TestNoRestartOnDeadUpstreams(t *testing.T) {
	resetMTShadow(t)
	ups := []magitrickle.DnsUpstream{{Address: "tls://dns.comss.one:853", Alive: false}}
	s := &testDNSLayers{dial: true}
	stubDNSLayers(t, s)
	e, st, fb, cl, puts := dnsHealFixture(t, ups)
	monitorPasses(e, cl, 6) // heal на pass3, дальше кулдаун: health мёртв - рестартов нет
	if len(*puts) != 1 {
		t.Fatalf("PUTов %d, хочу 1: %v", len(*puts), *puts)
	}
	if got := fb.MTRestarts(); got != 0 {
		t.Fatalf("рестартов MT %d при мёртвых апстримах", got)
	}
	if journalHas(st, "заклинена обработка") {
		t.Fatal("клин-рестарт при мёртвых по health апстримах не нужен")
	}
}

func TestUpstreamStreakResetsOnOK(t *testing.T) {
	resetMTShadow(t)
	ups := []magitrickle.DnsUpstream{{Address: "tls://dns.comss.one:853"}}
	layers := &testDNSLayers{dial: true}
	stubDNSLayers(t, layers)
	e, st, fb, cl, puts := dnsHealFixture(t, ups)
	// мёртв, мёртв, жив (UDP ожил), мёртв - подряд не набралось, PUT нет
	monitorPasses(e, cl, 2)
	layers.mu.Lock()
	layers.udp = true
	layers.mu.Unlock()
	monitorPasses(e, cl, 1)
	layers.mu.Lock()
	layers.udp = false
	layers.mu.Unlock()
	monitorPasses(e, cl, 1)
	if len(*puts) != 0 {
		t.Fatalf("PUTов %d после сброса счётчика живым проходом: %v", len(*puts), *puts)
	}
	if got := fb.MTRestarts(); got != 0 {
		t.Fatalf("рестартов %d", got)
	}
	if journalHas(st, "дописал страховые") {
		t.Fatal("лечение не должно было запускаться")
	}
}
