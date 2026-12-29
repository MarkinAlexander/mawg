package web

// Бандлы принимают ЧУЖИЕ туннели (SysTunnels) в члены: фоллбек «tun9
// постороннего софта основной, пул запасной» - кейс владельца 12.11.
// Раньше резолвер знал только слоты mawg - «участник tun9 не найден»,
// хотя UI-пикер (берёт /ifaces) tun9 показывал.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mawg/internal/magitrickle"
	"mawg/internal/platform"
	"mawg/internal/platform/fake"
	"mawg/internal/rotator"
	"mawg/internal/store"
)

func TestBundleAcceptsForeignTunnelMember(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fb := fake.New()
	fb.TunnelsOverride = []platform.SlotInfo{{Device: "tun9", LinkUp: true}}
	e := rotator.New(st, fb, magitrickle.New("http://127.0.0.1:1"))
	srv := New(st, e, fb, nil, "test", nil)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	resp, err := http.Post(ts.URL+"/api/v1/bundles", "application/json",
		strings.NewReader(`{"name":"tg","members":["tun9"],"groups":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	body := readBody(resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("создание бандла с чужим туннелем: status %d, body %s", resp.StatusCode, body)
	}

	// несуществующее имя по-прежнему отвергается
	resp, err = http.Post(ts.URL+"/api/v1/bundles", "application/json",
		strings.NewReader(`{"name":"bad","members":["tun99"],"groups":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode == http.StatusOK {
		t.Fatal("несуществующий участник не должен приниматься")
	}
}

// Мёртвые ссылки набора видны пользователю: группа пересоздана (id
// сменился) или участник удалён - набор молча не переключает; issues в
// /bundles - причина прямо в карточке (кейс владельца 12.11: 2ip-test
// ссылался на несуществующую группу и никогда не переключался)
func TestBundleIssuesReported(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fb := fake.New()
	fb.TunnelsOverride = []platform.SlotInfo{{Device: "tun9", LinkUp: true}}
	f := &fakeMT{version: "0.8.2-rev22", groups: []magitrickle.Group{
		{ID: "g1", Name: "telegram", Interface: "tun9"},
	}}
	mt := httptest.NewServer(f.handler())
	t.Cleanup(mt.Close)
	e := rotator.New(st, fb, magitrickle.New("http://127.0.0.1:1"))
	srv := New(st, e, fb, magitrickle.New(mt.URL), "test", nil)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	// через store напрямую: API-создание отвергло бы мёртвого участника,
	// а стейл-ссылки появляются ПОСЛЕ создания (пересоздание группы,
	// удаление пула) - ровно как в жизни
	if _, err := st.CreateBundle(store.Bundle{
		Name:    "tg",
		Members: []string{"tun9", "nwg99"},
		Groups:  []string{"g1", "dead-id"},
	}); err != nil {
		t.Fatal(err)
	}
	got := httpGetJSON(t, ts.URL+"/api/v1/bundles")
	list, _ := got["bundles"].([]any)
	first, _ := list[0].(map[string]any)
	issues, _ := first["issues"].([]any)
	joined := ""
	for _, i := range issues {
		joined += i.(string) + "\n"
	}
	if !strings.Contains(joined, "группа dead-id не существует") {
		t.Fatalf("мёртвая группа не показана: %q", joined)
	}
	if !strings.Contains(joined, "участник nwg99 не найден") {
		t.Fatalf("мёртвый участник не показан: %q", joined)
	}
	if strings.Contains(joined, "tun9") || strings.Contains(joined, "g1") {
		t.Fatalf("живые ссылки не должны помечаться: %q", joined)
	}
}

// настройки наборов: способ оценки и гистерезис читаются, пишутся и
// отвергают кривые значения (слово владельца 23.11: задавать явно)
func TestBundleRulesAPI(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fb := fake.New()
	e := rotator.New(st, fb, magitrickle.New("http://127.0.0.1:1"))
	ts := httptest.NewServer(New(st, e, fb, nil, "test", nil).Handler())
	t.Cleanup(ts.Close)

	got := httpGetJSON(t, ts.URL+"/api/v1/mt/bundle-rules")
	if got["healthSource"] != "probe" || got["failCycles"] != float64(2) || got["restoreCycles"] != float64(3) {
		t.Fatalf("дефолты: %v", got)
	}

	code, _ := httpDo(t, ts.URL, "PUT", "/api/v1/mt/bundle-rules", `{"healthSource":"state","failCycles":5,"restoreCycles":10}`)
	if code != 200 {
		t.Fatalf("put: %d", code)
	}
	if s := st.Settings(); s.HealthSource != "state" || s.BundleFailCycles != 5 || s.BundleRestoreCycles != 10 {
		t.Fatalf("не сохранилось: %+v", s)
	}
	got = httpGetJSON(t, ts.URL+"/api/v1/mt/bundle-rules")
	if got["healthSource"] != "state" || got["failCycles"] != float64(5) || got["restoreCycles"] != float64(10) {
		t.Fatalf("после сохранения: %v", got)
	}

	for _, body := range []string{
		`{"healthSource":"magic","failCycles":2,"restoreCycles":3}`,
		`{"healthSource":"probe","failCycles":0,"restoreCycles":3}`,
		`{"healthSource":"probe","failCycles":2,"restoreCycles":21}`,
	} {
		if code, _ := httpDo(t, ts.URL, "PUT", "/api/v1/mt/bundle-rules", body); code != 400 {
			t.Fatalf("%s: хочу 400, got %d", body, code)
		}
	}
}

// /bundles отдаёт здоровье участников: пул без подтверждения пробой -
// «ждёт», неизвестный интерфейс - «не найден»
func TestBundleMemberHealthReported(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreatePool("p1", store.PoolSettings{Platform: store.PlatformKeenetic, KeeneticSlot: "Wireguard1"}); err != nil {
		t.Fatal(err)
	}
	fb := fake.New()
	fb.TunnelsOverride = []platform.SlotInfo{{Device: "tun9", LinkUp: true}}
	e := rotator.New(st, fb, magitrickle.New("http://127.0.0.1:1"))
	ts := httptest.NewServer(New(st, e, fb, nil, "test", nil).Handler())
	t.Cleanup(ts.Close)
	if _, err := st.CreateBundle(store.Bundle{Name: "tg", Members: []string{"p1", "nwg99"}, Groups: []string{"g1"}}); err != nil {
		t.Fatal(err)
	}

	got := httpGetJSON(t, ts.URL+"/api/v1/bundles")
	list, _ := got["bundles"].([]any)
	first, _ := list[0].(map[string]any)
	health, _ := first["memberHealth"].(map[string]any)
	p1, _ := health["p1"].(map[string]any)
	if p1["ok"] != false || p1["note"] != "ждёт подтверждения пробой" {
		t.Fatalf("p1: %v", p1)
	}
	unknown, _ := health["nwg99"].(map[string]any)
	if unknown["ok"] != false || unknown["note"] != "интерфейс не найден" {
		t.Fatalf("nwg99: %v", unknown)
	}
}

// Флаги мёртвых ссылок в payload'ах (аудит dangling-ссылок, кейс
// владельца 12.11 - dns-tunnel смотрел на имя пула, не устройства):
// ifaceDead у групп MT, poolDead у зон, fallbackDead у пулов
func TestDeadRefFlags(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fb := fake.New()
	fb.TunnelsOverride = []platform.SlotInfo{{Device: "tun9", LinkUp: true}}
	// карта линков ядра как на роутере: tun9 есть, dead0 нет; без стаба
	// линукс-CI возьмёт своё настоящее ядро и посчитает tun9 мёртвым
	oldLinks := linkStatesFn
	linkStatesFn = func() map[string]bool { return map[string]bool{"tun9": true} }
	t.Cleanup(func() { linkStatesFn = oldLinks })
	f := &fakeMT{version: "0.8.2-rev22", groups: []magitrickle.Group{
		{ID: "g1", Name: "dead-iface", Interface: "dead0"},
		{ID: "g2", Name: "alive-iface", Interface: "tun9"},
	}}
	mt := httptest.NewServer(f.handler())
	t.Cleanup(mt.Close)
	e := rotator.New(st, fb, magitrickle.New("http://127.0.0.1:1"))
	srv := New(st, e, fb, magitrickle.New(mt.URL), "test", nil)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	for _, name := range []string{"alive", "pfall", "zpool"} {
		if _, err := st.CreatePool(name, store.PoolSettings{Platform: store.PlatformOpenwrt}); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.UpdatePool("pfall", store.PoolSettings{Platform: store.PlatformOpenwrt, Fallback: "pool:gone"}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetDnsZones([]store.DnsZone{{ID: "z1", Zone: "zdead.example", Upstreams: []string{"10.0.0.1:53"}, Pool: "zpool", Enable: true}}); err != nil {
		t.Fatal(err)
	}
	if err := st.DeletePool("zpool"); err != nil {
		t.Fatal(err)
	}

	groups := httpGetJSON(t, ts.URL+"/api/v1/mt/groups")
	glist, _ := groups["groups"].([]any)
	byID := map[string]map[string]any{}
	for _, g := range glist {
		m, _ := g.(map[string]any)
		byID[m["id"].(string)] = m
	}
	if byID["g1"]["ifaceDead"] != true {
		t.Fatalf("мёртвый iface не помечен: %v", byID["g1"])
	}
	if v, ok := byID["g2"]["ifaceDead"]; ok && v == true {
		t.Fatalf("живой iface помечен мёртвым: %v", byID["g2"])
	}

	zones := httpGetJSON(t, ts.URL+"/api/v1/dns/zones")
	zlist, _ := zones["zones"].([]any)
	z1, _ := zlist[0].(map[string]any)
	if z1["poolDead"] != true {
		t.Fatalf("мёртвый пул зоны не помечен: %v", z1)
	}

	status := httpGetJSON(t, ts.URL+"/api/v1/status")
	plist, _ := status["pools"].([]any)
	fallDead, aliveDead := false, false
	for _, p := range plist {
		m, _ := p.(map[string]any)
		switch m["name"] {
		case "pfall":
			fallDead = m["fallbackDead"] == true
		case "alive":
			aliveDead = m["fallbackDead"] == true
		}
	}
	if !fallDead {
		t.Fatal("мёртвый fallback пула не помечен")
	}
	if aliveDead {
		t.Fatal("живой пул помечен мёртвым fallback'ом")
	}
}

// Группа из набора помечена в /mt/groups (bundle = имя набора): панель
// бейджит карточку и залочивает маршрут в редакторе группы - выбор
// интерфейса «в шестерёнке» набор перепишет в течение минуты (кейс
// владельца 01.12: менял основной/запасной у группы из набора tg)
func TestGroupInBundleMarked(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fb := fake.New()
	fb.TunnelsOverride = []platform.SlotInfo{{Device: "tun9", LinkUp: true}}
	f := &fakeMT{version: "0.8.2-rev23", groups: []magitrickle.Group{
		{ID: "g1", Name: "telegram", Interface: "tun9"},
		{ID: "g2", Name: "telega", Interface: "nwg7"},
	}}
	mt := httptest.NewServer(f.handler())
	t.Cleanup(mt.Close)
	e := rotator.New(st, fb, magitrickle.New("http://127.0.0.1:1"))
	ts := httptest.NewServer(New(st, e, fb, magitrickle.New(mt.URL), "test", nil).Handler())
	t.Cleanup(ts.Close)

	if _, err := st.CreateBundle(store.Bundle{Name: "tg", Members: []string{"tun9"}, Groups: []string{"g1"}}); err != nil {
		t.Fatal(err)
	}

	got := httpGetJSON(t, ts.URL+"/api/v1/mt/groups")
	glist, _ := got["groups"].([]any)
	byID := map[string]map[string]any{}
	for _, g := range glist {
		m, _ := g.(map[string]any)
		byID[m["id"].(string)] = m
	}
	if byID["g1"]["bundle"] != "tg" {
		t.Fatalf("группа из набора не помечена: %v", byID["g1"])
	}
	if v, ok := byID["g2"]["bundle"]; ok && v != "" {
		t.Fatalf("посторонняя группа помечена набором: %v", byID["g2"])
	}
}
