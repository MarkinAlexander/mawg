package web

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

// массовое удаление конфигов: пустой выбор без all - 400; all на пустом
// пуле - 200 и 0 удалённых; несуществующий пул - не 200
func TestDeleteConfigsEndpoint(t *testing.T) {
	ts := newTestServer(t)
	post := func(path, body string) (int, string) {
		r, err := http.Post(ts.URL+path, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		b, _ := io.ReadAll(r.Body)
		return r.StatusCode, string(b)
	}
	if code, _ := post("/api/v1/pools", `{"name":"proton","settings":{"platform":"keenetic","keeneticSlot":"Wireguard4"}}`); code != http.StatusOK && code != http.StatusCreated {
		t.Fatalf("создание пула: code=%d", code)
	}
	if code, _ := post("/api/v1/pools/proton/configs/delete", `{"files":[]}`); code != http.StatusBadRequest {
		t.Fatalf("пустой выбор: code=%d, хочу 400", code)
	}
	if code, body := post("/api/v1/pools/proton/configs/delete", `{"all":true}`); code != http.StatusOK || !strings.Contains(body, `"deleted":0`) {
		t.Fatalf("пустой пул all: code=%d body=%s", code, body)
	}
	if code, body := post("/api/v1/pools/nope/configs/delete", `{"all":true}`); code == http.StatusOK {
		t.Fatalf("нет пула: code=%d body=%s", code, body)
	}
}
