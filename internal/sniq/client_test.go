package sniq

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestClientDumpDeltaAndFull(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path + "?" + r.URL.RawQuery
		switch r.URL.Path {
		case "/api/v1/dump":
			if r.URL.Query().Get("since") == "0" {
				w.Write([]byte(`{"epoch":7,"seq":10,"full":true,"entries":[
					{"name":"a.example.com","ip":"1.2.3.4","cidr":"1.2.3.4/32","family":4,"last_seen":100},
					{"name":"b.example.com","ip":"1.2.3.5","cidr":"1.2.3.5/32","family":4,"last_seen":101}]}`))
				return
			}
			w.Write([]byte(`{"epoch":7,"seq":11,"full":false,"entries":[
				{"name":"c.example.com","ip":"1.2.3.6","cidr":"1.2.3.6/32","family":4,"last_seen":102}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := New(srv.URL, "")

	d, err := c.Dump(context.Background(), 0, 0)
	if err != nil || !d.Full || d.Epoch != 7 || d.Seq != 10 || len(d.Entries) != 2 {
		t.Fatalf("full: %+v %v", d, err)
	}
	if d.Entries[0].CIDR != "1.2.3.4/32" || d.Entries[0].LastSeen != 100 {
		t.Fatalf("entry: %+v", d.Entries[0])
	}
	if want := "/api/v1/dump?family=4&since=0&epoch=0"; gotPath != want {
		t.Fatalf("path: %s", gotPath)
	}

	d, err = c.Dump(context.Background(), 10, 7)
	if err != nil || d.Full || len(d.Entries) != 1 || d.Entries[0].Name != "c.example.com" {
		t.Fatalf("delta: %+v %v", d, err)
	}
}

func TestClientTokenAndErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			w.Write([]byte("ok\n"))
			return
		}
		if r.Header.Get("Authorization") != "Bearer sec" {
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"error":"unauthorized"}`))
			return
		}
		if r.URL.Path == "/api/v1/version" {
			w.Write([]byte(`{"name":"sniq","version":"v0.1.0"}`))
			return
		}
		if r.URL.Path == "/api/v1/stats" {
			w.Write([]byte(`{"version":"v0.1.0","uptime_s":5,"packets":10,"kernel_drops":0,
				"observations":3,"table":{"names":2,"addresses":3,"memory":4096},
				"flows":{"memory":1024}}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	c := New(srv.URL+"/", "sec")

	if v, err := c.Version(context.Background()); err != nil || v != "v0.1.0" {
		t.Fatalf("version: %q %v", v, err)
	}
	st, err := c.Stats(context.Background())
	if err != nil || st.Table.Addresses != 3 || st.Flows.Memory != 1024 {
		t.Fatalf("stats: %+v %v", st, err)
	}
	if !c.Healthz(context.Background()) {
		t.Fatal("healthz должен быть жив")
	}

	// без токена - 401 превращается в ошибку, но /healthz авторизации не требует
	c2 := New(srv.URL, "")
	if _, err := c2.Version(context.Background()); err == nil {
		t.Fatal("без токена должен быть отказ")
	}
	if !c2.Healthz(context.Background()) {
		t.Fatal("healthz жив и без токена (снификатор проверяет его до авторизации)")
	}
	c3 := New("http://127.0.0.1:1", "")
	if c3.Healthz(context.Background()) {
		t.Fatal("недоступный сервер не жив")
	}
}
