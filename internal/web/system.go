package web

// Хендлеры/логика системных зависимостей (из server.go).

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"mawg/internal/platform/keenetic"
	"mawg/internal/provision"
	"mawg/internal/sniq"
	"mawg/internal/store"
)

func (s *Server) getMagitrickle(w http.ResponseWriter, r *http.Request) {
	if s.mt == nil {
		writeJSON(w, http.StatusOK, map[string]any{"available": false})
		return
	}
	groups, err := s.mt.Groups(r.Context())
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"available": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"available": true, "groups": groups})
}

func (s *Server) systemCheck() provision.Result {
	var res provision.Result
	if s.backend.Name() == store.PlatformKeenetic {
		if kb, ok := s.backend.(*keenetic.Backend); ok {
			res = provision.CheckKeenetic(kb.Ndmc)
		}
	}
	if res.Items == nil {
		res = provision.CheckOpenwrt()
	}
	// MagiTrickle: opkg-версия пакета != ревизии нашего бинаря (форк
	// ставится поверх пакета) - показываем реальную
	s.rescueMagitrickle(res.Items)
	s.enrichMagitrickleVersion(res.Items)
	// sniq ставится нашим кодом из релиза GitHub (126-док): строка как у MT,
	// действие перехватывает postSystemInstall
	p := s.sniqPaths()
	if sniq.Installed(p) {
		note := "пассивный сниффер SNI; управляется карточкой ниже"
		if !sniq.ManagedByMawg(p) {
			note = "установлен вне панели: заменять и удалять не буду"
		}
		res.Items = append(res.Items, provision.Item{
			ID: "sniq", Title: "SNI-помощник sniq", Installed: true,
			Version: sniqMarkerVersion(p), Note: note,
		})
	} else {
		res.Items = append(res.Items, provision.Item{
			ID: "sniq", Title: "SNI-помощник sniq", Installed: false,
			Action: "sniq", ActionLabel: "установить",
			Note: "доменные группы ловят адреса мимо DNS (ручной DNS, DoH, кэш)",
			Confirm: "Пассивный сниффер SNI (один небольшой бинарь, ~1 МБ) скачивается из релиза на GitHub, проверяется тест-запуском и ставится сервисом с автозапуском. Таблица имён живёт только в оперативной памяти с жёстким потолком, на флешку ничего не пишется.",
		})
	}
	return res
}

// rescueMagitrickle - живой демон MT при отсутствии записи в opkg/apk
// (ручная установка, снесённая запись после сбоя установки): строка
// зависимостей «нет - установить» рядом с работающим MT путала
// пользователей и звала установку поверх живого демона (жалобы 24.12,
// v0.9.0). Живой демон - главная правда: «установлен» с версией из его
// API; версию и действия обновления достроит enrichMagitrickleVersion.
// Мёртвый демон не спасаем: установка остаётся путём восстановления.
func (s *Server) rescueMagitrickle(items []provision.Item) {
	if s.mt == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if !s.mt.Available(ctx) {
		return
	}
	for i := range items {
		if items[i].ID != "magitrickle" || items[i].Installed {
			continue
		}
		items[i].Installed = true
		items[i].Version = s.mtRealVersion(ctx)
		items[i].Action, items[i].ActionLabel, items[i].Confirm = "", "", ""
		items[i].Note = "работает; установлен вне пакетного менеджера - записи в opkg/apk нет"
	}
}

func (s *Server) getSystemCheck(w http.ResponseWriter, r *http.Request) {
	// панель опрашивает проверку зависимостей каждые 60с, а каждая проверка
	// гоняет opkg/apk-пайплайны и version-запуски - на слабом роутере это
	// постоянная фоновая нагрузка; кэш 3 минуты, сбрасывается после установки
	s.sysCache.serve(w, 3*time.Minute, func() ([]byte, error) {
		return json.Marshal(s.systemCheck())
	})
}

func (s *Server) postSystemInstall(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID      string `json:"id"`
		Flavor  string `json:"flavor"`
		Source  string `json:"source"` // источник sing-box: extended|lx|upstream
		Backup  *bool  `json:"backup"`
		Replace bool   `json:"replace"`
		// Workdir - куда качать и распаковывать ядро: "" (авто: /tmp, если
		// влезает в tmpfs и RAM, иначе ПЗУ/флешка) | "disk" (всегда ПЗУ -
		// не занимать оперативную память; слово владельца 11.2026)
		Workdir string `json:"workdir"`
		// Progress - токен хода скачивания: панель генерирует заранее и
		// опрашивает /system/install/progress?id= во время установки
		Progress string `json:"progress"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.ID == "" {
		s.store.LogEvent("system", "install", "установка не запущена: кривой запрос")
		writeErr(w, fmt.Errorf("не указан id компонента"))
		return
	}
	if req.Progress != "" {
		s.installProgress.start(req.Progress)
		defer s.installProgress.finish(req.Progress)
		r = r.WithContext(context.WithValue(r.Context(), ctxProgressToken{}, req.Progress))
	}
	// "auto" - синоним "" (диалог установки слал литерал; регрессия
	// 10.3-10.5: установка lx падала «workdir: пусто (авто) или disk»)
	if req.Workdir == "auto" {
		req.Workdir = ""
	}
	if req.Workdir != "" && req.Workdir != "disk" {
		// отказ тоже в журнал: пользователь мог пытаться несколько раз, а
		// до установки дело не дошло - без события журнал молчал (14.11)
		s.store.LogEvent("system", "install", "установка "+req.ID+" не запущена: кривой workdir "+req.Workdir)
		writeErr(w, fmt.Errorf("workdir: пусто (авто) или disk"))
		return
	}
	if req.ID == "singbox-lx" {
		backup := true
		if req.Backup != nil {
			backup = *req.Backup
		}
		s.installLXCore(w, r, req.Flavor, backup, req.Source, req.Workdir)
		return
	}
	if req.ID == "mihomo" {
		backup := true
		if req.Backup != nil {
			backup = *req.Backup
		}
		s.installMihomoCore(w, r, req.Replace, backup, req.Workdir)
		return
	}
	// MagiTrickle ставим кодом из релиза mawg-форка (детект таргета, пакет
	// под opkg/apk) - шелл-скрипт bin.magitrickle.dev больше не предлагаем
	if req.ID == "magitrickle" {
		s.installMagitrickle(w, r)
		return
	}
	// sniq - из релиза GitHub своим установщиком (126-док)
	if req.ID == "sniq" {
		s.postSniqInstall(w, r)
		return
	}
	check := s.systemCheck()
	for _, item := range check.Items {
		if item.ID != req.ID {
			continue
		}
		if item.Installed || item.Action == "" {
			writeErr(w, fmt.Errorf("ничего не требуется для %s", item.ID))
			return
		}
		out, err := provision.Install(item.Action)
		s.store.LogEvent("system", "install", item.ID+": "+firstLine(out))
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error(), "output": out})
			return
		}
		s.sysCache.reset()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "output": out})
		return
	}
	writeErr(w, fmt.Errorf("компонент %s не найден", req.ID))
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i > 0 {
		return s[:i]
	}
	return s
}
