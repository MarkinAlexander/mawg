package rotator

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"mawg/internal/magitrickle"
	"mawg/internal/platform"
	"mawg/internal/platform/fake"
	"mawg/internal/store"
	"mawg/internal/wgconf"
)

type clock struct{ t time.Time }

func (c *clock) Now() time.Time      { return c.t }
func (c *clock) Add(d time.Duration) { c.t = c.t.Add(d) }

const (
	keyA = "QUFBQUFBQUFBQUFBQUFBQUFBQUFBQUFBQUFBQUFBQUE="
	keyB = "REREREREREREREREREREREREREREREREREREREREREQ="
	keyC = "RkZGRkZGRkZGRkZGRkZGRkZGRkZGRkZGRkZGRkZGRkY="
	peer = "QkJCQkJCQkJCQkJCQkJCQkJCQkJCQkJCQkJCQkJCQkI="
)

func confBody(priv, host string) []byte {
	body := "[Interface]\nPrivateKey = " + priv + "\nAddress = 10.2.0.2/32\n"
	body += "[Peer]\nPublicKey = " + peer + "\nEndpoint = " + host + ":51820\nAllowedIPs = 0.0.0.0/0\n"
	return []byte(body)
}

func setup(t *testing.T, fallback string) (*Store2, *fake.Fake, *clock) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	pool, err := st.CreatePool("proton", store.PoolSettings{
		Platform:         store.PlatformKeenetic,
		KeeneticSlot:     "Wireguard2",
		Fallback:         fallback,
		CheckIntervalSec: 1,
		FailThreshold:    2,
		CooldownMin:      5,
	})
	if err != nil {
		t.Fatal(err)
	}
	in := []wgconf.NamedConfig{
		{OriginalName: "AT-1.conf", Raw: confBody(keyA, "at1.example.net"), Config: mustParse(t, confBody(keyA, "at1.example.net"))},
		{OriginalName: "AT-2.conf", Raw: confBody(keyB, "at2.example.net"), Config: mustParse(t, confBody(keyB, "at2.example.net"))},
		{OriginalName: "AT-3.conf", Raw: confBody(keyC, "at3.example.net"), Config: mustParse(t, confBody(keyC, "at3.example.net"))},
	}
	if _, _, err := st.AddConfigs(pool.Name, in); err != nil {
		t.Fatal(err)
	}
	fb := fake.New()
	fb.SetProbe("proton", true)
	cl := &clock{t: time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)}
	return &Store2{st}, fb, cl
}

type Store2 struct{ *store.Store }

func mustParse(t *testing.T, b []byte) wgconf.Config {
	t.Helper()
	cfg, err := wgconf.Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func newEngine(st *store.Store, fb *fake.Fake, cl *clock, mtURL string) *Engine {
	var mt *magitrickle.Client
	if mtURL != "" {
		mt = magitrickle.New(mtURL)
	}
	e := New(st, fb, mt)
	e.Clock = cl.Now
	return e
}

func TestFirstApplyPicksFirstConfig(t *testing.T) {
	st, fb, cl := setup(t, store.FallbackDirect)
	e := newEngine(st.Store, fb, cl, "")
	e.checkPool("proton")
	applied := fb.Applied()
	if len(applied) != 1 || applied[0] != "at1.example.net:51820" {
		t.Fatalf("applied = %v", applied)
	}
	if st.State("proton").ActiveFile == "" {
		t.Fatal("no active file")
	}
}

func TestRotationOnFailures(t *testing.T) {
	st, fb, cl := setup(t, store.FallbackDirect)
	e := newEngine(st.Store, fb, cl, "")
	e.checkPool("proton")
	fb.SetProbe("proton", false)

	e.checkPool("proton")
	e.checkPool("proton")
	applied := fb.Applied()
	if len(applied) != 1 {
		t.Fatalf("premature rotation: %v", applied)
	}

	cl.Add(20 * time.Second)
	e.checkPool("proton")
	e.checkPool("proton")
	applied = fb.Applied()
	if len(applied) != 2 || applied[1] != "at2.example.net:51820" {
		t.Fatalf("after threshold applied = %v", applied)
	}
	if st.State("proton").ConsecFails != 0 {
		t.Fatal("fails not reset")
	}
}

func TestCooldownSkipsToNext(t *testing.T) {
	st, fb, cl := setup(t, store.FallbackDirect)
	e := newEngine(st.Store, fb, cl, "")
	e.checkPool("proton")
	fb.SetProbe("proton", false)

	cl.Add(20 * time.Second)
	e.checkPool("proton")
	e.checkPool("proton")

	cl.Add(20 * time.Second)
	e.checkPool("proton")
	e.checkPool("proton")

	applied := fb.Applied()
	if len(applied) != 3 {
		t.Fatalf("applied = %v", applied)
	}
	if applied[1] != "at2.example.net:51820" || applied[2] != "at3.example.net:51820" {
		t.Fatalf("rotation order broken: %v", applied)
	}
}

func TestFallbackDirectDisablesAndRecovers(t *testing.T) {
	var mu sync.Mutex
	groups := []magitrickle.Group{{ID: "g1", Name: "test", Interface: "nwg2", Enable: true}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/groups":
			json.NewEncoder(w).Encode(map[string]any{"groups": groups})
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/groups":
			var req struct {
				Groups []magitrickle.Group `json:"groups"`
			}
			json.NewDecoder(r.Body).Decode(&req)
			groups = req.Groups
			w.WriteHeader(200)
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/groups/g1":
			var g magitrickle.Group
			json.NewDecoder(r.Body).Decode(&g)
			g.ID = "g1"
			groups[0] = g
			w.WriteHeader(200)
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()

	st, fb, cl := setup(t, store.FallbackDirect)
	e := newEngine(st.Store, fb, cl, srv.URL)
	e.checkPool("proton")
	fb.SetProbe("proton", false)

	cl.Add(20 * time.Second)
	e.checkPool("proton")
	e.checkPool("proton")

	cl.Add(20 * time.Second)
	e.checkPool("proton")
	e.checkPool("proton")

	cl.Add(20 * time.Second)
	e.checkPool("proton")
	e.checkPool("proton")

	if fb.Downs() == 0 {
		t.Fatal("interface was not brought down on fallback")
	}
	state := st.State("proton")
	if state.Mode != store.ModeFallback {
		t.Fatalf("mode = %s", state.Mode)
	}
	mu.Lock()
	enabled := groups[0].Enable
	mu.Unlock()
	if enabled {
		t.Fatal("magitrickle group not disabled")
	}

	fb.SetProbe("proton", true)
	cl.Add(6 * time.Minute)
	e.checkPool("proton")
	cl.Add(20 * time.Second) // группы возвращаются первой проверкой после применения
	e.checkPool("proton")

	state = st.State("proton")
	if state.Mode != store.ModeUp {
		t.Fatalf("did not recover, mode = %s, result = %s", state.Mode, state.LastResult)
	}
	mu.Lock()
	enabled = groups[0].Enable
	mu.Unlock()
	if !enabled {
		t.Fatal("magitrickle group not re-enabled")
	}
}

func TestFallbackHoldKeepsInterface(t *testing.T) {
	st, fb, cl := setup(t, store.FallbackHold)
	e := newEngine(st.Store, fb, cl, "")
	e.checkPool("proton")
	fb.SetProbe("proton", false)

	cl.Add(20 * time.Second)
	e.checkPool("proton")
	e.checkPool("proton")
	cl.Add(40 * time.Second)
	e.checkPool("proton")
	e.checkPool("proton")
	cl.Add(40 * time.Second)
	e.checkPool("proton")
	e.checkPool("proton")

	if fb.Downs() != 0 {
		t.Fatal("hold mode must not bring interface down")
	}
	if st.State("proton").Mode != store.ModeFallback {
		t.Fatal("expected fallback state")
	}
}

func TestApplyErrorCooldownsConfig(t *testing.T) {
	st, fb, cl := setup(t, store.FallbackDirect)
	fb.ApplyErrOn["at1.example.net:51820"] = os.ErrDeadlineExceeded
	e := newEngine(st.Store, fb, cl, "")
	e.checkPool("proton")
	applied := fb.Applied()
	if len(applied) != 1 || applied[0] != "at2.example.net:51820" {
		t.Fatalf("apply error must skip config: %v", applied)
	}
}

func TestEventsPersisted(t *testing.T) {
	st, fb, cl := setup(t, store.FallbackDirect)
	e := newEngine(st.Store, fb, cl, "")
	e.checkPool("proton")
	events := st.Events()
	if len(events) == 0 {
		t.Fatal("no events logged")
	}
}

func TestStorePersistsAcrossOpen(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.CreatePool("warp", store.PoolSettings{Platform: store.PlatformOpenwrt})
	cfg := mustParse(t, confBody(keyA, "warp.example.net"))
	st.AddConfigs("warp", []wgconf.NamedConfig{{OriginalName: "warp.conf", Raw: confBody(keyA, "warp.example.net"), Config: cfg}})
	st.MutateState("warp", func(s *store.PoolState) { s.ActiveFile = "warp-1.conf" })

	st2, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	pool, ok := st2.Pool("warp")
	if !ok || len(pool.Configs) != 1 {
		t.Fatalf("pool after reopen: %+v", pool)
	}
	if _, err := st2.LoadConfigFile("warp", pool.Configs[0].File); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "state.json")); err != nil {
		t.Fatal("state file missing")
	}
	if st2.State("warp").ActiveFile != "warp-1.conf" {
		t.Fatalf("active file not persisted: %q", st2.State("warp").ActiveFile)
	}
	_ = platform.SlotInfo{}
}

func TestManualDisableStopsRotation(t *testing.T) {
	st, fb, cl := setup(t, store.FallbackDirect)
	e := newEngine(st.Store, fb, cl, "")
	e.checkPool("proton")
	fb.SetProbe("proton", false)

	if err := e.DisablePool("proton"); err != nil {
		t.Fatal(err)
	}
	pool, _ := st.Pool("proton")
	if !pool.Disabled {
		t.Fatal("pool must be marked disabled")
	}
	if fb.Downs() != 1 {
		t.Fatalf("interface down calls = %d", fb.Downs())
	}

	cl.Add(10 * time.Minute)
	e.checkPool("proton")
	e.checkPool("proton")
	e.checkPool("proton")
	if got := fb.Applied(); len(got) != 1 {
		t.Fatalf("no rotations expected while disabled: %v", got)
	}
	if got := fb.Downs(); got != 1 {
		t.Fatalf("repeated downs while disabled: %d", got)
	}
	if err := e.RotateNow("proton"); err == nil {
		t.Fatal("rotate must be refused for disabled pool")
	}

	fb.SetProbe("proton", true)
	if err := e.EnablePool("proton"); err != nil {
		t.Fatal(err)
	}
	pool, _ = st.Pool("proton")
	if pool.Disabled {
		t.Fatal("pool must be enabled back")
	}
	if got := fb.Applied(); len(got) != 2 {
		t.Fatalf("enable must re-apply config: %v", got)
	}
	if st.State("proton").Mode != store.ModeUp {
		t.Fatalf("mode after enable = %s", st.State("proton").Mode)
	}
}

func TestFallbackPoolRebindsGroups(t *testing.T) {
	var mu sync.Mutex
	groups := []magitrickle.Group{{ID: "g1", Name: "test", Interface: "nwg2", Enable: true}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/groups":
			q := r.URL.Query().Get("with_rules")
			_ = q
			json.NewEncoder(w).Encode(map[string]any{"groups": groups})
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/groups":
			var req struct {
				Groups []magitrickle.Group `json:"groups"`
			}
			json.NewDecoder(r.Body).Decode(&req)
			groups = req.Groups
			w.WriteHeader(200)
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/groups/g1":
			var g magitrickle.Group
			json.NewDecoder(r.Body).Decode(&g)
			g.ID = "g1"
			groups[0] = g
			w.WriteHeader(200)
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()

	st, fb, cl := setup(t, "pool:warp")
	if _, err := st.CreatePool("warp", store.PoolSettings{
		Platform: store.PlatformKeenetic, KeeneticSlot: "Wireguard4",
	}); err != nil {
		t.Fatal(err)
	}
	e := newEngine(st.Store, fb, cl, srv.URL)
	e.checkPool("proton")
	fb.SetProbe("proton", false)

	for i := 0; i < 3; i++ {
		cl.Add(20 * time.Second)
		e.checkPool("proton")
		e.checkPool("proton")
	}

	if fb.Downs() == 0 {
		t.Fatal("interface was not brought down on fallback")
	}
	mu.Lock()
	iface := groups[0].Interface
	enabled := groups[0].Enable
	mu.Unlock()
	if iface != "nwg4" {
		t.Fatalf("group not rebound to fallback pool, interface = %s", iface)
	}
	if !enabled {
		t.Fatal("group must stay enabled when rebound")
	}
	if got := st.State("proton").ReboundGroups; len(got) != 1 || got[0] != "g1" {
		t.Fatalf("reboundGroups = %v", got)
	}

	fb.SetProbe("proton", true)
	cl.Add(6 * time.Minute)
	e.checkPool("proton")
	mu.Lock()
	untilConfirm := groups[0].Interface
	mu.Unlock()
	if untilConfirm != "nwg4" {
		t.Fatalf("до подтверждения пула группа уехала на %s", untilConfirm)
	}

	cl.Add(20 * time.Second) // группы возвращаются первой проверкой после применения
	e.checkPool("proton")

	if st.State("proton").Mode != store.ModeUp {
		t.Fatal("did not recover")
	}
	mu.Lock()
	iface = groups[0].Interface
	mu.Unlock()
	if iface != "nwg2" {
		t.Fatalf("group not rebound back, interface = %s", iface)
	}
	if got := st.State("proton").ReboundGroups; len(got) != 0 {
		t.Fatalf("reboundGroups not cleared: %v", got)
	}
}

func TestRTTThresholdRotates(t *testing.T) {
	st, fb, cl := setup(t, store.FallbackDirect)
	fb.DeviceProbe["proton"] = fake.DevProbe{}
	fb.ProbeRTT = map[string]int{"proton": 800}
	e := newEngine(st.Store, fb, cl, "")
	st.UpdatePool("proton", store.PoolSettings{
		Platform: store.PlatformKeenetic, KeeneticSlot: "Wireguard2",
		Fallback: store.FallbackDirect, CheckIntervalSec: 1, FailThreshold: 2, CooldownMin: 5,
		ProbeHost: "1.1.1.1", MaxRTTms: 700,
	})
	e.checkPool("proton")
	fb.SetProbe("proton", true)
	cl.Add(20 * time.Second)
	e.checkPool("proton")
	cl.Add(20 * time.Second)
	e.checkPool("proton")
	applied := fb.Applied()
	if len(applied) != 2 {
		t.Fatalf("rtt threshold did not rotate, applied = %v", applied)
	}
	found := false
	for _, ev := range st.Events() {
		if ev.Kind == "rotate" && strings.Contains(ev.Message, "800ms") {
			found = true
		}
	}
	if !found {
		t.Fatal("rotate event lacks rtt detail")
	}
}

func TestWANDownSkipsFailures(t *testing.T) {
	st, fb, cl := setup(t, store.FallbackDirect)
	st.SetWANProbe(&store.ProbeConfig{Type: store.ProbeTypeICMP, Target: "8.8.8.8"})
	e := newEngine(st.Store, fb, cl, "")
	e.WANProbeFn = func() bool { return true }
	e.checkPool("proton")
	fb.SetProbe("proton", false)
	for i := 0; i < 6; i++ {
		cl.Add(20 * time.Second)
		e.checkPool("proton")
		e.checkPool("proton")
	}
	state := st.State("proton")
	if state.ConsecFails != 0 {
		t.Fatalf("failures counted while wan down: %d", state.ConsecFails)
	}
	if !strings.Contains(state.LastResult, "канал провайдера") {
		t.Fatalf("detail = %q", state.LastResult)
	}
	if state.Mode != store.ModeUp {
		t.Fatalf("mode = %s, must stay up", state.Mode)
	}

	e.WANProbeFn = func() bool { return false }
	cl.Add(20 * time.Second)
	e.checkPool("proton")
	cl.Add(20 * time.Second)
	e.checkPool("proton")
	if len(fb.Applied()) != 2 {
		t.Fatal("rotation did not start after wan recovered")
	}
	if strings.Contains(st.State("proton").LastResult, "канал провайдера") {
		t.Fatalf("detail = %q", st.State("proton").LastResult)
	}
}

func TestLossyDoesNotResetThresholdFailures(t *testing.T) {
	st, fb, cl := setup(t, store.FallbackDirect)
	fb.SetProbe("proton", true)
	st.UpdatePool("proton", store.PoolSettings{
		Platform: store.PlatformKeenetic, KeeneticSlot: "Wireguard2",
		Fallback: store.FallbackDirect, CheckIntervalSec: 1, FailThreshold: 3, CooldownMin: 5,
		ProbeHost: "1.1.1.1", MaxRTTms: 120,
	})
	e := newEngine(st.Store, fb, cl, "")
	e.checkPool("proton")

	// отказ по порогу
	fb.ProbeRTT["proton"] = 214
	cl.Add(20 * time.Second)
	e.checkPool("proton")
	if got := st.State("proton").ConsecFails; got != 1 {
		t.Fatalf("fails = %d, want 1", got)
	}

	// lossy: проба без ответа, но свежий handshake - не сбрасывает отказы при пороге
	fb.SetProbe("proton", false)
	fb.StatusMap["proton"] = platform.TunnelStatus{LinkUp: true, Connected: true, HandshakeAgo: 40}
	cl.Add(20 * time.Second)
	e.checkPool("proton")
	if got := st.State("proton").ConsecFails; got != 1 {
		t.Fatalf("lossy сбросил отказы: fails = %d, want 1", got)
	}
	if !strings.Contains(st.State("proton").LastResult, "отказы не сброшены") {
		t.Fatalf("detail = %q", st.State("proton").LastResult)
	}

	// снова порог - накапливается до ротации
	fb.SetProbe("proton", true)
	cl.Add(20 * time.Second)
	e.checkPool("proton")
	fb.SetProbe("proton", false)
	fb.StatusMap["proton"] = platform.TunnelStatus{LinkUp: true, Connected: true, HandshakeAgo: 40}
	cl.Add(20 * time.Second)
	e.checkPool("proton")
	fb.SetProbe("proton", true)
	cl.Add(20 * time.Second)
	e.checkPool("proton")
	if len(fb.Applied()) != 2 {
		t.Fatalf("ротация не произошла, applied = %v", fb.Applied())
	}
}

func TestProbeStatusCacheServesIfaces(t *testing.T) {
	st, fb, cl := setup(t, store.FallbackDirect)
	if err := st.SetIfaceMode("nwg9", store.IfaceExternal); err != nil {
		t.Fatal(err)
	}
	probe := store.ProbeConfig{Target: "8.8.8.8", MaxRTTms: 500}
	if err := st.SetIfaceProbe("nwg9", &probe); err != nil {
		t.Fatal(err)
	}
	fb.DeviceProbe["nwg9"] = fake.DevProbe{OK: true, RTTms: 183}

	e := newEngine(st.Store, fb, cl, "")
	if got := e.DeviceProbeStatus("nwg9"); got != "" {
		t.Fatalf("status before refresh = %q", got)
	}
	e.refreshProbedExternals()

	deadline := time.Now().Add(2 * time.Second)
	for {
		got := e.DeviceProbeStatus("nwg9")
		if got != "" {
			if got != "проба: ок 183ms" {
				t.Fatalf("status = %q", got)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("probe status never cached")
		}
		time.Sleep(10 * time.Millisecond)
	}

	fb.DeviceProbe["nwg9"] = fake.DevProbe{OK: true, RTTms: 100}
	e.InvalidateProbeStatus("nwg9")
	deadline = time.Now().Add(2 * time.Second)
	for {
		got := e.DeviceProbeStatus("nwg9")
		if got == "проба: ок 100ms" {
			break
		}
		if got != "" && got != "проба: ок 100ms" {
			t.Fatalf("status after invalidate = %q", got)
		}
		if time.Now().After(deadline) {
			t.Fatal("status not refreshed after invalidate")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// конфиги кончились (удалили последний) - туннель должен погаснуть
// немедленно, а не числиться «работает» с последним применённым конфигом
func TestEmptyPoolStopsTunnel(t *testing.T) {
	st, fb, cl := setup(t, store.FallbackDirect)
	e := newEngine(st.Store, fb, cl, "")
	e.checkPool("proton")
	if len(fb.Applied()) != 1 {
		t.Fatal("не применился")
	}
	pool, ok := st.Pool("proton")
	if !ok {
		t.Fatal("пул исчез")
	}
	files := make([]string, 0, len(pool.Configs))
	for _, c := range pool.Configs {
		files = append(files, c.File)
	}
	for _, f := range files {
		if err := st.RemoveConfig("proton", f); err != nil {
			t.Fatal(err)
		}
	}
	downs := fb.Downs()
	e.checkPool("proton")
	if fb.Downs() != downs+1 {
		t.Fatalf("интерфейс не погашен: downs %d -> %d", downs, fb.Downs())
	}
	state := st.State("proton")
	if state.ActiveFile != "" || state.Mode != store.ModeFallback {
		t.Fatalf("state: file=%q mode=%q", state.ActiveFile, state.Mode)
	}
	if !strings.Contains(state.LastResult, "конфигов нет") {
		t.Fatalf("lastResult = %q", state.LastResult)
	}
	// повторный цикл не должен дёргать Down повторно
	e.checkPool("proton")
	if fb.Downs() != downs+1 {
		t.Fatal("повторный Down")
	}
}

func TestProbedExternalsKeepsIPv4AndIPv6CachesSeparate(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetIfaceMode("tun9", store.IfaceExternal); err != nil {
		t.Fatal(err)
	}
	if err := st.SetIfaceProbe("tun9", &store.ProbeConfig{Type: store.ProbeTypeICMP, Target: "8.8.8.8"}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetIfaceProbeV6("tun9", &store.ProbeConfig{Type: store.ProbeTypeICMP, Target: "2606:4700:4700::1111"}); err != nil {
		t.Fatal(err)
	}
	fb := fake.New()
	fb.IPv6RoutesOverride = platform.ParseIPv6Routes("::/0 dev tun9")
	e := New(st, fb, nil)
	e.refreshProbedExternals()
	if len(e.probeCache) != 2 {
		t.Fatalf("expected independent IPv4 and IPv6 probe cache entries, got %d", len(e.probeCache))
	}
	targets := map[string]bool{}
	for _, entry := range e.probeCache {
		targets[entry.cfg.Target] = true
	}
	if !targets["8.8.8.8"] || !targets["2606:4700:4700::1111"] {
		t.Fatalf("both probe targets must retain cached results, got %v", targets)
	}
}

func TestPoolIPv6ProbeDoesNotAffectRotation(t *testing.T) {
	st, fb, cl := setup(t, store.FallbackDirect)
	p, ok := st.Pool("proton")
	if !ok {
		t.Fatal("pool missing")
	}
	p.Settings.ProbeV6 = &store.ProbeConfig{Type: store.ProbeTypeICMP, Target: "2606:4700:4700::1111"}
	if err := st.UpdatePool("proton", p.Settings); err != nil {
		t.Fatal(err)
	}
	fb.IPv6RoutesOverride = platform.ParseIPv6Routes("::/0 dev nwg2")
	fb.DeviceProbe["nwg2"] = fake.DevProbe{OK: false}
	e := newEngine(st.Store, fb, cl, "")
	e.checkPool("proton")
	before := st.State("proton")
	cl.Add(20 * time.Second)
	e.checkPool("proton")
	after := st.State("proton")
	if len(e.probeCache) != 1 || e.probeCache[probeCacheKey{device: "nwg2", ipv6: true}].cfg.Target != "2606:4700:4700::1111" {
		current, _ := st.Pool("proton")
		t.Fatalf("IPv6 probe was not scheduled independently: cache=%+v settings=%+v state=%+v", e.probeCache, current.Settings.ProbeV6, st.State("proton"))
	}
	if after.ConsecFails != before.ConsecFails || after.Rotations != before.Rotations {
		t.Fatalf("failed IPv6 probe changed pool rotation state: before=%+v after=%+v", before, after)
	}
}

func TestDeviceIPv6StatusDistinguishesRouteAndProbeStates(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetIfaceMode("tun9", store.IfaceExternal); err != nil {
		t.Fatal(err)
	}
	fb := fake.New()
	e := New(st, fb, nil)
	if got := e.DeviceIPv6Status("tun9"); got != IPv6StatusNotConfigured {
		t.Fatalf("without IPv6 routes status = %q", got)
	}
	// маршруты есть, цель не задана: работает авто-цель (слово владельца
	// 16.12.2026); узкий маршрут её не покрывает - no_route
	fb.IPv6RoutesOverride = platform.ParseIPv6Routes("2001:4860::/32 dev tun9")
	e.invalidateIPv6Routes()
	if got := e.DeviceIPv6Status("tun9"); got != IPv6StatusNoRoute {
		t.Fatalf("route not covering auto target status = %q", got)
	}
	fb.IPv6RoutesOverride = platform.ParseIPv6Routes("::/0 dev tun9")
	e.invalidateIPv6Routes()
	if got := e.DeviceIPv6Status("tun9"); got != IPv6StatusNotChecked {
		t.Fatalf("auto probe without a result status = %q", got)
	}
	probe := &store.ProbeConfig{Type: store.ProbeTypeICMP, Target: "2001:4860:4860::8844"}
	if err := st.SetIfaceProbeV6("tun9", probe); err != nil {
		t.Fatal(err)
	}
	if got := e.DeviceIPv6Status("tun9"); got != IPv6StatusNotChecked {
		t.Fatalf("configured probe without a result status = %q", got)
	}
	probe = &store.ProbeConfig{Type: store.ProbeTypeICMP, Target: "2606:4700:4700::1111"}
	if err := st.SetIfaceProbeV6("tun9", probe); err != nil {
		t.Fatal(err)
	}
	fb.IPv6RoutesOverride = platform.ParseIPv6Routes("2001:4860::/32 dev tun9")
	e.invalidateIPv6Routes()
	if got := e.DeviceIPv6Status("tun9"); got != IPv6StatusNoRoute {
		t.Fatalf("probe outside configured prefix status = %q", got)
	}
	fb.IPv6RoutesOverride = platform.ParseIPv6Routes("::/0 dev tun9")
	e.invalidateIPv6Routes()
	fb.DeviceProbe["tun9"] = fake.DevProbe{OK: true, RTTms: 40}
	e.refreshProbeStatus("tun9")
	waitForIPv6Status(t, e, "tun9", IPv6StatusOK)
	fb.DeviceProbe["tun9"] = fake.DevProbe{OK: false}
	e.InvalidateProbeStatus("tun9")
	waitForIPv6Status(t, e, "tun9", IPv6StatusUnreachable)
	fb.IPv6RoutesErr = errors.New("route snapshot unavailable")
	e.invalidateIPv6Routes()
	if got := e.DeviceIPv6Status("tun9"); got != IPv6StatusUnknown {
		t.Fatalf("unreadable route snapshot status = %q", got)
	}
}

func waitForIPv6Status(t *testing.T, e *Engine, device string, want string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if got := e.DeviceIPv6Status(device); got == want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("IPv6 status did not become %q; got %q", want, e.DeviceIPv6Status(device))
}
