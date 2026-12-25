package web

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"mawg/internal/platform/keenetic"
	"mawg/internal/store"
)

// getRCIToken не отдаёт сам токен и к нему прилипает живая проверка:
// ok=true - ndm ответил, ok=false с error - токен не работает (или нет
// доступа), checked=false - проверка не выполнялась (нет токена или
// платформа не keenetic).
func TestRCITokenCheck(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srv := New(st, nil, keenetic.New(), nil, "test", nil)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	oldPing := rciPing
	t.Cleanup(func() { rciPing = oldPing })

	body := func() (map[string]any, error) {
		resp, err := ts.Client().Get(ts.URL + "/api/v1/rcitoken")
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		var m map[string]any
		err = json.NewDecoder(resp.Body).Decode(&m)
		return m, err
	}

	// токена нет: проверка не выполнялась
	m, err := body()
	if err != nil {
		t.Fatal(err)
	}
	if m["configured"] != false || m["checked"] != false {
		t.Fatalf("без токена: %v", m)
	}

	// токен есть и работает
	st.SetRCIToken("tkn")
	rciPing = func(*keenetic.Backend) error { return nil }
	m, err = body()
	if err != nil {
		t.Fatal(err)
	}
	if m["configured"] != true || m["checked"] != true || m["ok"] != true {
		t.Fatalf("рабочий токен: %v", m)
	}
	if strings.Contains(jsonOrRaw(m), "tkn") {
		t.Fatal("ответ содержит сам токен")
	}

	// токен есть, ndm отвечает отказом (нет токена на 5.2+ / чужой токен)
	rciPing = func(*keenetic.Backend) error { return errors.New("HTTP 401: authentication failed") }
	m, err = body()
	if err != nil {
		t.Fatal(err)
	}
	if m["ok"] != false || m["checked"] != true {
		t.Fatalf("битый токен: %v", m)
	}
	if e, _ := m["error"].(string); !strings.Contains(e, "401") {
		t.Fatalf("error без диагноза: %v", m)
	}

	// не keenetic - проверка не выполняется, но configured честный
	srv.backend = nil
	m, err = body()
	if err != nil {
		t.Fatal(err)
	}
	if m["configured"] != true || m["checked"] != false || m["ok"] != false {
		t.Fatalf("не keenetic: %v", m)
	}
}

func jsonOrRaw(m map[string]any) string {
	raw, _ := json.Marshal(m)
	return string(raw)
}
