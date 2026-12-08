package cascade

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"mawg/internal/magitrickle"
	"mawg/internal/store"
)

// стенд MT с группами в памяти; PUT складывает обратно и раздаёт id
func sniqMT(t *testing.T) (*httptest.Server, *[]magitrickle.Group) {
	t.Helper()
	magitrickle.SetShadowStorage(nil, nil)
	state := &[]magitrickle.Group{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
			w.WriteHeader(200)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, state
}

func sniqRulesOf(g magitrickle.Group) []string {
	var out []string
	for _, r := range g.Rules {
		if sniqManaged(r) {
			out = append(out, r.Rule)
		}
	}
	return out
}

func TestSyncSniqRulesLifecycle(t *testing.T) {
	srv, state := sniqMT(t)
	*state = []magitrickle.Group{
		{ID: "g1", Name: "сервис", Interface: "wg0", Enable: true, Rules: []magitrickle.Rule{
			{ID: "r1", Type: "namespace", Rule: "example.com", Enable: true},
			{ID: "r2", Type: "subnet", Rule: "9.9.9.9/32", Enable: true}, // юзерский
		}},
		{ID: "g2", Name: "Служебная: каскад", Interface: "wg1", Enable: true, Rules: []magitrickle.Rule{
			{ID: "s1", Type: "domain", Rule: "x.com", Enable: true},
		}},
		{ID: "g3", Name: "dnszone-zone", Interface: "wg2", Enable: true},
	}
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m := New(st, magitrickle.New(srv.URL))
	ctx := context.Background()

	learned := map[string][]string{
		"g1": {"1.2.3.4/32", "9.9.9.9/32"},
		"g3": {"7.7.7.7/32"}, // служебной не положено - синк молча вычистит
	}
	wrote, err := m.SyncSniqRules(ctx, learned)
	if err != nil || !wrote {
		t.Fatalf("первый синк: %v %v", wrote, err)
	}
	var g1, g2, g3 magitrickle.Group
	for _, g := range *state {
		switch g.ID {
		case "g1":
			g1 = g
		case "g2":
			g2 = g
		case "g3":
			g3 = g
		}
	}
	// юзерский 9.9.9.9 не дублируется, 1.2.3.4 добавлен как managed
	if got := sniqRulesOf(g1); len(got) != 1 || got[0] != "1.2.3.4/32" {
		t.Fatalf("g1 managed: %v", got)
	}
	if len(g1.Rules) != 3 {
		t.Fatalf("g1 правила: %+v", g1.Rules)
	}
	if r := g1.Rules[len(g1.Rules)-1]; r.Name != SniqRuleName || !r.Enable || r.ID != "" {
		t.Fatalf("managed-правило: %+v", r)
	}
	if len(g2.Rules) != 1 {
		t.Fatalf("каскадную группу не трогаем: %+v", g2.Rules)
	}
	if got := sniqRulesOf(g3); len(got) != 0 {
		t.Fatalf("dnszone не получает managed: %v", got)
	}

	// без дрейфа - не пишет
	wrote, err = m.SyncSniqRules(ctx, learned)
	if err != nil || wrote {
		t.Fatalf("повтор без дрейфа: %v %v", wrote, err)
	}

	// возраст: один ушёл, второй пришёл; юзерский остаётся при любом раскладе
	learned["g1"] = []string{"1.2.3.4/32", "5.6.7.8/32"}
	if _, err := m.SyncSniqRules(ctx, learned); err != nil {
		t.Fatal(err)
	}
	for _, g := range *state {
		if g.ID != "g1" {
			continue
		}
		if got := sniqRulesOf(g); len(got) != 2 || got[0] != "1.2.3.4/32" || got[1] != "5.6.7.8/32" {
			t.Fatalf("после возраста: %v", got)
		}
		if len(g.Rules) != 4 || g.Rules[1].Rule != "9.9.9.9/32" || g.Rules[1].Name != "" {
			t.Fatalf("юзерские правила нетронуты: %+v", g.Rules)
		}
	}

	// nil = демонтаж всех managed, юзерские остаются
	if _, err := m.SyncSniqRules(ctx, nil); err != nil {
		t.Fatal(err)
	}
	for _, g := range *state {
		if got := sniqRulesOf(g); len(got) != 0 {
			t.Fatalf("демонтаж: %v", got)
		}
	}
	for _, g := range *state {
		if g.ID == "g1" && len(g.Rules) != 2 {
			t.Fatalf("после демонтажа g1: %+v", g.Rules)
		}
	}
}

// окно антиспама живёт в поллере rotator - здесь синк идемпотентен:
// каждый вызов без дрейфа не пишет (покрыто lifecycle-тестом), а демонтаж
// и возраст проходят немедленно.
func TestSyncSniqRulesImmediateRedrift(t *testing.T) {
	srv, state := sniqMT(t)
	*state = []magitrickle.Group{{ID: "g", Name: "с", Interface: "wg0", Enable: true,
		Rules: []magitrickle.Rule{{ID: "r", Type: "domain", Rule: "a.com", Enable: true}}}}
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m := New(st, magitrickle.New(srv.URL))
	ctx := context.Background()

	if _, err := m.SyncSniqRules(ctx, map[string][]string{"g": {"1.1.1.1/32"}}); err != nil {
		t.Fatal(err)
	}
	// подряд изменившееся состояние пишется сразу - окнами не заведует синк
	if wrote, err := m.SyncSniqRules(ctx, map[string][]string{"g": {"2.2.2.2/32"}}); err != nil || !wrote {
		t.Fatalf("возраст: %v %v", wrote, err)
	}
	var got []string
	for _, g := range *state {
		if g.ID == "g" {
			got = sniqRulesOf(g)
		}
	}
	if len(got) != 1 || got[0] != "2.2.2.2/32" {
		t.Fatalf("после возраста: %v", got)
	}
	// демонтаж - тоже немедленно
	if _, err := m.SyncSniqRules(ctx, nil); err != nil {
		t.Fatal(err)
	}
	for _, g := range *state {
		if g.ID == "g" && len(sniqRulesOf(g)) != 0 {
			t.Fatal("демонтаж прошёл мимо")
		}
	}
}
