package sniq

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// тестовый релизный архив: каталог sniq-vTEST-linux-test/ с бинарём-заглушкой,
// конфигом, обоими init-скриптами и раздутыми лицензиями под sanity-порог
// размера (как собирает scripts/release.sh)
func fixtureArchiveBig(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	add := func(name string, data []byte) {
		tw.WriteHeader(&tar.Header{Name: "sniq-vTEST-linux-test/" + name, Mode: 0o755, Size: int64(len(data))})
		tw.Write(data)
	}
	add("sniq", []byte("#!/bin/sh\necho dummy\n"))
	add("sniq.json", []byte("{\n  \"listen\": \"127.0.0.1:8096\",\n  \"table\": { \"max_names\": 20000 }\n}\n"))
	add("S99sniq", []byte("#!/bin/sh\n# keenetic\n"))
	add("sniq.init", []byte("#!/bin/sh /etc/rc.common\n# openwrt\n"))
	// несжимаемая «лицензия»: реальный архив тащит UPX-бинарь, тестовый
	// должен честно пройти sanity-порог размера
	pad := make([]byte, 80_000)
	rnd := uint32(12345)
	for i := range pad {
		rnd = rnd*1664525 + 1013904223
		pad[i] = byte(rnd >> 16)
	}
	add("LICENSE", pad)
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

// runMock исполняет «бинарь» как shell-скрипт с шебангом
type runMock struct{ calls []string }

func (r *runMock) run(argv0 string, args ...string) ([]byte, error) {
	r.calls = append(r.calls, argv0+" "+strings.Join(args, " "))
	if strings.HasSuffix(argv0, "sniq") && len(args) == 1 && args[0] == "--version" {
		return []byte("sniq vTEST\n"), nil
	}
	if argv0 == "kill" {
		return nil, nil
	}
	b, err := os.ReadFile(argv0)
	if err != nil {
		return nil, fmt.Errorf("нет файла %s", argv0)
	}
	_ = b
	return nil, nil
}

func testPaths(root string) Paths {
	return Paths{
		Bin:          filepath.Join(root, "opt", "bin", "sniq"),
		ConfDir:      filepath.Join(root, "opt", "etc", "sniq"),
		Conf:         filepath.Join(root, "opt", "etc", "sniq", "sniq.json"),
		InitScript:   filepath.Join(root, "opt", "etc", "init.d", "S99sniq"),
		InitDisabled: filepath.Join(root, "opt", "etc", "init.d", "disabled.S99sniq"),
		PIDFile:      filepath.Join(root, "opt", "var", "run", "sniq.pid"),
		MarkerDir:    filepath.Join(root, "opt", "etc", "sniq-mawg"),
	}
}

func TestInstallFreshAndConfigToken(t *testing.T) {
	root := t.TempDir()
	p := testPaths(root)
	big := fixtureArchiveBig(t)
	rm := &runMock{}
	opts := InstallOptions{
		Paths: p,
		Asset: ReleaseAsset{Name: "sniq-vTEST-linux-test.tar.gz", URL: "http://fixture/sniq.tar.gz", Size: int64(len(big))},
		Token: "sectok",
		Fetch: func(ctx context.Context, url, dest string) (int64, error) {
			return int64(len(big)), os.WriteFile(dest, big, 0o644)
		},
		Run: rm.run,
		Now: func() time.Time { return time.Unix(1_700_000_000, 0) },
	}
	res, err := Install(context.Background(), opts)
	if err != nil {
		t.Fatalf("install: %v\n%s", err, res.Log)
	}
	if res.Version != "vTEST" || !res.ConfWritten || res.Restarted {
		t.Fatalf("res: %+v", res)
	}
	for _, path := range []string{p.Bin, p.Conf, p.InitScript, filepath.Join(p.MarkerDir, markerFile)} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("нет %s: %v", path, err)
		}
	}
	// конфиг с вписанным токеном
	conf, _ := os.ReadFile(p.Conf)
	if !strings.Contains(string(conf), "\"sectok\"") || !strings.Contains(string(conf), "max_names") {
		t.Fatalf("конфиг: %s", conf)
	}
	// режим исполнения проверяем только на unix-хосте: windows Stat не
	// отражает chmod, тесты крутят и там, и там
	if runtime.GOOS != "windows" {
		st, _ := os.Stat(p.Bin)
		if st.Mode()&0o111 == 0 {
			t.Fatal("бинарь не исполняемый")
		}
	}
	// маркер содержателен
	mb, _ := os.ReadFile(filepath.Join(p.MarkerDir, markerFile))
	var m map[string]string
	json.Unmarshal(mb, &m)
	if m["version"] != "vTEST" || m["installed"] == "" {
		t.Fatalf("маркер: %s", mb)
	}
	if !ManagedByMawg(p) || !Installed(p) {
		t.Fatal("детект установки")
	}
}

func TestInstallUpdateKeepsConfig(t *testing.T) {
	root := t.TempDir()
	p := testPaths(root)
	// уже стоит: конфиг с юзерской правкой, старый бинарь, маркер
	os.MkdirAll(p.ConfDir, 0o755)
	os.WriteFile(p.Conf, []byte("{\n  \"listen\": \"127.0.0.1:9090\",\n  \"table\": { \"max_names\": 100 }\n}\n"), 0o644)
	os.MkdirAll(filepath.Dir(p.Bin), 0o755)
	os.WriteFile(p.Bin, []byte("#!/bin/sh\n"), 0o755)
	os.MkdirAll(p.MarkerDir, 0o755)
	os.WriteFile(filepath.Join(p.MarkerDir, markerFile), []byte(`{"version":"vOLD"}`), 0o644)
	os.MkdirAll(filepath.Dir(p.InitScript), 0o755)
	os.WriteFile(p.InitScript, []byte("#!/bin/sh\n# старый\n"), 0o755)

	big := fixtureArchiveBig(t)
	rm := &runMock{}
	res, err := Install(context.Background(), InstallOptions{
		Paths: p,
		Asset: ReleaseAsset{Name: "sniq-vTEST-linux-test.tar.gz", URL: "http://fixture/sniq.tar.gz", Size: int64(len(big))},
		Token: "ignored-on-update",
		Fetch: func(ctx context.Context, url, dest string) (int64, error) {
			return int64(len(big)), os.WriteFile(dest, big, 0o644)
		},
		Run: rm.run,
	})
	if err != nil {
		t.Fatalf("update: %v\n%s", err, res.Log)
	}
	if res.ConfWritten || !res.Restarted {
		t.Fatalf("res: %+v", res)
	}
	conf, _ := os.ReadFile(p.Conf)
	if !strings.Contains(string(conf), "9090") || strings.Contains(string(conf), "ignored-on-update") {
		t.Fatalf("конфиг юзера перетёрт: %s", conf)
	}
	script, _ := os.ReadFile(p.InitScript)
	if strings.Contains(string(script), "старый") {
		t.Fatalf("init-скрипт не обновился: %s", script)
	}
	// был вызван стоп перед подменой
	sawStop := false
	for _, c := range rm.calls {
		if strings.HasSuffix(c, " stop") {
			sawStop = true
		}
	}
	if !sawStop {
		t.Fatalf("не остановлен перед подменой: %v", rm.calls)
	}
}

func TestUninstallFull(t *testing.T) {
	root := t.TempDir()
	p := testPaths(root)
	os.MkdirAll(p.ConfDir, 0o755)
	os.WriteFile(p.Conf, []byte("{}"), 0o644)
	os.MkdirAll(filepath.Dir(p.Bin), 0o755)
	os.WriteFile(p.Bin, []byte("x"), 0o755)
	os.MkdirAll(filepath.Dir(p.InitScript), 0o755)
	os.WriteFile(p.InitScript, []byte("#!/bin/sh\n"), 0o755)
	os.WriteFile(p.InitDisabled, []byte("#!/bin/sh\n"), 0o755)
	os.MkdirAll(p.MarkerDir, 0o755)
	os.WriteFile(filepath.Join(p.MarkerDir, markerFile), []byte(`{"version":"vTEST"}`), 0o644)

	rm := &runMock{}
	if err := Uninstall(p, rm.run); err != nil {
		t.Fatalf("uninstall: %v", err)
	}
	for _, path := range []string{p.Bin, p.ConfDir, p.InitScript, p.InitDisabled, p.MarkerDir} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("остался %s", path)
		}
	}
	if ManagedByMawg(p) || Installed(p) {
		t.Fatal("детект после удаления")
	}

	// без маркера - отказ (чужая установка)
	os.WriteFile(p.Bin, []byte("x"), 0o755)
	if err := Uninstall(p, rm.run); err == nil {
		t.Fatal("чужую установку удалять нельзя")
	}
}

func TestUnpackArchiveRejects(t *testing.T) {
	if _, err := unpackArchive([]byte("не gzip")); err == nil {
		t.Fatal("мусор должен отвергаться")
	}
	// архив без бинаря
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	tw.WriteHeader(&tar.Header{Name: "d/LICENSE", Size: 3})
	tw.Write([]byte("gpl"))
	tw.Close()
	gz.Close()
	if _, err := unpackArchive(buf.Bytes()); err == nil {
		t.Fatal("архив без бинаря должен отвергаться")
	}
}

func TestWriteToken(t *testing.T) {
	root := t.TempDir()
	p := testPaths(root)
	os.MkdirAll(p.ConfDir, 0o755)
	os.WriteFile(p.Conf, []byte("{\n  \"listen\": \"127.0.0.1:8096\"\n}\n"), 0o644)
	os.MkdirAll(filepath.Dir(p.InitScript), 0o755)
	os.WriteFile(p.InitScript, []byte("#!/bin/sh\n"), 0o755)
	rm := &runMock{}
	if err := WriteToken(p, "newtok", rm.run); err != nil {
		t.Fatal(err)
	}
	conf, _ := os.ReadFile(p.Conf)
	if !strings.Contains(string(conf), "newtok") || !strings.Contains(string(conf), "8096") {
		t.Fatalf("токен не вписан: %s", conf)
	}
	sawRestart := false
	for _, c := range rm.calls {
		if strings.HasSuffix(c, " restart") {
			sawRestart = true
		}
	}
	if !sawRestart {
		t.Fatal("после записи токена демон должен перезапуститься")
	}
}
