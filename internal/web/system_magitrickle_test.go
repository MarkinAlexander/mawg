package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"mawg/internal/magitrickle"
	"mawg/internal/platform/fake"
	"mawg/internal/provision"
	"mawg/internal/store"
)

func mtFakeServer(t *testing.T) *httptest.Server {
	t.Helper()
	mt := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/groups":
			json.NewEncoder(w).Encode(map[string]any{"groups": []magitrickle.Group{}})
		case "/api/v1/version":
			w.Write([]byte(`{"version":"0.8.2-rev35-mawg"}`))
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(mt.Close)
	return mt
}

// Живой MT без записи в opkg/apk (ручная установка, снесённая запись после
// сбоя установки): строка зависимостей обязана показывать «установлен» по
// живому демону с версией из его API, а не «нет - установить» рядом с
// работающим телеграмом (жалобы пользователей 24.12, mawg v0.9.0).
func TestRescueMagitrickleItemMarksAliveDaemonInstalled(t *testing.T) {
	mt := mtFakeServer(t)
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srv := New(st, nil, fake.New(), magitrickle.New(mt.URL), "test", nil)

	items := []provision.Item{
		{ID: "magitrickle", Title: "MagiTrickle (Entware)", Installed: false,
			Action: provision.MtForkAction, ActionLabel: "установить",
			Confirm: "mawg определит архитектуру..."},
	}
	srv.rescueMagitrickle(items)
	it := items[0]
	if !it.Installed {
		t.Fatal("живой демон остался «не установлен» - противоречие шапке")
	}
	if it.Version != "0.8.2-rev35-mawg" {
		t.Fatalf("версия из API не подставлена: %q", it.Version)
	}
	if it.Action != "" || it.ActionLabel != "" || it.Confirm != "" {
		t.Fatalf("кнопка установки поверх живого MT не снята: %+v", it)
	}
	if it.Note == "" {
		t.Fatal("нет пометки об установке вне пакетного менеджера")
	}
}

// Мёртвый демон - установка действительно отсутствует: строка остаётся
// «нет», кнопка установки остаётся путём восстановления.
func TestRescueMagitrickleItemKeepsDeadDaemonUninstalled(t *testing.T) {
	mt := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(500)
	}))
	t.Cleanup(mt.Close)
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srv := New(st, nil, fake.New(), magitrickle.New(mt.URL), "test", nil)

	items := []provision.Item{
		{ID: "magitrickle", Installed: false, Action: provision.MtForkAction, ActionLabel: "установить"},
	}
	srv.rescueMagitrickle(items)
	if items[0].Installed {
		t.Fatal("мёртвый демон признан установленным")
	}
	if items[0].Action == "" {
		t.Fatal("кнопка установки пропала у реально не установленного MT")
	}
}

// Пакетная запись на месте - строка не трогается (обычный путь).
func TestRescueMagitrickleItemLeavesInstalledAlone(t *testing.T) {
	mt := mtFakeServer(t)
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srv := New(st, nil, fake.New(), magitrickle.New(mt.URL), "test", nil)

	items := []provision.Item{
		{ID: "magitrickle", Installed: true, Version: "0.8.2-24"},
		{ID: "sniq", Installed: false},
	}
	srv.rescueMagitrickle(items)
	if items[0].Version != "0.8.2-24" || items[0].Note != "" {
		t.Fatalf("установленный пакет изменён: %+v", items[0])
	}
	if items[1].Installed {
		t.Fatal("чужая строка затронута")
	}
}
