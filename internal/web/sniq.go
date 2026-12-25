package web

// Хендлеры SNI-помощника sniq (126-док, этап 4): карточка на вкладке
// «Система» - установка/обновление/удаление демона, статус (healthz, память
// таблицы из /stats), настройки доступа (адрес/токен/вкл). Установка дублирована
// строкой в таблице зависимостей (system/check id="sniq").

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"mawg/internal/sniq"
)

func (s *Server) sniqPaths() sniq.Paths {
	return sniq.PathsFor(s.backend.Name())
}

func (s *Server) sniqClient() *sniq.Client {
	_, url, token := s.store.SniqSettings()
	return sniq.New(url, token)
}

// sniqMarkerVersion - версия из маркера установки (без тест-запуска бинаря).
func sniqMarkerVersion(p sniq.Paths) string {
	b, err := os.ReadFile(filepath.Join(p.MarkerDir, ".installed-by-mawg"))
	if err != nil {
		return ""
	}
	var m map[string]string
	if json.Unmarshal(b, &m) != nil {
		return ""
	}
	return m["version"]
}

// waitSniqHealth - после старта демона ждём готовность API (как mtVersionWait
// у MT: procd/Entware поднимают службу не мгновенно).
func (s *Server) waitSniqHealth(timeout time.Duration) bool {
	c := s.sniqClient()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if c.Healthz(context.Background()) {
			return true
		}
		time.Sleep(500 * time.Millisecond)
	}
	return false
}

// sniqAssetArchOnce - суффикс архивов sniq для архитектуры этого роутера;
// за жизнь процесса не меняется, детект (opkg/ELF/uname) гоняем один раз.
var (
	sniqArchOnce sync.Once
	sniqArchName string
)

func sniqAssetArch() string {
	sniqArchOnce.Do(func() {
		if a, _, err := sniq.DetectArch(); err == nil {
			sniqArchName = sniq.AssetArch(a)
		}
	})
	return sniqArchName
}

func (s *Server) getSniqStatus(w http.ResponseWriter, r *http.Request) {
	p := s.sniqPaths()
	enabled, url, token := s.store.SniqSettings()
	out := map[string]any{
		"installed":       sniq.Installed(p),
		"managed":         sniq.ManagedByMawg(p),
		"enabled":         enabled,
		"url":             url,
		"tokenConfigured": token != "",
		// для подсказки «Загрузить архив»: какой файл качать этому роутеру
		"arch": sniqAssetArch(),
	}
	version := ""
	healthy := false
	c := s.sniqClient()
	if c.Healthz(r.Context()) {
		healthy = true
		if v, err := c.Version(r.Context()); err == nil {
			version = v
		}
		if st, err := c.Stats(r.Context()); err == nil {
			out["stats"] = st
		}
	}
	if version == "" {
		version = sniqMarkerVersion(p)
	}
	out["healthy"] = healthy
	out["version"] = version
	if sniq.Installed(p) {
		out["running"] = healthy // pid-файл вторичен: API истина
	}
	if s.engine != nil {
		st := s.engine.SniqStatus()
		out["learned"] = map[string]any{"groups": st.Groups, "total": st.Total}
		if st.LastError != "" {
			out["lastError"] = st.LastError
		}
		if st.LastOK != "" {
			out["lastOk"] = st.LastOK
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) getSniqReleases(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	rel, err := sniq.LatestReleaseFn(ctx)
	if err != nil {
		writeErr(w, err)
		return
	}
	arch, detail, err := sniq.DetectArch()
	if err != nil {
		writeErr(w, err)
		return
	}
	asset, ok := rel.Asset(arch)
	out := map[string]any{
		"tag":        rel.Tag,
		"arch":       arch,
		"archDetail": detail,
		"asset":      nil,
	}
	current := sniqMarkerVersion(s.sniqPaths())
	if v, verr := s.sniqClient().Version(ctx); verr == nil && v != "" {
		current = v
	}
	out["current"] = current
	if ok {
		out["asset"] = asset
		// тег маркера vs тег релиза: версия демона и тег не обязаны совпадать
		// посимвольно (dev-сборки), обновляемость решает по маркеру
		b, _ := os.ReadFile(filepath.Join(s.sniqPaths().MarkerDir, ".installed-by-mawg"))
		var m map[string]string
		json.Unmarshal(b, &m)
		out["updateAvailable"] = m["tag"] != asset.Name
	}
	writeJSON(w, http.StatusOK, out)
}

// putSniqSettings - адрес/токен/вкл из карточки. Токен: nil = не менять,
// пустая строка = убрать (панель не читает его обратно, только configured).
func (s *Server) putSniqSettings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Enabled bool    `json:"enabled"`
		URL     string  `json:"url"`
		Token   *string `json:"token"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, fmt.Errorf("кривой запрос"))
		return
	}
	url := req.URL
	if url == "" {
		url = "http://127.0.0.1:8096"
	}
	if len(url) > 200 || (len(url) < 7 || url[:7] != "http://") {
		writeErr(w, fmt.Errorf("адрес вида http://127.0.0.1:8096"))
		return
	}
	_, _, oldToken := s.store.SniqSettings()
	token := oldToken
	if req.Token != nil {
		token = *req.Token
	}
	if len(token) > 128 {
		writeErr(w, fmt.Errorf("токен длинноват (до 128 символов)"))
		return
	}
	if err := s.store.SetSniqSettings(req.Enabled, url, token); err != nil {
		writeErr(w, err)
		return
	}
	msg := "выключен"
	if req.Enabled {
		msg = "включён"
	}
	s.store.LogEvent("sniq", "settings", "синк адресов в группы "+msg)
	// смена токена у живого демона: конфиг + рестарт (sniq берёт listen/token
	// только при старте); mawg продолжит новым значением со следующего тика
	if req.Token != nil && *req.Token != oldToken && sniq.Installed(s.sniqPaths()) {
		if err := sniq.WriteToken(s.sniqPaths(), token, nil); err != nil {
			s.store.LogEvent("sniq", "settings", "токен в конфиг демона не записан: "+err.Error())
		} else {
			s.store.LogEvent("sniq", "settings", "токен демона обновлён, демон перезапущен")
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled": req.Enabled, "url": url, "tokenConfigured": token != "",
	})
}

// postSniqInstall - установка/обновление из релиза GitHub (строка в таблице
// зависимостей с id="sniq" приходит сюда же).
func (s *Server) postSniqInstall(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 290*time.Second)
	defer cancel()
	rel, err := sniq.LatestReleaseFn(ctx)
	if err != nil {
		s.store.LogEvent("sniq", "install", "релиз не прочитан: "+err.Error())
		writeErr(w, err)
		return
	}
	arch, _, err := sniq.DetectArch()
	if err != nil {
		s.store.LogEvent("sniq", "install", "архитектура не определена: "+err.Error())
		writeErr(w, err)
		return
	}
	asset, ok := rel.Asset(arch)
	if !ok {
		err := fmt.Errorf("в релизе %s нет архива для архитектуры %s", rel.Tag, arch)
		s.store.LogEvent("sniq", "install", err.Error())
		writeErr(w, err)
		return
	}
	_, _, token := s.store.SniqSettings()
	res, err := sniq.Install(ctx, sniq.InstallOptions{
		Paths: s.sniqPaths(),
		Asset: asset,
		Token: token,
		Progress: s.progressFromCtx(ctx),
	})
	if err != nil {
		s.store.LogEvent("sniq", "install", "не удалась: "+err.Error())
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error(), "output": res.Log})
		return
	}
	if !s.waitSniqHealth(15 * time.Second) {
		msg := "демон не поднялся за 15с - смотрите syslog (sniq) и конфиг " + s.sniqPaths().Conf
		s.store.LogEvent("sniq", "install", msg)
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": msg, "output": res.Log})
		return
	}
	s.sysCache.reset()
	s.store.LogEvent("sniq", "install", "установлен "+res.Version+" ("+asset.Name+")")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "output": res.Log, "version": res.Version, "tag": asset.Name})
}

// postSniqUpload - установка из загруженного вручную релизного архива
// (офлайн-роутер; аналог заливки бинарей движков).
func (s *Server) postSniqUpload(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		writeErr(w, fmt.Errorf("архив не принят: %v", err))
		return
	}
	f, hdr, err := r.FormFile("file")
	if err != nil {
		writeErr(w, fmt.Errorf("файл не найден в запросе"))
		return
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 64<<20))
	if err != nil {
		writeErr(w, err)
		return
	}
	_, _, token := s.store.SniqSettings()
	res, err := sniq.Install(r.Context(), sniq.InstallOptions{
		Paths:   s.sniqPaths(),
		Archive: data,
		Token:   token,
	})
	if err != nil {
		s.store.LogEvent("sniq", "install", "загруженный архив не встал: "+err.Error())
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error(), "output": res.Log})
		return
	}
	if !s.waitSniqHealth(15 * time.Second) {
		msg := "демон не поднялся за 15с - смотрите syslog (sniq) и конфиг " + s.sniqPaths().Conf
		s.store.LogEvent("sniq", "install", msg)
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": msg, "output": res.Log})
		return
	}
	s.sysCache.reset()
	s.store.LogEvent("sniq", "install", "установлен из загруженного архива "+hdr.Filename+" ("+res.Version+")")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "output": res.Log, "version": res.Version})
}

// postSniqPower - старт/стоп/рестарт/полное удаление. Удаление сносит бинарь,
// init-скрипт, конфиг и managed-правила в группах.
func (s *Server) postSniqPower(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Action string `json:"action"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Action == "" {
		writeErr(w, fmt.Errorf("нужно действие start|stop|restart|uninstall"))
		return
	}
	p := s.sniqPaths()
	if !sniq.Installed(p) && req.Action != "uninstall" {
		writeErr(w, fmt.Errorf("sniq не установлен"))
		return
	}
	switch req.Action {
	case "start":
		if err := sniq.StartService(p, nil); err != nil {
			writeErr(w, fmt.Errorf("старт: %v", err))
			return
		}
		if !s.waitSniqHealth(15 * time.Second) {
			writeErr(w, fmt.Errorf("демон не поднялся за 15с - смотрите syslog (sniq)"))
			return
		}
		s.store.LogEvent("sniq", "power", "демон запущен")
	case "stop":
		if err := sniq.StopService(p, nil); err != nil {
			writeErr(w, fmt.Errorf("стоп: %v", err))
			return
		}
		s.store.LogEvent("sniq", "power", "демон остановлен")
	case "restart":
		if err := sniq.RestartService(p, nil); err != nil {
			writeErr(w, fmt.Errorf("рестарт: %v", err))
			return
		}
		if !s.waitSniqHealth(15 * time.Second) {
			writeErr(w, fmt.Errorf("демон не поднялся за 15с - смотрите syslog (sniq)"))
			return
		}
		s.store.LogEvent("sniq", "power", "демон перезапущен")
	case "uninstall":
		if err := sniq.Uninstall(p, nil); err != nil {
			writeErr(w, err)
			return
		}
		if s.engine != nil {
			s.engine.SniqTeardown()
		}
		s.sysCache.reset()
		s.store.LogEvent("sniq", "power", "полностью удалён (бинарь, init-скрипт, конфиг, адреса из групп)")
	default:
		writeErr(w, fmt.Errorf("неизвестное действие %q", req.Action))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
