package web

// «Сделать внешним» срабатывало только со второго нажатия (живой кейс
// владельца 11.2026, tun9 чужого софта): POST писал режим, но GET /ifaces
// тянул кэш на 10с - панель видела старую строку. Смена режима обязана
// сбрасывать кэш, чтобы следующий опрос отвечал свежим состоянием.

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

func ifacesOf(t *testing.T, ts *httptest.Server) map[string]string {
	t.Helper()
	resp, err := http.Get(ts.URL + "/api/v1/ifaces")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out struct {
		Interfaces []struct {
			Device string `json:"device"`
			Mode   string `json:"mode"`
		} `json:"interfaces"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	modes := map[string]string{}
	for _, i := range out.Interfaces {
		modes[i.Device] = i.Mode
	}
	return modes
}

func TestSetIfaceModeInvalidatesCache(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fb := fake.New()
	e := rotator.New(st, fb, magitrickle.New("http://127.0.0.1:1"))
	srv := New(st, e, fb, nil, "test", nil)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	// прогреваем кэш: nwg2 без пула - hidden
	if m := ifacesOf(t, ts); m["nwg2"] != "hidden" {
		t.Fatalf("до смены: %+v", m)
	}
	// сразу (внутри TTL) меняем режим - кэш обязан быть сброшен
	resp, err := http.Post(ts.URL+"/api/v1/ifaces/nwg2/mode",
		"application/json", strings.NewReader(`{"mode":"external"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("mode: %d", resp.StatusCode)
	}
	if m := ifacesOf(t, ts); m["nwg2"] != "external" {
		t.Fatalf("после смены ждём external сразу, без второго нажатия: %+v", m)
	}

	// и обратно, тем же правилом
	resp, err = http.Post(ts.URL+"/api/v1/ifaces/nwg2/mode",
		"application/json", strings.NewReader(`{"mode":"hidden"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if m := ifacesOf(t, ts); m["nwg2"] != "hidden" {
		t.Fatalf("обратно hidden: %+v", m)
	}
}

func TestIPv6IfaceProbeIsConfiguredSeparatelyFromIPv4(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetIfaceMode("nwg2", store.IfaceExternal); err != nil {
		t.Fatal(err)
	}
	v4 := &store.ProbeConfig{Type: store.ProbeTypeICMP, Target: "8.8.8.8"}
	if err := st.SetIfaceProbe("nwg2", v4); err != nil {
		t.Fatal(err)
	}
	e := rotator.New(st, fake.New(), magitrickle.New("http://127.0.0.1:1"))
	srv := New(st, e, fake.New(), nil, "test", nil)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	put := func(body string) int {
		t.Helper()
		resp, err := http.NewRequest(http.MethodPut, ts.URL+"/api/v1/ifaces/nwg2/probe-v6", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp.Header.Set("Content-Type", "application/json")
		r, err := http.DefaultClient.Do(resp)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		return r.StatusCode
	}
	if code := put(`{"type":"icmp","target":"2606:4700:4700::1111"}`); code != http.StatusOK {
		t.Fatalf("set IPv6 probe status = %d", code)
	}
	if code := put(`{"type":"icmp","target":"8.8.8.8"}`); code != http.StatusBadRequest {
		t.Fatalf("IPv4 target status = %d, want 400", code)
	}
	if got := st.IfaceProbe("nwg2"); got == nil || got.Target != v4.Target {
		t.Fatalf("IPv4 probe changed: %+v", got)
	}
	if got := st.IfaceProbeV6("nwg2"); got == nil || got.Target != "2606:4700:4700::1111" {
		t.Fatalf("IPv6 probe not stored: %+v", got)
	}
}
