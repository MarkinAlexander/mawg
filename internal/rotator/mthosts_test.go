package rotator

// Таблица статических hosts MT (mthosts.go): сверка «свои / роутер / MT»,
// пересинхронизация - PUT только при расхождении, провал чтения записей
// роутера таблицу не трогает, флаг-файл внешнего скрипта. Адреса -
// документационные (RFC 5737).

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"mawg/internal/dnsmgr"
	"mawg/internal/magitrickle"
	"mawg/internal/platform/fake"
	"mawg/internal/store"
)

// fakeMTHosts - синтетический форк rev21+: версия и таблица hosts в
// памяти, PUT заменяет таблицу целиком (как настоящий).
type fakeMTHosts struct {
	mu      sync.Mutex
	ver     string
	noVer   bool // /api/v1/version отвечает 404 - бинарь без эндпоинта
	hosts   []magitrickle.DnsHostPair
	gets    int
	puts    int
	getFail bool // таблица не читается (500)
	putFail bool // таблица не принимается (400)
}

func (f *fakeMTHosts) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch {
		case r.URL.Path == "/api/v1/version":
			if f.noVer {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"version": f.ver})
		case r.URL.Path == "/api/v1/dns/hosts" && r.Method == http.MethodGet:
			f.gets++
			if f.getFail {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			_ = json.NewEncoder(w).Encode(magitrickle.DnsHostsState{Available: true, Hosts: f.hosts})
		case r.URL.Path == "/api/v1/dns/hosts" && r.Method == http.MethodPut:
			f.puts++
			if f.putFail {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": "записей больше 512"})
				return
			}
			var req struct {
				Hosts []magitrickle.DnsHostPair `json:"hosts"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			f.hosts = req.Hosts
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
}

func (f *fakeMTHosts) table() []magitrickle.DnsHostPair {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]magitrickle.DnsHostPair{}, f.hosts...)
}

func (f *fakeMTHosts) counts() (gets, puts int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.gets, f.puts
}

// syncedTable - таблица «свои + роутер» тестовой синтетики при пустом
// своём списке (ровно записи роутера).
var syncedTable = []magitrickle.DnsHostPair{
	{Name: "i.example.com", Address: "203.0.113.30"},
	{Name: "www.example.com", Address: "198.51.100.20"},
}

// mtHostsEnv - движок с Keenetic-бэкендом (ip host из running-config) и
// живым форком rev37; в таблице MT - устаревший адрес www.example.com.
func mtHostsEnv(t *testing.T) (*Engine, *store.Store, *fake.Fake, *fakeMTHosts, *httptest.Server) {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fakeMT := &fakeMTHosts{
		ver:   "0.8.2-rev37-mawg-dev",
		hosts: []magitrickle.DnsHostPair{{Name: "www.example.com", Address: "192.0.2.10"}},
	}
	srv := httptest.NewServer(fakeMT.handler())
	t.Cleanup(srv.Close)
	fb := fake.New()
	fb.NameOverride = store.PlatformKeenetic
	fb.ShellFn = func(script string) (string, error) {
		if strings.Contains(script, "show running-config") {
			return "ip host www.example.com 198.51.100.20\nip host i.example.com 203.0.113.30\n", nil
		}
		return "", nil
	}
	return New(st, fb, magitrickle.New(srv.URL)), st, fb, fakeMT, srv
}

func eventsContaining(st *store.Store, sub string) []string {
	var out []string
	for _, ev := range st.Events() {
		if strings.Contains(ev.Message, sub) {
			out = append(out, ev.Message)
		}
	}
	return out
}

func lastEvent(t *testing.T, st *store.Store) string {
	t.Helper()
	evs := st.Events()
	if len(evs) == 0 {
		return ""
	}
	return evs[len(evs)-1].Message
}

func TestMtHostsWantDedupsOwnAndRouter(t *testing.T) {
	own := []store.DnsHost{{ID: "h1", Name: "dzen.test", IPv4: "10.0.0.9"}}
	// на Keenetic своя запись стоит и в ip host - в таблице одна
	router := []dnsmgr.HostEntry{
		{Name: "dzen.test", IPv4: "10.0.0.9", Source: "ndm"},
		{Name: "nas.home", IPv4: "192.168.1.10", Source: "ndm"},
	}
	want := []magitrickle.DnsHostPair{{Name: "dzen.test", Address: "10.0.0.9"}, {Name: "nas.home", Address: "192.168.1.10"}}
	if got := mtHostsWant(own, router); len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("want %v, got %v", want, got)
	}
}

func TestMtHostsDiffClassifies(t *testing.T) {
	own := []store.DnsHost{{ID: "h1", Name: "own.test", IPv4: "10.0.0.1", IPv6: "fd00::1"}}
	router := []dnsmgr.HostEntry{
		{Name: "www.example.com", IPv4: "198.51.100.20"},
		{Name: "own.test", IPv4: "10.0.0.2"}, // внешний писатель сменил адрес своего имени
		{Name: "gone.test", IPv4: "10.0.0.7"},
	}
	have := []magitrickle.DnsHostPair{
		{Name: "www.example.com", Address: "192.0.2.10"}, // устаревшая копия
		{Name: "own.test", Address: "10.0.0.1"},
		{Name: "own.test", Address: "FD00:0:0:0:0:0:0:1"}, // та же v6 в другой записи
		{Name: "old-only.test", Address: "203.0.113.4"},   // имени нет ни у своих, ни у роутера
	}
	d := mtHostsDiff(own, router, have)
	if len(d.Stale) != 1 || d.Stale[0].Address != "192.0.2.10" {
		t.Fatalf("stale: %+v", d.Stale)
	}
	if len(d.MtOnly) != 1 || d.MtOnly[0].Name != "old-only.test" {
		t.Fatalf("mtOnly: %+v", d.MtOnly)
	}
	// не хватает чужого имени, нового адреса своего имени и нового адреса
	// из роутера; порядок стабильный - по имени
	if len(d.Missing) != 3 || d.Missing[0].Address != "10.0.0.7" || d.Missing[1].Address != "10.0.0.2" ||
		d.Missing[2].Address != "198.51.100.20" {
		t.Fatalf("missing: %+v", d.Missing)
	}
	// конфликт только по ipv4: ipv6-половины своего списка в ndm нет
	if len(d.Conflicts) != 1 || d.Conflicts[0] != (MtHostsConflict{Name: "own.test", Family: "ipv4", Own: "10.0.0.1", Router: "10.0.0.2"}) {
		t.Fatalf("conflicts: %+v", d.Conflicts)
	}
	if d.empty() {
		t.Fatal("сверка не пустая")
	}
	if empty := mtHostsDiff(own, router, mtHostsWant(own, router)); !empty.empty() {
		t.Fatalf("таблица = своим + роутер, а сверка не пустая: %+v", empty)
	}
}

func TestResyncMtHostsPutsOnlyOnDiff(t *testing.T) {
	e, st, _, fakeMT, _ := mtHostsEnv(t)
	ctx := context.Background()

	// панель видит расхождение до пересборки: старый адрес в MT, нового нет
	view := e.MtHostsStatus(ctx, []dnsmgr.HostEntry{{Name: "www.example.com", IPv4: "198.51.100.20"}})
	if !view.Capable || view.Synced || view.Error != "" || view.Count != 1 || len(view.Stale) != 1 || len(view.Missing) != 1 {
		t.Fatalf("статус до: %+v", view)
	}

	res, err := e.ResyncMtHosts(ctx, "тест")
	if err != nil {
		t.Fatal(err)
	}
	// ответ говорит о результате: таблица актуальна, расхождений нет
	if !res.Synced || !res.Changed || res.Count != 2 || res.Removed != 1 || res.Added != 2 || !res.empty() {
		t.Fatalf("результат: %+v", res)
	}
	if table := fakeMT.table(); len(table) != len(syncedTable) || table[0] != syncedTable[0] || table[1] != syncedTable[1] {
		t.Fatalf("таблица MT: %v", table)
	}
	if msg := lastEvent(t, st); !strings.Contains(msg, "пересинхронизирована (тест)") || !strings.Contains(msg, "www.example.com -> 192.0.2.10") {
		t.Fatalf("журнал: %q", msg)
	}

	// повтор: таблица актуальна - без PUT, без события
	res, err = e.ResyncMtHosts(ctx, "тест")
	if err != nil || res.Changed || !res.Synced {
		t.Fatalf("повтор: %+v, %v", res, err)
	}
	if _, puts := fakeMT.counts(); puts != 1 {
		t.Fatalf("PUT %d раз, want 1", puts)
	}
	if n := len(eventsContaining(st, "пересинхронизирована")); n != 1 {
		t.Fatalf("событий о пересборке %d, want 1", n)
	}

	// после удачи фоновая сверка ждёт своего тика
	if e.mtHostsDue() {
		t.Fatal("не по расписанию, а due")
	}
	e.tickN = 5
	if !e.mtHostsDue() {
		t.Fatal("тик 5 (300с) - пора, а не due")
	}
}

func TestResyncMtHostsRouterReadFailsNoPut(t *testing.T) {
	e, st, fb, fakeMT, _ := mtHostsEnv(t)
	fb.ShellFn = func(script string) (string, error) {
		return "", errors.New("ndmc недоступен")
	}
	_, err := e.ResyncMtHosts(context.Background(), "тест")
	if err == nil || !strings.Contains(err.Error(), "записи роутера не читаются") {
		t.Fatalf("err: %v", err)
	}
	// неполный снимок не должен вычистить из таблицы чужие записи
	if _, puts := fakeMT.counts(); puts != 0 || len(fakeMT.table()) != 1 {
		t.Fatalf("таблица тронута: puts=%d, %v", puts, fakeMT.table())
	}
	// провал = ближайший нечётный тик повторит
	if !e.mtHostsDue() {
		t.Fatal("после провала due обязан быть true")
	}
	// первые неудачи в журнал не идут
	if n := len(eventsContaining(st, "не синхронизирована")); n != 0 {
		t.Fatalf("преждевременное событие: %d", n)
	}
}

func TestResyncMtHostsUnsupportedQuiet(t *testing.T) {
	// старый форк (rev20)
	e, st, _, fakeMT, _ := mtHostsEnv(t)
	fakeMT.mu.Lock()
	fakeMT.ver = "0.8.2-rev20-mawg-dev"
	fakeMT.mu.Unlock()
	_, err := e.ResyncMtHosts(context.Background(), "тест")
	if !errors.Is(err, ErrMtHostsUnsupported) {
		t.Fatalf("rev20: err %v", err)
	}
	if gets, puts := fakeMT.counts(); gets != 0 || puts != 0 {
		t.Fatalf("старый форк не должен дёргаться: gets=%d puts=%d", gets, puts)
	}
	// не умеет - не провал: журнала нет, вернёмся на пятиминутном тике
	if n := len(st.Events()); n != 0 {
		t.Fatalf("событий %d, want 0: %v", n, st.Events())
	}
	if e.mtHostsDue() {
		t.Fatal("не умеет - каждый тик проверять незачем")
	}
	if view := e.MtHostsStatus(context.Background(), nil); view.Capable || view.Error != "" || !view.empty() {
		t.Fatalf("статус без rev21: %+v", view)
	}

	// бинарь без эндпоинта версии (404): то же самое
	fakeMT.mu.Lock()
	fakeMT.noVer = true
	fakeMT.mu.Unlock()
	if _, err := e.ResyncMtHosts(context.Background(), "тест"); !errors.Is(err, ErrMtHostsUnsupported) {
		t.Fatalf("без версии: err %v", err)
	}
	if gets, puts := fakeMT.counts(); gets != 0 || puts != 0 || len(st.Events()) != 0 {
		t.Fatalf("без версии: gets=%d puts=%d events=%d", gets, puts, len(st.Events()))
	}
}

func TestMtHostsAbsentQuiet(t *testing.T) {
	// mawg без MagiTrickle - легальная установка: порта нет, журнала нет,
	// панель молчит, тики пробуют снова (MT может появиться)
	e, st, _, fakeMT, srv := mtHostsEnv(t)
	srv.Close()
	_, err := e.ResyncMtHosts(context.Background(), "тест")
	if !errors.Is(err, ErrMtHostsUnsupported) {
		t.Fatalf("err: %v", err)
	}
	if _, puts := fakeMT.counts(); puts != 0 || len(st.Events()) != 0 || e.mtHosts.fails != 0 {
		t.Fatalf("MT нет, а шум есть: puts=%d events=%d fails=%d", puts, len(st.Events()), e.mtHosts.fails)
	}
	if !e.mtHostsDue() {
		t.Fatal("MT может появиться - тики обязаны пробовать")
	}
	if view := e.MtHostsStatus(context.Background(), nil); view.Capable || view.Error != "" {
		t.Fatalf("статус без MT: %+v", view)
	}
}

func TestMtHostsFailLoggedOnceThenRecovery(t *testing.T) {
	e, st, _, fakeMT, _ := mtHostsEnv(t)
	ctx := context.Background()
	fakeMT.mu.Lock()
	fakeMT.getFail = true
	fakeMT.mu.Unlock()
	for i := 0; i < mtHostsFailQuiet+2; i++ {
		if _, err := e.ResyncMtHosts(ctx, "тест"); err == nil {
			t.Fatal("таблица не читается, а ошибки нет")
		}
	}
	fails := eventsContaining(st, "не синхронизирована")
	if len(fails) != 1 || !strings.Contains(fails[0], "таблица MT не читается") {
		t.Fatalf("событий о провале %d, want 1: %v", len(fails), fails)
	}
	// неполной картины таблицу не трогаем
	if _, puts := fakeMT.counts(); puts != 0 {
		t.Fatalf("PUT при нечитаемой таблице: %d", puts)
	}
	view := e.MtHostsStatus(ctx, nil)
	if !view.Capable || !strings.Contains(view.Error, "не читается") {
		t.Fatalf("статус при отказе таблицы: %+v", view)
	}

	fakeMT.mu.Lock()
	fakeMT.getFail = false
	fakeMT.mu.Unlock()
	if _, err := e.ResyncMtHosts(ctx, "тест"); err != nil {
		t.Fatal(err)
	}
	if n := len(eventsContaining(st, "снова синхронизирована")); n != 1 {
		t.Fatalf("событий о возврате %d, want 1", n)
	}
	if _, puts := fakeMT.counts(); puts != 1 {
		t.Fatalf("после возврата MT таблица не пересобрана: puts=%d", puts)
	}
}

func TestMtHostsPutFailureReported(t *testing.T) {
	e, st, _, fakeMT, _ := mtHostsEnv(t)
	fakeMT.mu.Lock()
	fakeMT.putFail = true
	fakeMT.mu.Unlock()
	for i := 0; i < mtHostsFailQuiet+1; i++ {
		_, err := e.ResyncMtHosts(context.Background(), "тест")
		if err == nil || !strings.Contains(err.Error(), "MT не принял таблицу") || !strings.Contains(err.Error(), "записей больше 512") {
			t.Fatalf("err: %v", err)
		}
	}
	// отказ MT виден один раз с его причиной; таблица не тронута
	fails := eventsContaining(st, "не синхронизирована")
	if len(fails) != 1 || !strings.Contains(fails[0], "записей больше 512") {
		t.Fatalf("событий о провале %d, want 1: %v", len(fails), fails)
	}
	if table := fakeMT.table(); len(table) != 1 || table[0].Address != "192.0.2.10" {
		t.Fatalf("таблица тронута: %v", table)
	}
}

func TestMtHostsFlagTriggersResync(t *testing.T) {
	e, _, _, fakeMT, _ := mtHostsEnv(t)
	old := mtHostsFlagPath
	mtHostsFlagPath = filepath.Join(t.TempDir(), "mawg-dns-resync")
	t.Cleanup(func() { mtHostsFlagPath = old })

	// флага нет - ничего не происходит
	e.mtHostsFlag()
	if _, puts := fakeMT.counts(); puts != 0 {
		t.Fatal("без флага PUT")
	}
	if err := os.WriteFile(mtHostsFlagPath, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	e.mtHostsFlag()
	if _, puts := fakeMT.counts(); puts != 1 {
		t.Fatalf("флаг не сработал: puts=%d", puts)
	}
	if _, err := os.Stat(mtHostsFlagPath); !os.IsNotExist(err) {
		t.Fatal("флаг не снят")
	}
	e.mtHostsFlag()
	if _, puts := fakeMT.counts(); puts != 1 {
		t.Fatal("снятый флаг сработал повторно")
	}
}
