package sniq

// Установка/обновление/удаление демона sniq (126-док, этап 4). Жизненный
// цикл - init-скриптом из релизного архива (procd на OpenWrt, S99 в Entware
// на Keenetic): автозапуск роутера живёт без mawg, надзор (healthz) - в
// поллере rotator. Конфиг при обновлении не трогаем; смена токена в панели
// переписывает его и рестартует демона (listen/token у sniq вступают только
// после рестарта).

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"mawg/internal/platform"
)

// Paths - где живёт sniq на роутере.
type Paths struct {
	Bin          string
	ConfDir      string
	Conf         string
	InitScript   string
	InitDisabled string // keenetic: близнец «выключено»
	PIDFile      string
	MarkerDir    string
	OpenWrt      bool
}

func PathsFor(platformName string) Paths {
	if platformName == "keenetic" {
		return Paths{
			Bin:          "/opt/bin/sniq",
			ConfDir:      "/opt/etc/sniq",
			Conf:         "/opt/etc/sniq/sniq.json",
			InitScript:   "/opt/etc/init.d/S99sniq",
			InitDisabled: "/opt/etc/init.d/disabled.S99sniq",
			PIDFile:      "/opt/var/run/sniq.pid",
			MarkerDir:    "/opt/etc/sniq-mawg",
		}
	}
	return Paths{
		Bin:        "/usr/bin/sniq",
		ConfDir:    "/etc/sniq",
		Conf:       "/etc/sniq/sniq.json",
		InitScript: "/etc/init.d/sniq",
		PIDFile:    "/var/run/sniq.pid",
		MarkerDir:  "/etc/sniq-mawg",
		OpenWrt:    true,
	}
}

const markerFile = ".installed-by-mawg"

// ManagedByMawg - ставили ли мы (маркер); чужую установку не трогаем.
func ManagedByMawg(p Paths) bool {
	b, err := os.ReadFile(filepath.Join(p.MarkerDir, markerFile))
	return err == nil && len(b) > 0
}

// Installed - бинарь на месте (статус карточки).
func Installed(p Paths) bool {
	st, err := os.Stat(p.Bin)
	return err == nil && st.Mode().IsRegular()
}

// RunFn - запуск команды (подменяется в тестах).
type RunFn func(argv0 string, args ...string) ([]byte, error)

var runCmd RunFn = func(argv0 string, args ...string) ([]byte, error) {
	out, err := platform.RunBoundedOutput(exec.Command(argv0, args...), 20*time.Second)
	return []byte(out), err
}

// FetchFn - скачивание в файл (подменяется в тестах).
type FetchFn func(ctx context.Context, url, dest string) (int64, error)

var fetchTo FetchFn = func(ctx context.Context, url, dest string) (int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("скачивание %s: HTTP %d", url, resp.StatusCode)
	}
	f, err := os.Create(dest)
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(f, resp.Body)
	cerr := f.Close()
	if err != nil {
		return n, err
	}
	return n, cerr
}

// BinVersion - версия бинаря на диске (тест-запуск).
func BinVersion(bin string, run RunFn) (string, error) {
	if run == nil {
		run = runCmd
	}
	out, err := run(bin, "--version")
	if err != nil {
		return "", fmt.Errorf("тест-запуск: %v: %s", err, strings.TrimSpace(string(out)))
	}
	// "sniq v0.1.0" / "sniq dev"
	f := strings.Fields(strings.TrimSpace(string(out)))
	if len(f) >= 2 && f[0] == "sniq" {
		return f[1], nil
	}
	return strings.TrimSpace(string(out)), nil
}

// archivePayload - нужные члены релизного архива.
type archivePayload struct {
	bin     []byte
	conf    []byte
	keen    []byte // S99sniq (Entware)
	openwrt []byte // sniq.init (procd)
}

// unpackArchive разбирает tar.gz: внутри каталог sniq-<tag>-<target>/ с
// бинарём, sniq.json, S99sniq, sniq.init и лицензиями.
func unpackArchive(data []byte) (archivePayload, error) {
	var p archivePayload
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return p, fmt.Errorf("архив не gzip: %v", err)
	}
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return p, fmt.Errorf("архив повреждён: %v", err)
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		base := filepath.Base(hdr.Name)
		// бинарь узнаём по имени без суффиксов; лимит 32 МБ - от битых архивов
		var dst *[]byte
		switch base {
		case "sniq":
			dst = &p.bin
		case "sniq.json":
			dst = &p.conf
		case "S99sniq":
			dst = &p.keen
		case "sniq.init":
			dst = &p.openwrt
		default:
			continue
		}
		if dst == nil || hdr.Size > 32<<20 {
			continue
		}
		b, err := io.ReadAll(tr)
		if err != nil {
			return p, err
		}
		*dst = b
	}
	if len(p.bin) == 0 {
		return p, fmt.Errorf("в архиве нет бинаря sniq")
	}
	return p, nil
}

// patchToken - вписать токен в конфиг (первичная запись).
func patchToken(conf []byte, token string) []byte {
	if len(conf) == 0 || token == "" {
		return conf
	}
	var m map[string]any
	if err := json.Unmarshal(conf, &m); err != nil {
		return conf
	}
	m["token"] = token
	out, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return conf
	}
	return append(out, '\n')
}

// WriteToken - обновить токен в конфиге живого демона и перезапустить его
// (смена из карточки; listen/token вступают только после рестарта).
func WriteToken(p Paths, token string, run RunFn) error {
	b, err := os.ReadFile(p.Conf)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p.Conf), 0o755); err != nil {
		return err
	}
	if err := writeAtomic(p.Conf, patchToken(b, token)); err != nil {
		return err
	}
	return RestartService(p, run)
}

type InstallOptions struct {
	Paths
	Asset ReleaseAsset
	// Archive - содержимое релизного архива при ручной загрузке (офлайн-
	// роутер); при пустом скачивается Asset.URL
	Archive []byte
	Token   string // вписать при первичной записи конфига

	// подмены для тестов
	Fetch FetchFn
	Run   RunFn
	Now   func() time.Time
}

type InstallResult struct {
	Tag     string `json:"tag"`
	Version string `json:"version"`
	Log     string `json:"log"`
	// ConfWritten - конфига не было, записали (обновление не трогает)
	ConfWritten bool `json:"confWritten,omitempty"`
	// Restarted - демон уже стоял, перезапущен с новым бинарём
	Restarted bool `json:"restarted,omitempty"`
}

func (o InstallOptions) fetch(ctx context.Context, url, dest string) (int64, error) {
	if o.Fetch != nil {
		return o.Fetch(ctx, url, dest)
	}
	return fetchTo(ctx, url, dest)
}

func (o InstallOptions) run(argv0 string, args ...string) ([]byte, error) {
	if o.Run != nil {
		return o.Run(argv0, args...)
	}
	return runCmd(argv0, args...)
}

func (o InstallOptions) now() time.Time {
	if o.Now != nil {
		return o.Now()
	}
	return time.Now()
}

func writeAtomic(path string, data []byte) error {
	tmp := path + ".mawg-tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Install ставит/обновляет sniq из релизного архива: скачать, распаковать,
// тест-запуск, стоп, staged-подмена бинаря, конфиг только если не было,
// init-скрипт по платформе, старт, маркер.
func Install(ctx context.Context, o InstallOptions) (InstallResult, error) {
	var log strings.Builder
	res := InstallResult{Tag: o.Asset.Name}
	step := func(format string, a ...any) {
		fmt.Fprintf(&log, "- "+format+"\n", a...)
	}
	if o.Bin == "" || (o.Asset.URL == "" && len(o.Archive) == 0) {
		return res, fmt.Errorf("не заданы путь установки или архив релиза")
	}
	wasInstalled := Installed(o.Paths)
	if wasInstalled {
		if v, err := BinVersion(o.Bin, o.Run); err == nil {
			res.Restarted = true
			step("текущая версия: %s", v)
		}
	}

	tmpDir, err := os.MkdirTemp("", "sniq-install-")
	if err != nil {
		return res, err
	}
	defer os.RemoveAll(tmpDir)
	var data []byte
	if len(o.Archive) > 0 {
		data = o.Archive
		step("архив загружен вручную (%s)", mb(int64(len(data))))
	} else {
		// сеть - пока демон жив (DNS на Кинетике завёрнут в MT, как у mtinstall)
		archive := filepath.Join(tmpDir, "sniq.tar.gz")
		step("скачиваю %s (%s)", o.Asset.Name, mb(o.Asset.Size))
		n, err := o.fetch(ctx, o.Asset.URL, archive)
		if err != nil {
			return res, fmt.Errorf("скачивание: %v", err)
		}
		if n < 50_000 || n > 64<<20 {
			return res, fmt.Errorf("странный размер архива: %s", mb(n))
		}
		data, err = os.ReadFile(archive)
		if err != nil {
			return res, err
		}
	}
	payload, err := unpackArchive(data)
	if err != nil {
		return res, err
	}
	step("архив распакован, бинарь %s", mb(int64(len(payload.bin))))

	// тест-запуск из временного каталога - до остановки живого демона
	testBin := filepath.Join(tmpDir, "sniq")
	if err := os.WriteFile(testBin, payload.bin, 0o755); err != nil {
		return res, err
	}
	version, err := BinVersion(testBin, o.Run)
	if err != nil {
		return res, err
	}
	res.Version = version
	step("тест-запуск: sniq %s", version)

	// стоп: init-скриптом, затем по pid-файлу (скрипта могло не быть)
	if wasInstalled {
		stopService(o.Paths, o.run, step)
	}

	if err := os.MkdirAll(filepath.Dir(o.Bin), 0o755); err != nil {
		return res, err
	}
	staged := o.Bin + ".mawg-new"
	if err := os.WriteFile(staged, payload.bin, 0o755); err != nil {
		return res, err
	}
	if err := os.Rename(staged, o.Bin); err != nil {
		os.Remove(staged)
		return res, err
	}
	step("бинарь установлен: %s", o.Bin)

	res.ConfWritten = false
	if _, err := os.Stat(o.Conf); os.IsNotExist(err) {
		conf := payload.conf
		if len(conf) == 0 {
			conf = []byte("{\n  \"listen\": \"127.0.0.1:8096\"\n}\n")
		}
		conf = patchToken(conf, o.Token)
		if err := os.MkdirAll(o.ConfDir, 0o755); err != nil {
			return res, err
		}
		if err := writeAtomic(o.Conf, conf); err != nil {
			return res, err
		}
		res.ConfWritten = true
		step("конфиг записан: %s", o.Conf)
	} else {
		step("конфиг на месте, не трогаю: %s", o.Conf)
	}

	// init-скрипт: перезаписываем всегда (обновляется вместе с релизом)
	script := payload.keen
	if o.OpenWrt {
		script = payload.openwrt
	}
	if len(script) > 0 {
		if err := os.MkdirAll(filepath.Dir(o.InitScript), 0o755); err != nil {
			return res, err
		}
		if err := writeAtomic(o.InitScript, script); err != nil {
			return res, err
		}
		if err := os.Chmod(o.InitScript, 0o755); err != nil {
			return res, err
		}
		if o.OpenWrt {
			if out, err := o.run(o.InitScript, "enable"); err != nil {
				step("init enable не удался: %v: %s", err, strings.TrimSpace(string(out)))
			}
		}
		step("init-скрипт: %s", o.InitScript)
	}

	if out, err := o.run(o.InitScript, "start"); err != nil {
		return res, fmt.Errorf("старт: %v: %s", err, strings.TrimSpace(string(out)))
	}
	step("демон запущен")

	if err := os.MkdirAll(o.MarkerDir, 0o755); err != nil {
		return res, err
	}
	marker, _ := json.Marshal(map[string]string{
		"tag":       o.Asset.Name,
		"version":   version,
		"installed": o.now().UTC().Format(time.RFC3339),
	})
	if err := writeAtomic(filepath.Join(o.MarkerDir, markerFile), marker); err != nil {
		return res, err
	}
	res.Log = log.String()
	return res, nil
}

func stopService(p Paths, run RunFn, step func(string, ...any)) {
	if out, err := run(p.InitScript, "stop"); err != nil {
		step("init stop: %v: %s", err, strings.TrimSpace(string(out)))
	}
	// pid-файл переживает скрипт: добиваем и ждём смерти (socket-путь MT
	// здесь не нужен - API на TCP)
	if b, err := os.ReadFile(p.PIDFile); err == nil {
		pid := strings.TrimSpace(string(b))
		if pid != "" {
			run("kill", pid)
			for i := 0; i < 5; i++ {
				if _, err := run("kill", "-0", pid); err != nil {
					return
				}
				time.Sleep(300 * time.Millisecond)
			}
			run("kill", "-9", pid)
			step("демон не умер сам, убит по pid %s", pid)
		}
	}
}

func mb(n int64) string {
	return strconv.FormatFloat(float64(n)/(1<<20), 'f', 1, 64) + " МБ"
}

// StartService/StopService/RestartService - управление демоном из карточки
// и надзора поллера.
func StartService(p Paths, run RunFn) error {
	if run == nil {
		run = runCmd
	}
	_, err := run(p.InitScript, "start")
	return err
}

func StopService(p Paths, run RunFn) error {
	if run == nil {
		run = runCmd
	}
	_, err := run(p.InitScript, "stop")
	return err
}

func RestartService(p Paths, run RunFn) error {
	if run == nil {
		run = runCmd
	}
	_, err := run(p.InitScript, "restart")
	return err
}

// Running - жив ли процесс по pid-файлу (статус карточки без HTTP).
func Running(p Paths, run RunFn) bool {
	if run == nil {
		run = runCmd
	}
	b, err := os.ReadFile(p.PIDFile)
	if err != nil {
		return false
	}
	pid := strings.TrimSpace(string(b))
	if pid == "" {
		return false
	}
	_, err = run("kill", "-0", pid)
	return err == nil
}

// Uninstall - полное удаление: стоп, бинарь, init-скрипты (включая
// keenetic-близнец «выключено»), конфиг и маркер. Чужая установка (без
// маркера) не трогается.
func Uninstall(p Paths, run RunFn) error {
	if run == nil {
		run = runCmd
	}
	if !ManagedByMawg(p) {
		return fmt.Errorf("sniq установлен не панелью (нет маркера) - удалять вручную")
	}
	var log strings.Builder
	step := func(format string, a ...any) {
		fmt.Fprintf(&log, "- "+format+"\n", a...)
	}
	if _, err := run(p.InitScript, "stop"); err != nil {
		step("init stop: %v", err)
	}
	if p.OpenWrt {
		run(p.InitScript, "disable")
	}
	if b, err := os.ReadFile(p.PIDFile); err == nil {
		if pid := strings.TrimSpace(string(b)); pid != "" {
			run("kill", pid)
		}
	}
	for _, path := range []string{p.Bin, p.Bin + ".mawg-new", p.InitScript, p.InitDisabled, p.PIDFile} {
		if path == "" {
			continue
		}
		if err := os.RemoveAll(path); err != nil {
			return fmt.Errorf("удаление %s: %v", path, err)
		}
	}
	if err := os.RemoveAll(p.ConfDir); err != nil {
		return fmt.Errorf("удаление %s: %v", p.ConfDir, err)
	}
	if err := os.RemoveAll(p.MarkerDir); err != nil {
		return fmt.Errorf("удаление %s: %v", p.MarkerDir, err)
	}
	_ = log.String()
	return nil
}
