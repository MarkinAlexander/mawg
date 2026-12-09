package rotator

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"mawg/internal/cascade"
	"mawg/internal/magitrickle"
	"mawg/internal/store"
)

// стенд: sniq-демон с нарастающей таблицей + MT с одной доменной группой
func sniqStands(t *testing.T) (sniqURL, mtURL string, mtState *[]magitrickle.Group, puts *int32) {
	t.Helper()
	magitrickle.SetShadowStorage(nil, nil)
	var seq atomic.Uint64
	sniqSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/healthz":
			w.Write([]byte("ok\n"))
		case "/api/v1/dump":
			s := seq.Add(1)
			entries := []map[string]any{
				{"name": "a.example.com", "ip": "1.2.3.4", "cidr": "1.2.3.4/32", "family": 4, "last_seen": time.Now().Unix()},
			}
			if s > 1 {
				entries = append(entries,
					map[string]any{"name": "other.net", "ip": "5.6.7.8", "cidr": "5.6.7.8/32", "family": 4, "last_seen": time.Now().Unix()})
			}
			json.NewEncoder(w).Encode(map[string]any{
				"epoch": 1, "seq": s, "full": r.URL.Query().Get("since") == "0", "entries": entries,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(sniqSrv.Close)

	state := &[]magitrickle.Group{{
		ID: "g1", Name: "сервис", Interface: "wg0", Enable: true,
		Rules: []magitrickle.Rule{
			{ID: "r1", Type: "namespace", Rule: "example.com", Enable: true},
			{ID: "r2", Type: "regex", Rule: `zz(?=x)`, Enable: true}, // вне stdlib - Skipped
		},
	}}
	var putCount int32
	mt := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/groups":
			json.NewEncoder(w).Encode(map[string]any{"groups": *state})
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
			*state = req.Groups
			atomic.AddInt32(&putCount, 1)
			w.WriteHeader(200)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(mt.Close)
	return sniqSrv.URL, mt.URL, state, &putCount
}

func newTestSniqWorker(t *testing.T, sniqURL, mtURL string) (*sniqWorker, *store.Store) {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetSniqSettings(true, sniqURL, ""); err != nil {
		t.Fatal(err)
	}
	mtClient := magitrickle.New(mtURL)
	casc := cascade.New(st, mtClient)
	return newSniqWorker(st, mtClient, casc), st
}

func managedRules(g magitrickle.Group) []string {
	var out []string
	for _, r := range g.Rules {
		if r.Name == "sniq" && r.Type == "subnet" {
			out = append(out, r.Rule)
		}
	}
	return out
}

func TestSniqWorkerLearnsAndSyncs(t *testing.T) {
	sniqURL, mtURL, state, puts := sniqStands(t)
	w, st := newTestSniqWorker(t, sniqURL, mtURL)
	ctx := context.Background()

	w.tick(ctx)

	snap := w.learned.Snapshot()
	if len(snap["g1"]) != 1 || snap["g1"][0] != "1.2.3.4/32" {
		t.Fatalf("выучено: %v", snap)
	}
	if got := managedRules((*state)[0]); len(got) != 1 || got[0] != "1.2.3.4/32" {
		t.Fatalf("managed в MT: %v", got)
	}
	// other.net не матчится - второго адреса быть не должно
	if got := managedRules((*state)[0]); len(got) != 1 {
		t.Fatalf("лишний адрес: %v", got)
	}
	stops := atomic.LoadInt32(puts)
	if stops != 1 {
		t.Fatalf("PUT count: %d", stops)
	}
	status := w.status()
	if !status.Healthy || !status.Enabled || status.Total != 1 || status.Groups["g1"] != 1 {
		t.Fatalf("status: %+v", status)
	}

	// второй тик: other.net появился в дельте, но не в правилах группы - без записи
	w.tick(ctx)
	if got := managedRules((*state)[0]); len(got) != 1 {
		t.Fatalf("после второго тика: %v", got)
	}
	if atomic.LoadInt32(puts) != 1 {
		t.Fatalf("лишний PUT: %d", atomic.LoadInt32(puts))
	}

	// выключение - демонтаж
	if err := st.SetSniqSettings(false, sniqURL, ""); err != nil {
		t.Fatal(err)
	}
	w.tick(ctx)
	if got := managedRules((*state)[0]); len(got) != 0 {
		t.Fatalf("демонтаж: %v", got)
	}
	if w.status().Enabled {
		t.Fatal("статус видит выключение")
	}
}

// кейс владельца 09.12: правило выключили - выученный по нему адрес
// должен уйти из группы следующим тиком ( окно антиспама надо перевести),
// а не суточным age-out
func TestSniqWorkerRuleDisabledDropsAddress(t *testing.T) {
	sniqURL, mtURL, state, _ := sniqStands(t)
	w, _ := newTestSniqWorker(t, sniqURL, mtURL)
	ctx := context.Background()

	w.tick(ctx)
	if got := managedRules((*state)[0]); len(got) != 1 || got[0] != "1.2.3.4/32" {
		t.Fatalf("выучено и записано: %v", got)
	}

	// выключаем единственное доменное правило группы (regex вне stdlib
	// в матчинге не участвует) - матчер пустеет
	(*state)[0].Rules[0].Enable = false
	// окно антиспама: переводишь часы за 2 минуты
	base := time.Now()
	w.mu.Lock()
	w.now = func() time.Time { return base.Add(sniqSyncMinInterval + time.Second) }
	w.mu.Unlock()

	w.tick(ctx)

	if got := managedRules((*state)[0]); len(got) != 0 {
		t.Fatalf("выключенное правило: адреса должны сняться, остались %v", got)
	}
	if snap := w.learned.Snapshot(); len(snap["g1"]) != 0 {
		t.Fatalf("выученное должно опустеть: %v", snap)
	}
}

func TestSniqWorkerSickSupervision(t *testing.T) {
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	t.Cleanup(dead.Close)
	_, mtURL, state, _ := sniqStands(t)
	(*state)[0].Rules = append((*state)[0].Rules, magitrickle.Rule{
		ID: "sn", Type: "subnet", Rule: "1.2.3.4/32", Name: "sniq", Enable: true,
	})
	w, _ := newTestSniqWorker(t, dead.URL, mtURL)
	ctx := context.Background()

	var restarts int32
	w.Restart = func(ctx context.Context) error { atomic.AddInt32(&restarts, 1); return nil }
	w.BinPresent = func() bool { return true }

	w.tick(ctx)
	w.tick(ctx)
	if atomic.LoadInt32(&restarts) != 0 {
		t.Fatal("рано рестартовать")
	}
	w.tick(ctx) // третий больной тик - рестарт
	if atomic.LoadInt32(&restarts) != 1 {
		t.Fatalf("рестарты: %d", atomic.LoadInt32(&restarts))
	}
	if w.status().Healthy {
		t.Fatal("болезнь видна в статусе")
	}
	// бюджет: ещё три больных тика - второй рестарт, дальше окно ещё позволяет,
	// но не бесконечно: 6 в час
	for i := 0; i < 9; i++ {
		w.tick(ctx)
	}
	if n := atomic.LoadInt32(&restarts); n > sniqRestartCap {
		t.Fatalf("бюджет превышен: %d", n)
	}
	// выключенная интеграция не рестартует
	if err := w.store.SetSniqSettings(false, dead.URL, ""); err != nil {
		t.Fatal(err)
	}
	before := atomic.LoadInt32(&restarts)
	for i := 0; i < 6; i++ {
		w.tick(ctx)
	}
	if atomic.LoadInt32(&restarts) != before {
		t.Fatal("выключенный sniq не рестартуем")
	}
}

func TestSniqWorkerStartsDisabledAndDemounts(t *testing.T) {
	sniqURL, mtURL, state, _ := sniqStands(t)
	// managed-правила остались с прошлого прогона, интеграция выключена
	(*state)[0].Rules = append((*state)[0].Rules, magitrickle.Rule{
		ID: "sn", Type: "subnet", Rule: "1.2.3.4/32", Name: "sniq", Enable: true,
	})
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetSniqSettings(false, sniqURL, ""); err != nil {
		t.Fatal(err)
	}
	mtClient := magitrickle.New(mtURL)
	w := newSniqWorker(st, mtClient, cascade.New(st, mtClient))

	w.tick(context.Background())
	if got := managedRules((*state)[0]); len(got) != 0 {
		t.Fatalf("старт при выключенной интеграции должен дотянуть демонтаж: %v", got)
	}
	// повторные тики не дёргают демонтаж зря
	w.tick(context.Background())
	if got := managedRules((*state)[0]); len(got) != 0 {
		t.Fatalf("демонтаж не должен возвращаться: %v", got)
	}
}

func TestSniqWorkerURLChangeResets(t *testing.T) {
	sniqURL, mtURL, state, _ := sniqStands(t)
	// второй живой sniq с пустой таблицей и другой эпохой
	var empty atomic.Int64
	sniq2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/healthz":
			w.Write([]byte("ok\n"))
		case "/api/v1/dump":
			json.NewEncoder(w).Encode(map[string]any{
				"epoch": 9, "seq": empty.Add(1), "full": true, "entries": []map[string]any{},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(sniq2.Close)

	w, st := newTestSniqWorker(t, sniqURL, mtURL)
	ctx := context.Background()
	w.tick(ctx)
	if len(managedRules((*state)[0])) != 1 {
		t.Fatal("научился")
	}
	// окно антиспама: переводим часы за 2 минуты
	base := time.Now()
	w.mu.Lock()
	w.now = func() time.Time { return base.Add(sniqSyncMinInterval + time.Second) }
	w.mu.Unlock()
	// смена адреса - курсор сброшен, выученное пересобрано с нуля (пусто)
	if err := st.SetSniqSettings(true, sniq2.URL, ""); err != nil {
		t.Fatal(err)
	}
	w.tick(ctx)
	snap := w.learned.Snapshot()
	if len(snap["g1"]) != 0 {
		t.Fatalf("после смены адреса: %v", snap)
	}
	if len(managedRules((*state)[0])) != 0 {
		t.Fatal("managed-правила сняты после пересборки")
	}
}
