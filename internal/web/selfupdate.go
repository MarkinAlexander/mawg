package web

// Хендлеры/логика самообновления и перезапусков (из server.go). Ручная
// установка загруженного бинаря (повышение И откат): ассет релиза под
// архитектуру роутера подсказывает /system/update/manual-info, файл
// проверяется (ELF-архитектура, тест-запуск версии) и ставится атомарным
// rename с рестартом панели.

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"mawg/internal/magitrickle"
	"mawg/internal/platform"
	"mawg/internal/selfupdate"
	"mawg/internal/singbox"
	"mawg/internal/store"
)

func (s *Server) updateCheck(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, selfupdate.Check(r.Context(), s.version))
}

// mawgAssetOnce - ассет релиза под архитектуру ЭТОГО роутера; за жизнь
// процесса не меняется, детект гоняем один раз. mawgAssetOverride/секи ниже
// - подмены для тестов.
var (
	mawgAssetOnce sync.Once
	mawgAssetName string
	mawgAssetArch string
	// тестовые секи: архитектура, запуск версии, свой бинарь, рестарт
	mawgAssetOverride string
	mawgVersionRun    = func(path string) (string, error) {
		return platform.RunBoundedOutput(exec.Command(path, "-version"), 15*time.Second)
	}
	mawgSelfPath = func() (string, error) {
		bin, err := os.Executable()
		if err != nil {
			return "", err
		}
		return filepath.EvalSymlinks(bin)
	}
	mawgRestartFn = func(s *Server) error { return restartPanel(s) }
)

func mawgAsset() (suffix, detectArch string) {
	if mawgAssetOverride != "" {
		return mawgAssetOverride, "test"
	}
	mawgAssetOnce.Do(func() {
		if a, _, err := singbox.DetectLxArch(); err == nil {
			mawgAssetArch = a
			mawgAssetName = selfupdate.AssetSuffix(a)
		}
	})
	return mawgAssetName, mawgAssetArch
}

// getUpdateManualInfo - что скачивать этому роутеру (без GitHub: подсказка
// нужна как раз когда с роутера его нет).
func (s *Server) getUpdateManualInfo(w http.ResponseWriter, r *http.Request) {
	suffix, detect := mawgAsset()
	writeJSON(w, http.StatusOK, map[string]any{
		"current":     s.version,
		"arch":        suffix,
		"archDetail":  detect,
		"assetName":   "mawg-linux-" + suffix,
		"releasesURL": "https://github.com/" + selfupdate.Repo + "/releases",
	})
}

// postMawgUpload - фаза 1 ручной установки: файл принят в /tmp, проверен
// (размер, ELF-архитектура, тест-запуск версии) и запомнен до apply.
func (s *Server) postMawgUpload(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		writeErr(w, fmt.Errorf("файл не принят: %v", err))
		return
	}
	f, hdr, err := r.FormFile("file")
	if err != nil {
		writeErr(w, fmt.Errorf("файл не найден в запросе"))
		return
	}
	defer f.Close()
	tmp, err := os.CreateTemp("", "mawg-upload-")
	if err != nil {
		writeErr(w, err)
		return
	}
	_, cerr := io.Copy(tmp, io.LimitReader(f, 40<<20))
	tmp.Close()
	if cerr != nil {
		os.Remove(tmp.Name())
		writeErr(w, cerr)
		return
	}
	st, err := os.Stat(tmp.Name())
	if err != nil || st.Size() < 500_000 {
		os.Remove(tmp.Name())
		writeErr(w, fmt.Errorf("файл подозрительно мал (бинарь mawg - несколько МБ); это точно mawg-linux-<арх>?"))
		return
	}
	// архитектура: чужая не ставится даже с согласия - не запустится
	fileArch, err := singbox.ELFArch(tmp.Name())
	if err != nil {
		os.Remove(tmp.Name())
		writeErr(w, fmt.Errorf("это не ELF-бинарь: %v", err))
		return
	}
	wantSuffix, _ := mawgAsset()
	if selfupdate.AssetSuffix(fileArch) != wantSuffix {
		os.Remove(tmp.Name())
		writeErr(w, fmt.Errorf("бинарь для %s, а роутер - %s: нужен файл mawg-linux-%s", selfupdate.AssetSuffix(fileArch), wantSuffix, wantSuffix))
		return
	}
	if err := os.Chmod(tmp.Name(), 0o755); err != nil {
		os.Remove(tmp.Name())
		writeErr(w, err)
		return
	}
	out, err := mawgVersionRun(tmp.Name())
	if err != nil {
		os.Remove(tmp.Name())
		writeErr(w, fmt.Errorf("тест-запуск не удался: %v: %s", err, out))
		return
	}
	version := firstLine(out)
	if version == "" {
		os.Remove(tmp.Name())
		writeErr(w, fmt.Errorf("бинарь не назвал версию"))
		return
	}
	s.upMu.Lock()
	s.mawgUpPath = tmp.Name()
	s.upMu.Unlock()
	s.store.LogEvent("system", "update", "загружен бинарь "+version+" ("+hdr.Filename+")")
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"version":   version,
		"current":   s.version,
		"relation":  selfupdate.VersionRelation(s.version, version),
		"sizeBytes": st.Size(),
		"arch":      wantSuffix,
	})
}

// postMawgUploadApply - фаза 2: подменить бинарь и перезапустить панель.
// Ответ уходит раньше рестарта; старый бинарь сохраняется рядом как
// .pre-manual (страховка отката руками по SSH).
func (s *Server) postMawgUploadApply(w http.ResponseWriter, r *http.Request) {
	s.upMu.Lock()
	src := s.mawgUpPath
	s.mawgUpPath = ""
	s.upMu.Unlock()
	if src == "" {
		writeErr(w, fmt.Errorf("сначала загрузите файл (фаза проверки)"))
		return
	}
	defer os.Remove(src)
	bin, err := mawgSelfPath()
	if err != nil {
		writeErr(w, fmt.Errorf("путь своего бинаря: %v", err))
		return
	}
	// версия заново: между upload и apply могли пройти часы
	out, err := mawgVersionRun(src)
	if err != nil {
		writeErr(w, fmt.Errorf("тест-запуск не удался: %v: %s", err, out))
		return
	}
	to := firstLine(out)
	data, err := os.ReadFile(src)
	if err != nil {
		writeErr(w, err)
		return
	}
	// бэкап текущего (перезаписываем прошлый: место на флешке дороже)
	if cur, err := os.ReadFile(bin); err == nil {
		os.WriteFile(bin+".pre-manual", cur, 0o755)
	}
	staged := bin + ".mawg-new"
	if err := os.WriteFile(staged, data, 0o755); err != nil {
		writeErr(w, err)
		return
	}
	// rename поверх работающего бинаря легален на Linux: процесс доживает
	// на старом inode, новый подхватит рестарт
	if err := os.Rename(staged, bin); err != nil {
		os.Remove(staged)
		writeErr(w, fmt.Errorf("подмена бинаря: %v", err))
		return
	}
	if err := mawgRestartFn(s); err != nil {
		writeErr(w, fmt.Errorf("бинарь установлен в %s, но перезапустить панель не вышло: %v (перезапустите службу сами)", bin, err))
		return
	}
	s.store.LogEvent("system", "update", "ручная установка: "+s.version+" -> "+to)
	writeJSON(w, http.StatusOK, map[string]string{"ok": "restarting", "from": s.version, "to": to})
}

func (s *Server) updateRun(w http.ResponseWriter, r *http.Request) {
	info := selfupdate.Check(r.Context(), s.version)
	if info.Error != "" {
		writeErr(w, fmt.Errorf("%s", info.Error))
		return
	}
	if !info.Update {
		writeErr(w, fmt.Errorf("обновлений нет (текущая %s, последняя %s)", info.Current, info.Latest))
		return
	}
	s.store.LogEvent("system", "update", "запуск обновления до "+info.Latest)
	// токен хода скачивания: панель опрашивает progress?id=, пока Update
	// бежит в фоне (бинарь качается с прогрессом внутри selfupdate.Run)
	token := fmt.Sprintf("upd-%d", time.Now().UnixNano())
	s.installProgress.start(token)
	go func() {
		defer s.installProgress.finish(token)
		cb := func(done, total int64) { s.installProgress.update(token, done, total) }
		if err := selfupdate.Run(context.Background(), cb); err != nil {
			s.store.LogEvent("system", "update", "обновление не удалось: "+err.Error())
		}
	}()
	writeJSON(w, http.StatusOK, map[string]string{"ok": "started", "to": info.Latest, "progress": token})
}

// restartPanel - рестарт в отложенной горутине (ответ уходит раньше);
// ошибка - только отсутствующий init-скрипт: тогда вызывающий не трогает
// состояние.
func restartPanel(s *Server) error {
	script := mawgServiceScript(s.backend.Name() == store.PlatformKeenetic)
	if _, err := os.Stat(script); err != nil {
		return fmt.Errorf("init-скрипт не найден: %s", script)
	}
	go func() {
		time.Sleep(700 * time.Millisecond)
		cmd := exec.Command(script, "restart")
		cmd.Stdout = nil
		cmd.Stderr = nil
		cmd.Run()
	}()
	return nil
}

// postSystemRestart перезапускает сервис: ответ уходит раньше, чем
// демон снимется.
func (s *Server) postSystemRestart(w http.ResponseWriter, r *http.Request) {
	if err := restartPanel(s); err != nil {
		writeErr(w, err)
		return
	}
	s.store.LogEvent("settings", "server", "перезапуск панели из веб-интерфейса")
	writeJSON(w, http.StatusOK, map[string]string{"ok": "restarting"})
}

// postMTRestart - рестарт активного MagiTrickle (платформенно:
// Кинетик S98mtc/S99magitrickle, OpenWrt mtc/magitrickle).
// Слово владельца 03.11: кнопка на вкладке Система - геоблок удобнее
// проверять перезапуском MT прямо из панели.
func (s *Server) postMTRestart(w http.ResponseWriter, r *http.Request) {
	if err := s.backend.RestartMagitrickle(); err != nil {
		writeErr(w, err)
		return
	}
	// рантайм перезагружен с диска: пропажи после рестарта - усечения,
	// не удаления пользователя, fight-счётчики начинаем заново (09.12)
	magitrickle.ResetFightCounters()
	s.store.LogEvent("settings", "server", "перезапуск MagiTrickle из веб-интерфейса")
	writeJSON(w, http.StatusOK, map[string]string{"ok": "restarting"})
}

// postMTrecheck - ручная перепроверка глючной сборки MT (кнопка панели,
// 114-док): та же проба совместимости, чистая запись снимает липкий флаг.
// Async: результат в журнале и в /status.
func (s *Server) postMTrecheck(w http.ResponseWriter, r *http.Request) {
	if s.engine == nil {
		writeErr(w, fmt.Errorf("движок не запущен"))
		return
	}
	if !s.engine.RecheckMagitrickle() {
		writeErr(w, fmt.Errorf("MT не отвечает"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"ok": "recheck started"})
}
