package web

// Цикл порядка групп (форк rev25+): живой порядок MT сверяется с
// лестницей приоритетов и просевшее поднимается одной записью. На
// старых ревизиях (rev24-) цикл не пишет - там выигрывает нижняя группа
// и подъём сломал бы устройство-целиком и DNS-каскад.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"mawg/internal/magitrickle"
	"mawg/internal/platform/fake"
	"mawg/internal/rotator"
	"mawg/internal/store"
)

type mtOrderFake struct {
	mu      sync.Mutex
	groups  []magitrickle.Group
	version string
	puts    int
}

func mtOrderFakeServer(t *testing.T, version string, seed []magitrickle.Group) (*httptest.Server, *mtOrderFake) {
	t.Helper()
	st := &mtOrderFake{groups: append([]magitrickle.Group(nil), seed...), version: version}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		st.mu.Lock()
		defer st.mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/version":
			json.NewEncoder(w).Encode(map[string]string{"version": st.version})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/groups":
			json.NewEncoder(w).Encode(map[string]any{"groups": st.groups})
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/groups":
			var req struct {
				Groups []magitrickle.Group `json:"groups"`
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

func mtOrderSeed() []magitrickle.Group {
	return []magitrickle.Group{
		{ID: "geo", Name: "geoblock", Interface: "nwg0", Enable: true},
		{ID: "warp", Name: "custom", Interface: "nwg1", Enable: true},
		{ID: "svc", Name: "dns-tunnel", Interface: "nwg0", Enable: true},
		{ID: "dev", Name: "Устройство: tv", Interface: "nwg2", Enable: true,
			Sources: []string{"192.168.1.50"},
			Rules:   []magitrickle.Rule{{Type: "subnet", Rule: "0.0.0.0/0", Enable: true}}},
	}
}

func mtOrderIDs(groups []magitrickle.Group) []string {
	out := make([]string, len(groups))
	for i, g := range groups {
		out[i] = g.ID
	}
	return out
}

func TestMtGroupOrderCheckHoistsOnRev25(t *testing.T) {
	magitrickle.SetShadowStorage(nil, nil)
	magitrickle.OrderPriorityActive = nil
	defer func() { magitrickle.OrderPriorityActive = nil }()

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fb := fake.New()
	ts, mtf := mtOrderFakeServer(t, "0.8.2-rev25-mawg-dev", mtOrderSeed())
	e := rotator.New(st, fb, magitrickle.New("http://127.0.0.1:1"))
	s := New(st, e, fb, magitrickle.New(ts.URL), "test", nil)

	s.mtGroupOrderCheck(context.Background())

	mtf.mu.Lock()
	if mtf.puts == 0 {
		mtf.mu.Unlock()
		t.Fatalf("порядок нарушен, а записи не было")
	}
	want := []string{"dev", "svc", "geo", "warp"}
	if got := mtOrderIDs(mtf.groups); !equalStringSlices(got, want) {
		mtf.mu.Unlock()
		t.Fatalf("порядок после подъёма:\n got %v\nwant %v", got, want)
	}
	puts := mtf.puts
	mtf.mu.Unlock()

	// повторный тик: уже правильно - не пишет
	s.mtGroupOrderCheck(context.Background())

	mtf.mu.Lock()
	defer mtf.mu.Unlock()
	if mtf.puts != puts {
		t.Fatalf("лишняя запись при уже правильном порядке")
	}
}

func TestMtGroupOrderCheckSkipsOldRev(t *testing.T) {
	magitrickle.SetShadowStorage(nil, nil)
	magitrickle.OrderPriorityActive = nil
	defer func() { magitrickle.OrderPriorityActive = nil }()

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fb := fake.New()
	ts, mtf := mtOrderFakeServer(t, "0.8.2-rev24-mawg-dev", mtOrderSeed())
	e := rotator.New(st, fb, magitrickle.New("http://127.0.0.1:1"))
	s := New(st, e, fb, magitrickle.New(ts.URL), "test", nil)

	s.mtGroupOrderCheck(context.Background())

	mtf.mu.Lock()
	defer mtf.mu.Unlock()
	if mtf.puts != 0 {
		t.Fatalf("на rev24 порядок трогать нельзя: нижняя группа выигрывает, подъём ломает семантику")
	}
}

// черновик активен - цикл не пишет (114-док: правки копятся локально)
func TestMtGroupOrderCheckRespectsDraft(t *testing.T) {
	magitrickle.SetShadowStorage(nil, nil)
	magitrickle.OrderPriorityActive = nil
	defer func() { magitrickle.OrderPriorityActive = nil }()

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetAutoSaveMT(false); err != nil {
		t.Fatal(err)
	}
	fb := fake.New()
	ts, mtf := mtOrderFakeServer(t, "0.8.2-rev25-mawg-dev", mtOrderSeed())
	e := rotator.New(st, fb, magitrickle.New("http://127.0.0.1:1"))
	s := New(st, e, fb, magitrickle.New(ts.URL), "test", nil)

	s.mtGroupOrderCheck(context.Background())

	mtf.mu.Lock()
	defer mtf.mu.Unlock()
	if mtf.puts != 0 {
		t.Fatalf("при выключенном автосохранении цикл не должен писать в MT")
	}
}

func equalStringSlices(a, b []string) bool {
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
