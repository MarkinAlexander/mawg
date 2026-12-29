package web

import (
	"encoding/json"
	"net/http/httptest"
	"testing"

	"mawg/internal/magitrickle"
	"mawg/internal/platform/fake"
	"mawg/internal/rotator"
	"mawg/internal/store"
)

// Свип сирот: включённая группа с исчезнувшим интерфейсом выключается
// тем же PUT-путём, что и кнопка панели; живая группа не трогается.
func TestOrphanSweep(t *testing.T) {
	magitrickle.SetShadowStorage(nil, nil)
	mtSrv, mtState := restoreMTServer(t)
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fb := fake.New()
	e := rotator.New(st, fb, magitrickle.New(mtSrv.URL))
	srv := New(st, e, fb, magitrickle.New(mtSrv.URL), "test", nil)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	mtState.mu.Lock()
	mtState.groups = []magitrickle.Group{
		{ID: "orph1", Name: "сирота", Interface: "tun99", Enable: true},
		{ID: "ok1", Name: "живая", Interface: "nwg2", Enable: true},
	}
	mtState.mu.Unlock()

	// линки с роутера: tun99 исчез, nwg2 жив (fake.Slots его знает)
	oldLinks := linkStatesFn
	linkStatesFn = func() map[string]bool { return map[string]bool{"nwg2": true} }
	t.Cleanup(func() { linkStatesFn = oldLinks })

	srv.orphanSweep()

	mtState.mu.Lock()
	defer mtState.mu.Unlock()
	if len(mtState.groups) != 2 {
		t.Fatalf("групп %d, ожидали 2", len(mtState.groups))
	}
	for _, g := range mtState.groups {
		switch g.ID {
		case "orph1":
			if g.Enable {
				t.Fatalf("сирота %s осталась включённой", g.Name)
			}
		case "ok1":
			if !g.Enable {
				t.Fatalf("живая группа %s зря выключена", g.Name)
			}
		}
	}
	if mtState.writes == 0 {
		t.Fatal("выключение сироты не дошло до MT")
	}

	// аннотации в /mt/groups: сирота помечена, живая - нет
	resp, err := ts.Client().Get(ts.URL + "/api/v1/mt/groups")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var view struct {
		Groups []struct {
			ID        string `json:"id"`
			Orphan    bool   `json:"orphan"`
			IfaceDead bool   `json:"ifaceDead"`
		} `json:"groups"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&view); err != nil {
		t.Fatal(err)
	}
	for _, g := range view.Groups {
		wantOrphan := g.ID == "orph1"
		if g.Orphan != wantOrphan || g.IfaceDead != wantOrphan {
			t.Fatalf("группа %s: orphan=%v ifaceDead=%v, ожидали %v", g.ID, g.Orphan, g.IfaceDead, wantOrphan)
		}
	}
}

// brokenIfaces верит ядру, а не списку слотов: привязка бывает на имя
// мимо слотов/туннелей (ppp0 у Direct-группы) - пока устройство в ядре
// и поднято, оно не битое (прод 29.12: живые nwg/ppp получали
// «интерфейс не найден», сироты-свип вырубал их группы)
func TestBrokenIfacesKernelDevices(t *testing.T) {
	magitrickle.SetShadowStorage(nil, nil)
	mtSrv, _ := restoreMTServer(t)
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fb := fake.New()
	e := rotator.New(st, fb, magitrickle.New(mtSrv.URL))
	srv := New(st, e, fb, magitrickle.New(mtSrv.URL), "test", nil)

	groups := []magitrickle.Group{
		{ID: "g-direct", Name: "Direct", Interface: "ppp0", Enable: true},
		{ID: "g-tg", Name: "tg", Interface: "nwg2", Enable: true},
		{ID: "g-bh", Name: "blackhole", Interface: "blackhole", Enable: true},
		{ID: "g-ghost", Name: "призрак", Interface: "tun99", Enable: true},
	}
	oldLinks := linkStatesFn
	t.Cleanup(func() { linkStatesFn = oldLinks })

	cases := []struct {
		name  string
		links map[string]bool
		want  []string
	}{
		{"живые ppp0 и nwg2", map[string]bool{"ppp0": true, "nwg2": true}, []string{"tun99"}},
		{"nwg2 опущен админом", map[string]bool{"ppp0": true, "nwg2": false}, []string{"tun99", "nwg2"}},
		{"карты линков нет (dev-машина)", nil, []string{"tun99", "ppp0"}},
	}
	for _, tc := range cases {
		linkStatesFn = func() map[string]bool { return tc.links }
		broken := srv.brokenIfaces(groups, nil)
		for _, want := range tc.want {
			if !broken[want] {
				t.Fatalf("%s: %s не помечен битым (broken=%v)", tc.name, want, broken)
			}
		}
		if len(broken) != len(tc.want) {
			t.Fatalf("%s: broken=%v, ожидали только %v", tc.name, broken, tc.want)
		}
	}
}
