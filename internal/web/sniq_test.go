package web

// Карточка sniq (126-док): статус/настройки. Установка/удаление гоняют
// внешний мир и покрыты тестами пакета sniq - здесь контракт HTTP-слоя.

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

func sniqTestServer(t *testing.T, sniqURL string) (*httptest.Server, *store.Store) {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fb := fake.New()
	e := rotator.New(st, fb, magitrickle.New("http://127.0.0.1:1"))
	srv := New(st, e, fb, nil, "test", nil)
	if sniqURL != "" {
		if err := st.SetSniqSettings(true, sniqURL, "tok"); err != nil {
			t.Fatal(err)
		}
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts, st
}

func TestSniqStatusAndSettings(t *testing.T) {
	// живой демон-заглушка
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/healthz":
			w.Write([]byte("ok\n"))
		case "/api/v1/version":
			w.Write([]byte(`{"name":"sniq","version":"v0.1.0"}`))
		case "/api/v1/stats":
			w.Write([]byte(`{"version":"v0.1.0","uptime_s":5,"packets":10,"kernel_drops":0,
				"observations":3,"table":{"names":2,"addresses":3,"memory":4096},
				"flows":{"memory":1024}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(daemon.Close)
	ts, st := sniqTestServer(t, daemon.URL)

	resp, err := http.Get(ts.URL + "/api/v1/sniq/status")
	if err != nil {
		t.Fatal(err)
	}
	var status map[string]any
	json.NewDecoder(resp.Body).Decode(&status)
	if status["healthy"] != true || status["version"] != "v0.1.0" || status["enabled"] != true {
		t.Fatalf("status: %v", status)
	}
	if status["tokenConfigured"] != true {
		t.Fatal("токенconfigured")
	}
	stats, ok := status["stats"].(map[string]any)
	if !ok || stats["table"] == nil {
		t.Fatalf("stats нет: %v", status["stats"])
	}
	learned, _ := status["learned"].(map[string]any)
	if learned == nil || learned["total"] != float64(0) {
		t.Fatalf("learned: %v", status["learned"])
	}

	// настройки: адрес кривой - отказ; токен nil - не меняется
	code, _ := putJSON(t, ts.URL+"/api/v1/sniq/settings", `{"enabled":true,"url":"ftp://x"}`)
	if code == http.StatusOK {
		t.Fatal("кривой адрес должен отвергаться")
	}
	_, out := putJSON(t, ts.URL+"/api/v1/sniq/settings", `{"enabled":false,"url":"http://127.0.0.1:8096"}`)
	if out["enabled"] != false || out["tokenConfigured"] != true {
		t.Fatalf("после PUT: %v", out)
	}
	enabled, url, token := st.SniqSettings()
	if enabled || url != "http://127.0.0.1:8096" || token != "tok" {
		t.Fatalf("стор: %v %v %v", enabled, url, token)
	}

	// пустой токен убирается
	_, out = putJSON(t, ts.URL+"/api/v1/sniq/settings", `{"enabled":true,"url":"http://127.0.0.1:8096","token":""}`)
	if out["tokenConfigured"] != false {
		t.Fatalf("токен должен сняться: %v", out)
	}
}

func TestSniqStatusDeadDaemon(t *testing.T) {
	ts, _ := sniqTestServer(t, "http://127.0.0.1:1")
	resp, err := http.Get(ts.URL + "/api/v1/sniq/status")
	if err != nil {
		t.Fatal(err)
	}
	var status map[string]any
	json.NewDecoder(resp.Body).Decode(&status)
	if status["healthy"] != false || status["installed"] != false {
		t.Fatalf("status мёртвого: %v", status)
	}
	if _, ok := status["version"]; !ok {
		t.Fatal("поле version обязательно (пустое = не установлено)")
	}
}

func TestSniqPowerRequiresInstall(t *testing.T) {
	ts, _ := sniqTestServer(t, "")
	resp, err := http.Post(ts.URL+"/api/v1/sniq/power", "application/json",
		strings.NewReader(`{"action":"start"}`))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode == http.StatusOK {
		t.Fatal("старт без установки должен отказывать")
	}
}
