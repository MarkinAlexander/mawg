package magitrickle

// Лестница приоритетов порядка групп (форк rev25+, кейс 08.12): записи
// списка в MT пересортируются - устройства целиком, служебные, обычные.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

func TestOrderPrioritySupported(t *testing.T) {
	cases := map[string]bool{
		"0.8.2-rev24-mawg-dev": false,
		"0.8.2-rev25-mawg-dev": true,
		"0.8.2-rev26-mawgfix1": true,
		"0.8.2-mawgfix2":       false, // старая схема имени без rev
		"0.8.2":                false,
		"":                     false,
	}
	for v, want := range cases {
		if got := OrderPrioritySupported(v); got != want {
			t.Fatalf("OrderPrioritySupported(%q) = %v, want %v", v, got, want)
		}
	}
}

func priorityTestGroups() []Group {
	return []Group{
		{ID: "geo", Name: "geoblock", Interface: "nwg0", Enable: true},
		{ID: "warp", Name: "custom", Interface: "nwg1", Enable: true},
		{ID: "svc", Name: "dnszone-corp.example.com", Interface: "nwg0", Enable: true},
		{ID: "dev", Name: "Устройство: tv", Interface: "nwg2", Enable: true,
			Sources: []string{"192.168.1.50"},
			Rules:   []Rule{{Type: "subnet", Rule: "0.0.0.0/0", Enable: true}}},
		{ID: "svc2", Name: "dns-tunnel", Interface: "nwg0", Enable: true},
	}
}

func idsOf(groups []Group) []string {
	out := make([]string, len(groups))
	for i, g := range groups {
		out[i] = g.ID
	}
	return out
}

func equalIDs(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// лестница: устройства → служебные → обычные; относительный порядок
// внутри ступени сохраняется; упорядоченный список не перестраивается
func TestGroupsPriorityOrder(t *testing.T) {
	out := GroupsPriorityOrder(priorityTestGroups())
	want := []string{"dev", "svc", "svc2", "geo", "warp"}
	if !equalIDs(idsOf(out), want) {
		t.Fatalf("порядок:\n got %v\nwant %v", idsOf(out), want)
	}

	again := GroupsPriorityOrder(out)
	if !equalIDs(idsOf(again), want) {
		t.Fatalf("повторная пересортировка изменила порядок: %v", idsOf(again))
	}

	// выключенное правило 0/0 - уже не группа устройства, ступень обычных
	g := priorityTestGroups()
	for i := range g {
		if g[i].ID == "dev" {
			g[i].Rules[0].Enable = false
		}
	}
	out = GroupsPriorityOrder(g)
	want = []string{"svc", "svc2", "geo", "warp", "dev"}
	if !equalIDs(idsOf(out), want) {
		t.Fatalf("без 0/0: \n got %v\nwant %v", idsOf(out), want)
	}
}

type orderFakeState struct {
	mu     sync.Mutex
	groups []Group
	puts   int
}

func orderFakeServer(t *testing.T, seed []Group) (*httptest.Server, *orderFakeState) {
	t.Helper()
	st := &orderFakeState{groups: append([]Group(nil), seed...)}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		st.mu.Lock()
		defer st.mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/groups":
			json.NewEncoder(w).Encode(map[string]any{"groups": st.groups})
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/groups":
			var req struct {
				Groups []Group `json:"groups"`
			}
			json.NewDecoder(r.Body).Decode(&req)
			st.groups = req.Groups
			st.puts++
			w.WriteHeader(200)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, st
}

// UpdateGroups пересортирует список при активной лестнице и не трогает
// порядок без неё (старые ревизии форка: там выигрывает нижняя)
func TestUpdateGroupsAppliesPriorityOrder(t *testing.T) {
	SetShadowStorage(nil, nil)
	seed := priorityTestGroups()
	srv, st := orderFakeServer(t, seed)
	c := New(srv.URL)

	OrderPriorityActive = func() bool { return true }
	defer func() { OrderPriorityActive = nil }()

	if err := c.UpdateGroups(context.Background(), seed, true); err != nil {
		t.Fatal(err)
	}
	want := []string{"dev", "svc", "svc2", "geo", "warp"}
	if got := idsOf(st.groups); !equalIDs(got, want) {
		t.Fatalf("запись с лестницей:\n got %v\nwant %v", got, want)
	}

	// лестница выключена: порядок уходит как есть
	OrderPriorityActive = nil
	raw := priorityTestGroups()
	if err := c.UpdateGroups(context.Background(), raw, true); err != nil {
		t.Fatal(err)
	}
	want = idsOf(raw)
	if got := idsOf(st.groups); !equalIDs(got, want) {
		t.Fatalf("запись без лестницы изменила порядок:\n got %v\nwant %v", got, want)
	}
}

// mutate-путь (правки панели/ремонт из тени) проходит ту же лестницу
func TestMutateGroupsKeepsPriorityOrder(t *testing.T) {
	SetShadowStorage(nil, nil)
	srv, st := orderFakeServer(t, priorityTestGroups())
	c := New(srv.URL)

	OrderPriorityActive = func() bool { return true }
	defer func() { OrderPriorityActive = nil }()

	if err := c.MutateGroups(context.Background(), func(groups []Group) bool {
		for i := range groups {
			if groups[i].ID == "geo" {
				groups[i].Name = "geoblock2"
				return true
			}
		}
		return false
	}); err != nil {
		t.Fatal(err)
	}
	want := []string{"dev", "svc", "svc2", "geo", "warp"}
	if got := idsOf(st.groups); !equalIDs(got, want) {
		t.Fatalf("mutate-путь:\n got %v\nwant %v", got, want)
	}
	for _, g := range st.groups {
		if g.ID == "geo" && g.Name != "geoblock2" {
			t.Fatalf("правка потерялась: %+v", g)
		}
	}
}
