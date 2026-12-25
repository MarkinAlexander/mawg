package ghdl

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// FetchTo пишет файл, зовёт прогресс с итогом; ошибки сервера отдаются
// текстом, файл после ошибки не остаётся.
func TestFetchToProgress(t *testing.T) {
	body := strings.Repeat("ab", 200*1024) // 400 КБ
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "409600")
		w.Write([]byte(body))
	}))
	defer srv.Close()

	dest := filepath.Join(t.TempDir(), "out.bin")
	var calls int
	var lastDone, lastTotal int64
	n, err := FetchTo(context.Background(), srv.URL+"/pkg.bin", dest, func(done, total int64) {
		calls++
		lastDone, lastTotal = done, total
	})
	if err != nil {
		t.Fatal(err)
	}
	if n != int64(len(body)) {
		t.Fatalf("скачано %d, ожидали %d", n, len(body))
	}
	got, _ := os.ReadFile(dest)
	if len(got) != len(body) {
		t.Fatalf("файл %d байт, ожидали %d", len(got), len(body))
	}
	if calls == 0 || lastDone != int64(len(body)) || lastTotal != int64(len(body)) {
		t.Fatalf("прогресс: вызовов %d, last %d/%d", calls, lastDone, lastTotal)
	}
}

func TestFetchToHTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(403)
	}))
	defer srv.Close()
	dest := filepath.Join(t.TempDir(), "out.bin")
	_, err := FetchTo(context.Background(), srv.URL+"/x", dest, nil)
	if err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("err = %v, ожидали 403", err)
	}
	if _, statErr := os.Stat(dest); !os.IsNotExist(statErr) {
		t.Fatal("файл остался после ошибки")
	}
}
