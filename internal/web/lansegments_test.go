package web

// GET /api/v1/lan/segments: подсети платформенного листера и ядерный
// фолбэк. Адреса роутера подменяются - на тестовой машине они её собственные.

import (
	"encoding/json"
	"net/http/httptest"
	"testing"

	"mawg/internal/magitrickle"
	"mawg/internal/platform"
	"mawg/internal/platform/fake"
	"mawg/internal/rotator"
	"mawg/internal/store"
)

func segmentsServer(t *testing.T, fb *fake.Fake) *httptest.Server {
	t.Helper()
	magitrickle.SetShadowStorage(nil, nil)
	mtSrv, _ := restoreMTServer(t)
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := rotator.New(st, fb, magitrickle.New(mtSrv.URL))
	srv := httptest.NewServer(New(st, e, fb, magitrickle.New(mtSrv.URL), "test", nil).Handler())
	t.Cleanup(srv.Close)
	return srv
}

func TestLanSegmentsFromBackend(t *testing.T) {
	withRouterAddrs(t, []string{"192.168.3.1", "10.1.30.1"})
	fb := fake.New()
	fb.SubnetsOverride = []platform.LocalSubnet{
		{CIDR: "192.168.3.0/24", Iface: "Bridge0", Title: "Домашняя сеть"},
		{CIDR: "10.1.30.0/24", Iface: "Bridge1", Title: "Гостевая сеть"},
	}
	ts := segmentsServer(t, fb)

	code, raw := httpDo(t, ts.URL, "GET", "/api/v1/lan/segments", "")
	if code != 200 {
		t.Fatalf("segments: %d %s", code, raw)
	}
	var out struct {
		Segments []platform.LocalSubnet `json:"segments"`
		RouterIPs []string              `json:"routerAddrs"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Segments) != 2 || out.Segments[0].CIDR != "10.1.30.0/24" || out.Segments[0].Title != "Гостевая сеть" {
		t.Fatalf("сегменты платформы: %+v", out.Segments)
	}
	if len(out.RouterIPs) != 2 || out.RouterIPs[0] != "192.168.3.1" {
		t.Fatalf("адреса роутера: %v", out.RouterIPs)
	}
}

// без платформенного листера (ошибка) - ядерный фолбэк: массив (возможно
// пустой) и адреса роутера из каскадной абстракции
func TestLanSegmentsKernelFallback(t *testing.T) {
	withRouterAddrs(t, []string{"10.9.9.9"})
	fb := fake.New() // SubnetsOverride не задан - LocalSubnets ошибается
	ts := segmentsServer(t, fb)

	code, raw := httpDo(t, ts.URL, "GET", "/api/v1/lan/segments", "")
	if code != 200 {
		t.Fatalf("fallback: %d %s", code, raw)
	}
	var out struct {
		Segments  []platform.LocalSubnet `json:"segments"`
		RouterIPs []string               `json:"routerAddrs"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	if out.Segments == nil {
		t.Fatalf("segments должен быть массивом, не null: %s", raw)
	}
	if len(out.RouterIPs) != 1 || out.RouterIPs[0] != "10.9.9.9" {
		t.Fatalf("адреса роутера: %v", out.RouterIPs)
	}
	for _, s := range out.Segments {
		if s.CIDR == "" || s.Iface == "" {
			t.Fatalf("сегмент без cidr/iface: %+v", s)
		}
	}
}
