package rotator

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mawg/internal/magitrickle"
	"mawg/internal/platform/fake"
	"mawg/internal/store"
)

type restartCountingBackend struct {
	*fake.Fake
	restarts *atomic.Int32
}

func (b *restartCountingBackend) RestartMagitrickle() error {
	b.restarts.Add(1)
	return nil
}

// стоковый MT с грязными nf-объектами: PUT валится до рестарта демона,
// после рестарта та же запись проходит - applyGroupChanges обязан сам
// рестартнуть и повторить один раз.
func TestApplyGroupChangesRetriesAfterRestart(t *testing.T) {
	magitrickle.SetShadowStorage(nil, nil)
	var restarts atomic.Int32
	state := []magitrickle.Group{{ID: "g1", Name: "a", Enable: true}}
	mt := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/groups":
			json.NewEncoder(w).Encode(map[string]any{"groups": state})
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/groups":
			if restarts.Load() == 0 {
				w.WriteHeader(500)
				return
			}
			var req struct {
				Groups []magitrickle.Group `json:"groups"`
			}
			json.NewDecoder(r.Body).Decode(&req)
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
	rb := &restartCountingBackend{Fake: fake.New(), restarts: &restarts}
	e := New(st, rb, magitrickle.New(mt.URL))
	e.mtRestarts = nil

	err = e.applyGroupChanges("test", func(groups []magitrickle.Group) bool {
		return true // запись, которая на грязном MT падает
	})
	if err != nil {
		t.Fatalf("ретрай не спас запись: %v", err)
	}
	if restarts.Load() != 1 {
		t.Fatalf("рестартов %d, want 1", restarts.Load())
	}
	if len(state) != 1 || state[0].ID != "g1" {
		raw, _ := json.Marshal(state)
		t.Fatalf("рантайм после ретрая: %s", raw)
	}
}

// кап: седьмой рестарт в час не проходит
func TestMTRestartBudget(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := New(st, fake.New(), magitrickle.New("http://localhost:8080"))
	e.mtRestarts = nil
	for i := 0; i < mtHealHourlyCap; i++ {
		if !e.mtRestartBudget() {
			t.Fatalf("рестарт %d не прошёл, хотя лимит %d", i+1, mtHealHourlyCap)
		}
	}
	if e.mtRestartBudget() {
		t.Fatal("кап в час не сработал")
	}
	// час прошёл - бюджет снова есть
	e.Clock = func() time.Time { return time.Now().Add(time.Hour) }
	if !e.mtRestartBudget() {
		t.Fatal("бюджет не восстановился после часа")
	}
}

// проба совместимости: MT, усекающий массовые PUT, ловится при старте -
// флаг глючной сборки в конфиг, здоровый MT флаг снимает
func TestProbeDetectsGlitchyMT(t *testing.T) {
	magitrickle.SetShadowStorage(nil, nil)
	truncate := atomic.Bool{}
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
			if truncate.Load() {
				req.Groups = req.Groups[:1] // глючная сборка роняет список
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
	e := New(st, fake.New(), magitrickle.New(mt.URL))
	state = []magitrickle.Group{
		{ID: "g1", Name: "a", Enable: true},
		{ID: "g2", Name: "b", Enable: true},
	}
	truncate.Store(true)
	e.probeMagitrickleCompatibility(t.Context())
	if !st.MTGlitchy() {
		t.Fatal("усечение на no-op PUT не поймано")
	}
	// владелец поставил форк: PUT больше не усекает - флаг снимается
	truncate.Store(false)
	e.probeMagitrickleCompatibility(t.Context())
	if st.MTGlitchy() {
		t.Fatal("флаг глючной сборки не снят после починки")
	}
	// честно пустая конфигурация: проба молчит и не ставит флаг
	state = nil
	st.SetMTGlitchy(false)
	e.probeMagitrickleCompatibility(t.Context())
	if st.MTGlitchy() {
		t.Fatal("пустой рантайм не должен ловиться как глючный")
	}
}

// перепроверка по версии MT: липкий флаг глючности (проба старта поймала
// усечение, потом MT обновили без рестарта панели) снимается сам при
// смене версии - без него пользователю с свежим MT светит мёртвый баннер
func TestProbeReRunsOnVersionChange(t *testing.T) {
	magitrickle.SetShadowStorage(nil, nil)
	truncate := atomic.Bool{}
	version := atomic.Value{}
	version.Store("0.8.2-rev16-mawg-dev")
	var state []magitrickle.Group
	mt := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/version":
			json.NewEncoder(w).Encode(map[string]string{"version": version.Load().(string)})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/groups":
			json.NewEncoder(w).Encode(map[string]any{"groups": state})
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/groups":
			var req struct {
				Groups []magitrickle.Group `json:"groups"`
			}
			json.NewDecoder(r.Body).Decode(&req)
			if truncate.Load() {
				req.Groups = req.Groups[:1]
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
	e := New(st, fake.New(), magitrickle.New(mt.URL))
	state = []magitrickle.Group{
		{ID: "g1", Name: "a", Enable: true},
		{ID: "g2", Name: "b", Enable: true},
	}
	truncate.Store(true)
	e.probeMagitrickleCompatibility(t.Context())
	if !st.MTGlitchy() {
		t.Fatal("флаг не поставлен")
	}
	// та же версия: перепроверка не выполняется (дешёвый GET, флаг живёт)
	if e.maybeReprobeOnVersionChange(t.Context()) {
		t.Fatal("перепроверка при неизменной версии")
	}
	// MT обновили: версия сменилась - проба сняла флаг
	truncate.Store(false)
	version.Store("0.8.2-rev17-mawg-dev")
	if !e.maybeReprobeOnVersionChange(t.Context()) {
		t.Fatal("смена версии не запустила перепроверку")
	}
	if st.MTGlitchy() {
		t.Fatal("липкий флаг не снят после обновления MT")
	}
}

// шторм 09.12 на проде: MT усекал рантайм и валил сохранения, каждый
// цикл «сбой записи -> рестарт -> ремонт из тени» прожигал fight-счётчик,
// и на третьем круге тень сдала 12 групп как удалённые пользователем.
// Счётчики выживают только через здоровые окна - шторм их не копит.
func TestStormCyclesDoNotBurnShadow(t *testing.T) {
	magitrickle.SetShadowStorage(nil, nil)
	var restarts atomic.Int32
	var failPut atomic.Bool
	full := []magitrickle.Group{
		{ID: "g1", Name: "a", Enable: true},
		{ID: "g2", Name: "b", Enable: true},
		{ID: "g3", Name: "c", Enable: true},
		{ID: "g4", Name: "d", Enable: true},
	}
	var mu sync.Mutex
	state := append([]magitrickle.Group(nil), full...)
	mt := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/groups":
			json.NewEncoder(w).Encode(map[string]any{"groups": state})
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/groups":
			if failPut.CompareAndSwap(true, false) {
				w.WriteHeader(500)
				return
			}
			var req struct {
				Groups []magitrickle.Group `json:"groups"`
			}
			json.NewDecoder(r.Body).Decode(&req)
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
	rb := &restartCountingBackend{Fake: fake.New(), restarts: &restarts}
	e := New(st, rb, magitrickle.New(mt.URL))
	e.mtRestarts = nil

	// посев тени на здоровом MT
	if err := e.applyGroupChanges("test", func(groups []magitrickle.Group) bool { return false }); err != nil {
		t.Fatal(err)
	}
	// три круга шторма: усечение рантайма + сорванный первый PUT
	for cycle := 1; cycle <= 3; cycle++ {
		mu.Lock()
		state = state[len(state)-1:]
		mu.Unlock()
		failPut.Store(true)
		if err := e.applyGroupChanges("test", func(groups []magitrickle.Group) bool { return false }); err != nil {
			t.Fatalf("цикл %d: ретрай не спас запись: %v", cycle, err)
		}
		mu.Lock()
		if len(state) != 4 {
			mu.Unlock()
			t.Fatalf("цикл %d: рантайм %d групп, want 4 - тень сдала группы в шторме", cycle, len(state))
		}
		mu.Unlock()
	}
	if got := len(magitrickle.ShadowGroups()); got != 4 {
		t.Fatalf("тень после шторма: %d групп, want 4", got)
	}
}

// чистые окна по-прежнему копят fight: дважды подтверждённое исчезновение
// группы (удаление в нативном UI MT) уважается и в тень не возвращается
func TestCleanCyclesStillAccumulateFight(t *testing.T) {
	magitrickle.SetShadowStorage(nil, nil)
	var mu sync.Mutex
	state := []magitrickle.Group{
		{ID: "g1", Name: "a", Enable: true},
		{ID: "g2", Name: "b", Enable: true},
		{ID: "g3", Name: "c", Enable: true},
		{ID: "g4", Name: "d", Enable: true},
	}
	mt := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/groups":
			json.NewEncoder(w).Encode(map[string]any{"groups": state})
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/groups":
			var req struct {
				Groups []magitrickle.Group `json:"groups"`
			}
			json.NewDecoder(r.Body).Decode(&req)
			state = req.Groups
			w.WriteHeader(200)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(mt.Close)
	c := magitrickle.New(mt.URL)
	if err := c.MutateGroups(context.Background(), func(groups []magitrickle.Group) bool { return false }); err != nil {
		t.Fatal(err)
	}
	for round := 1; round <= 3; round++ {
		mu.Lock()
		var kept []magitrickle.Group
		for _, g := range state {
			if g.ID != "g2" {
				kept = append(kept, g)
			}
		}
		state = kept
		mu.Unlock()
		if err := c.MutateGroups(context.Background(), func(groups []magitrickle.Group) bool { return false }); err != nil {
			t.Fatal(err)
		}
	}
	if got := len(magitrickle.ShadowGroups()); got != 3 {
		t.Fatalf("тень %d групп, want 3 - нативное удаление не уважено", got)
	}
}
