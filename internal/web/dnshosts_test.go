package web

// Карточка «Локальные записи» (115-док): GET отдаёт записи роутера
// (/etc/hosts OpenWrt + файл mawg) и свой список; PUT применяет свой
// список (OpenWrt: файл /etc/hosts.d/mawg + restart dnsmasq) и пишет стор.
// Таблица статических hosts MT (свои + роутер) пересобирается после
// каждой правки записей, GET отдаёт сверку, POST resync - принудительный.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mawg/internal/magitrickle"
	"mawg/internal/platform/fake"
	"mawg/internal/rotator"
	"mawg/internal/store"
)

// dnsHostsTestEnv - OpenWrt-синтетика: /etc/hosts (localhost, nas.home) и
// файл mawg (dzen.test). mtURL - адрес форка; недоступный = MT без
// статических hosts, хендлеры работают в одиночку.
func dnsHostsTestEnv(t *testing.T, mtURL string) (*httptest.Server, *store.Store, *[]string) {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var scripts []string
	fb := fake.New()
	fb.ShellFn = func(script string) (string, error) {
		scripts = append(scripts, script)
		switch {
		case strings.Contains(script, "cat /etc/hosts.d/mawg"):
			return "10.0.0.5 dzen.test\n", nil
		case strings.Contains(script, "cat /etc/hosts"):
			return "127.0.0.1 localhost\n192.168.1.10 nas.home\n", nil
		}
		return "", nil
	}
	magitrickle.SetShadowStorage(nil, nil)
	e := rotator.New(st, fb, magitrickle.New(mtURL))
	srv := New(st, e, fb, magitrickle.New(mtURL), "test", nil)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts, st, &scripts
}

func TestDNSHostsGetAndSet(t *testing.T) {
	ts, st, scripts := dnsHostsTestEnv(t, "http://127.0.0.1:1")

	// GET: записи роутера с источниками + свой список
	got := httpGetJSON(t, ts.URL+"/api/v1/dns/hosts")
	routerJSON, _ := got["router"].([]any)
	if len(routerJSON) != 3 {
		t.Fatalf("router записей %d, want 3 (localhost, nas.home, dzen.test): %v", len(routerJSON), got["router"])
	}
	own0, _ := got["own"].([]any)
	if len(own0) != 0 {
		t.Fatalf("свой список изначально пуст: %v", own0)
	}
	if got["v6Capable"] != true {
		t.Fatalf("OpenWrt: v6Capable true, got %v", got["v6Capable"])
	}

	// PUT своего списка: файл mawg + привязка addnhosts + restart dnsmasq
	resp, err := httpPut(ts.URL+"/api/v1/dns/hosts",
		`{"hosts":[{"id":"h1","name":"Dzen.Test.","ipv4":"10.0.0.9"},{"id":"h2","name":"nas6.home","ipv6":"fd00::9"}]}`)
	if err != nil {
		t.Fatal(err)
	}
	body := readBody(resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT hosts: status %d, body %s", resp.StatusCode, body)
	}
	joined := strings.Join(*scripts, "\n")
	if !strings.Contains(joined, "cat > /etc/hosts.d/mawg") ||
		!strings.Contains(joined, "10.0.0.9 dzen.test") ||
		!strings.Contains(joined, "fd00::9 nas6.home") {
		t.Fatalf("файл mawg не записан: %s", joined)
	}
	if !strings.Contains(joined, "addnhosts='/etc/hosts.d/mawg'") || !strings.Contains(joined, "/etc/init.d/dnsmasq restart") {
		t.Fatalf("addnhosts не привязан: %s", joined)
	}
	saved := st.DnsHosts()
	if len(saved) != 2 || saved[0].Name != "dzen.test" || saved[0].IPv4 != "10.0.0.9" || saved[1].IPv6 != "fd00::9" {
		t.Fatalf("стор: %+v", saved)
	}

	// GET после PUT: own=true у своей записи в выборке роутера
	got = httpGetJSON(t, ts.URL+"/api/v1/dns/hosts")
	routerJSON, _ = got["router"].([]any)
	var dzenSeen, dzenOwn bool
	for _, r := range routerJSON {
		m, _ := r.(map[string]any)
		if m["name"] == "dzen.test" {
			dzenSeen = true
			dzenOwn, _ = m["own"].(bool)
		}
	}
	if !dzenSeen || !dzenOwn {
		t.Fatalf("dzen.test не помечен своим: seen=%v own=%v", dzenSeen, dzenOwn)
	}
	own1, _ := got["own"].([]any)
	if len(own1) != 2 {
		t.Fatalf("свой список после PUT: %d, want 2", len(own1))
	}

	// валидация: кривой IP - 400
	resp, err = httpPut(ts.URL+"/api/v1/dns/hosts", `{"hosts":[{"name":"x.test","ipv4":"не ip"}]}`)
	if err != nil {
		t.Fatal(err)
	}
	body = readBody(resp)
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "кривой IP") {
		t.Fatalf("валидация: status %d, body %s", resp.StatusCode, body)
	}
}

func httpPostJSON(t *testing.T, url, body string) (int, map[string]any) {
	t.Helper()
	resp, err := http.Post(url, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	raw := readBody(resp)
	var m map[string]any
	if err := json.NewDecoder(strings.NewReader(raw)).Decode(&m); err != nil {
		t.Fatalf("%s: не json: %s", url, raw)
	}
	return resp.StatusCode, m
}

func mtTableEqual(got []magitrickle.DnsHostPair, want []magitrickle.DnsHostPair) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range want {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

// dnsHostsMTEnv - живой форк rev37; в таблице MT устаревший адрес nas.home
// (имя у роутера есть, адрес другой) и чужое имя, которого нет ни у
// своих, ни у роутера.
func dnsHostsMTEnv(t *testing.T) (*httptest.Server, *store.Store, *fakeMTAPI) {
	t.Helper()
	mt := &fakeMTAPI{
		ver: "0.8.2-rev37-mawg-dev",
		hosts: []magitrickle.DnsHostPair{
			{Name: "nas.home", Address: "192.168.1.99"},
			{Name: "old.test", Address: "10.9.9.9"},
		},
	}
	mtSrv := httptest.NewServer(mt.handler())
	t.Cleanup(mtSrv.Close)
	ts, st, _ := dnsHostsTestEnv(t, mtSrv.URL)
	return ts, st, mt
}

// routerOnlyTable - таблица «записи роутера» тестовой синтетики (свой
// список пуст).
var routerOnlyTable = []magitrickle.DnsHostPair{
	{Name: "dzen.test", Address: "10.0.0.5"},
	{Name: "localhost", Address: "127.0.0.1"},
	{Name: "nas.home", Address: "192.168.1.10"},
}

func TestDNSHostsMtViewAndResync(t *testing.T) {
	ts, _, mt := dnsHostsMTEnv(t)

	// GET: сверка трёх источников видна панели до пересборки
	got := httpGetJSON(t, ts.URL+"/api/v1/dns/hosts")
	mtView, _ := got["mt"].(map[string]any)
	if mtView["capable"] != true || mtView["synced"] != false {
		t.Fatalf("mt: %v", mtView)
	}
	if stale, _ := mtView["stale"].([]any); len(stale) != 1 || stale[0].(map[string]any)["address"] != "192.168.1.99" {
		t.Fatalf("stale: %v", mtView["stale"])
	}
	if only, _ := mtView["mtOnly"].([]any); len(only) != 1 || only[0].(map[string]any)["name"] != "old.test" {
		t.Fatalf("mtOnly: %v", mtView["mtOnly"])
	}
	if missing, _ := mtView["missing"].([]any); len(missing) != 3 {
		t.Fatalf("missing: %v (хотели dzen.test, localhost, новый nas.home)", mtView["missing"])
	}
	// пустые списки - массивы, а не null: панель считает длины
	if conflicts, ok := mtView["conflicts"].([]any); !ok || len(conflicts) != 0 {
		t.Fatalf("conflicts должен быть []: %v", mtView["conflicts"])
	}

	// кнопка «Синхронизировать MT»: таблица = записи роутера, один PUT
	code, res := httpPostJSON(t, ts.URL+"/api/v1/dns/hosts/resync", "")
	mtView, _ = res["mt"].(map[string]any)
	if code != http.StatusOK || mtView["changed"] != true {
		t.Fatalf("resync: %d %v", code, res)
	}
	if mtView["synced"] != true || mtView["count"] != float64(3) || mtView["removed"] != float64(2) || mtView["added"] != float64(3) {
		t.Fatalf("mt после: %v", mtView)
	}
	mt.mu.Lock()
	puts, table := mt.hostPuts, append([]magitrickle.DnsHostPair{}, mt.hosts...)
	mt.mu.Unlock()
	if puts != 1 || !mtTableEqual(table, routerOnlyTable) {
		t.Fatalf("таблица MT: puts=%d, %v", puts, table)
	}

	// GET после: актуальна
	got = httpGetJSON(t, ts.URL+"/api/v1/dns/hosts")
	mtView, _ = got["mt"].(map[string]any)
	if mtView["synced"] != true {
		t.Fatalf("mt после GET: %v", mtView)
	}

	// повтор: PUT нет, changed в ответе нет
	code, res = httpPostJSON(t, ts.URL+"/api/v1/dns/hosts/resync", "")
	mtView, _ = res["mt"].(map[string]any)
	if code != http.StatusOK || mtView["changed"] != nil || mtView["synced"] != true {
		t.Fatalf("повторный resync: %d %v", code, res)
	}
	mt.mu.Lock()
	puts = mt.hostPuts
	mt.mu.Unlock()
	if puts != 1 {
		t.Fatalf("лишний PUT: %d", puts)
	}
}

func TestDNSHostsSetResyncsMt(t *testing.T) {
	ts, st, mt := dnsHostsMTEnv(t)
	resp, err := httpPut(ts.URL+"/api/v1/dns/hosts",
		`{"hosts":[{"name":"own.test","ipv4":"10.0.0.9"},{"name":"nas6.home","ipv6":"fd00::9"}]}`)
	if err != nil {
		t.Fatal(err)
	}
	body := readBody(resp)
	if resp.StatusCode != http.StatusOK || strings.Contains(body, "mtError") {
		t.Fatalf("PUT hosts: status %d, body %s", resp.StatusCode, body)
	}
	// таблица = свой список + записи роутера, одним PUT после правки
	want := []magitrickle.DnsHostPair{
		{Name: "dzen.test", Address: "10.0.0.5"},
		{Name: "localhost", Address: "127.0.0.1"},
		{Name: "nas.home", Address: "192.168.1.10"},
		{Name: "nas6.home", Address: "fd00::9"},
		{Name: "own.test", Address: "10.0.0.9"},
	}
	mt.mu.Lock()
	puts, table := mt.hostPuts, append([]magitrickle.DnsHostPair{}, mt.hosts...)
	mt.mu.Unlock()
	if puts != 1 || !mtTableEqual(table, want) {
		t.Fatalf("таблица MT: puts=%d, %v", puts, table)
	}
	if len(st.DnsHosts()) != 2 {
		t.Fatalf("свой список не сохранён: %+v", st.DnsHosts())
	}
}

func TestDNSHostsRouterSetResyncsMt(t *testing.T) {
	ts, _, mt := dnsHostsMTEnv(t)
	code, res := httpPostJSON(t, ts.URL+"/api/v1/dns/hosts/router", `{"op":"del","name":"localhost","ipv4":"127.0.0.1"}`)
	if code != http.StatusOK || res["mtError"] != nil {
		t.Fatalf("del: %d %v", code, res)
	}
	mt.mu.Lock()
	puts, table := mt.hostPuts, append([]magitrickle.DnsHostPair{}, mt.hosts...)
	mt.mu.Unlock()
	if puts != 1 || !mtTableEqual(table, routerOnlyTable) {
		t.Fatalf("после del таблица MT: puts=%d, %v", puts, table)
	}
}

func TestDNSHostsMtFailureDoesNotCancelApply(t *testing.T) {
	ts, st, mt := dnsHostsMTEnv(t)
	mt.mu.Lock()
	mt.hostPutFail = true
	mt.mu.Unlock()
	resp, err := httpPut(ts.URL+"/api/v1/dns/hosts", `{"hosts":[{"name":"own.test","ipv4":"10.0.0.9"}]}`)
	if err != nil {
		t.Fatal(err)
	}
	body := readBody(resp)
	// список применён в роутер и сохранён; отказ MT - предупреждением
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "не принял таблицу") || !strings.Contains(body, "записей больше 512") {
		t.Fatalf("PUT hosts: status %d, body %s", resp.StatusCode, body)
	}
	if len(st.DnsHosts()) != 1 {
		t.Fatalf("свой список не сохранён: %+v", st.DnsHosts())
	}
}

func TestDNSHostsResyncOldRev(t *testing.T) {
	mt := &fakeMTAPI{} // rev19 - статических hosts нет
	mtSrv := httptest.NewServer(mt.handler())
	t.Cleanup(mtSrv.Close)
	ts, _, _ := dnsHostsTestEnv(t, mtSrv.URL)
	code, res := httpPostJSON(t, ts.URL+"/api/v1/dns/hosts/resync", "")
	if code != http.StatusNotImplemented || !strings.Contains(res["error"].(string), "rev21") {
		t.Fatalf("resync на rev19: %d %v", code, res)
	}
	got := httpGetJSON(t, ts.URL+"/api/v1/dns/hosts")
	mtView, _ := got["mt"].(map[string]any)
	if mtView["capable"] != false {
		t.Fatalf("mt на rev19: %v", mtView)
	}
	if mtView["stale"] == nil {
		t.Fatalf("пустые списки обязаны быть массивами: %v", mtView)
	}
}

// MT нет вовсе (порт закрыт): mawg без MagiTrickle - легальная установка,
// GET молчит, resync честно говорит «не поддерживается», применить свой
// список это не мешает (как и раньше).
func TestDNSHostsWithoutMagitrickle(t *testing.T) {
	ts, st, _ := dnsHostsTestEnv(t, "http://127.0.0.1:1")
	got := httpGetJSON(t, ts.URL+"/api/v1/dns/hosts")
	mtView, _ := got["mt"].(map[string]any)
	if mtView["capable"] != false {
		t.Fatalf("mt: %v", mtView)
	}
	if _, has := mtView["error"]; has {
		t.Fatalf("без MT предупреждения быть не должно: %v", mtView)
	}
	code, res := httpPostJSON(t, ts.URL+"/api/v1/dns/hosts/resync", "")
	if code != http.StatusNotImplemented || !strings.Contains(res["error"].(string), "rev21") {
		t.Fatalf("resync без MT: %d %v", code, res)
	}
	resp, err := httpPut(ts.URL+"/api/v1/dns/hosts", `{"hosts":[{"name":"own.test","ipv4":"10.0.0.9"}]}`)
	if err != nil {
		t.Fatal(err)
	}
	body := readBody(resp)
	if resp.StatusCode != http.StatusOK || strings.Contains(body, "mtError") || len(st.DnsHosts()) != 1 {
		t.Fatalf("PUT без MT: status %d, body %s, стор %+v", resp.StatusCode, body, st.DnsHosts())
	}
}
