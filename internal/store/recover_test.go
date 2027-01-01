package store

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// testTarGz - tar.gz с записями имя->содержимое, как их пишет BackupFull
func testTarGz(t *testing.T, entries map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, content := range entries {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(content))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// globOne - ровно один файл под маской, иначе тест валится
func globOne(t *testing.T, dir, pattern string) string {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(dir, pattern))
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 1 {
		t.Fatalf("%s в %s: ждал один файл, есть %v", pattern, dir, matches)
	}
	return matches[0]
}

// lastRecover - текст последнего события самолечения
func lastRecover(t *testing.T, st *Store) string {
	t.Helper()
	for _, ev := range st.Events() {
		if ev.Kind == "recover" {
			return ev.Message
		}
	}
	t.Fatal("событие recover не найдено")
	return ""
}

// живой кейс 31.12: сбой питания обнулил state.json до 0 байт - Open
// обязан поднять панель на дефолтах, а не падать в цикле рестартов
func TestRecoverStateDefaultsOnEmpty(t *testing.T) {
	cleanTmpJournal(t)
	base := t.TempDir()
	if err := os.WriteFile(filepath.Join(base, "state.json"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := Open(base)
	if err != nil {
		t.Fatal(err)
	}
	if st.state.Pools == nil {
		t.Fatal("карта Pools не досоздана")
	}
	// дефолты на диск не пишем: файл отрастёт первым же сохранением
	if _, err := os.Stat(filepath.Join(base, "state.json")); !os.IsNotExist(err) {
		t.Fatalf("state.json не должен был вернуться на диск: %v", err)
	}
	if globOne(t, base, "state.json.corrupt-*") == "" {
		t.Fatal("битая копия не уведена aside")
	}
	if msg := lastRecover(t, st); !strings.Contains(msg, "восстановлено на дефолтах") {
		t.Fatalf("источник не назван в событии: %s", msg)
	}
}

// битый config.json + полный бэкап: реестр пулов возвращается из архива
// и сразу пишется на диск - следующий старт лечением не занимается
func TestRecoverConfigFromFullBackup(t *testing.T) {
	cleanTmpJournal(t)
	base := t.TempDir()
	good := `{"settings":{"webPort":8091},"pools":[{"name":"main"}]}`
	if err := os.WriteFile(filepath.Join(base, "config.json"), []byte(`{"settings":{"webPort":8091`), 0o600); err != nil {
		t.Fatal(err)
	}
	arc := testTarGz(t, map[string]string{"mawg/config.json": good})
	if err := os.MkdirAll(filepath.Join(base, "backups"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "backups", "mawg-full-20261231-203555.tar.gz"), arc, 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := Open(base)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.root.Pools) != 1 || st.root.Pools[0].Name != "main" {
		t.Fatalf("пулы не восстановлены из архива: %+v", st.root.Pools)
	}
	data, err := os.ReadFile(filepath.Join(base, "config.json"))
	if err != nil || string(data) != good {
		t.Fatalf("восстановленный config.json не лёг на диск: %v %q", err, data)
	}
	if globOne(t, base, "config.json.corrupt-*") == "" {
		t.Fatal("битая копия не уведена aside")
	}
	if msg := lastRecover(t, st); !strings.Contains(msg, "mawg-full-20261231-203555") {
		t.Fatalf("источник не назван в событии: %s", msg)
	}
}

// уцелевший tmp свежее архива: запись делает rename последним, tmp -
// не долетевшая до места самая свежая копия
func TestRecoverTmpWinsOverArchive(t *testing.T) {
	cleanTmpJournal(t)
	base := t.TempDir()
	if err := os.WriteFile(filepath.Join(base, "state.json"), []byte(`{"pools":`), 0o600); err != nil {
		t.Fatal(err)
	}
	fresh := `{"pools":{"main":{"mode":"down","activeFile":"c2.conf"}}}`
	if err := os.WriteFile(filepath.Join(base, "state.json.tmp"), []byte(fresh), 0o600); err != nil {
		t.Fatal(err)
	}
	older := `{"pools":{"main":{"mode":"up","activeFile":"c1.conf"}}}`
	arc := testTarGz(t, map[string]string{"mawg/state.json": older})
	if err := os.MkdirAll(filepath.Join(base, "backups"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "backups", "mawg-full-20261231-203555.tar.gz"), arc, 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := Open(base)
	if err != nil {
		t.Fatal(err)
	}
	ps := st.state.Pools["main"]
	if ps == nil || ps.Mode != "down" || ps.ActiveFile != "c2.conf" {
		t.Fatalf("восстановлен не tmp, а что-то другое: %+v", ps)
	}
	data, err := os.ReadFile(filepath.Join(base, "state.json"))
	if err != nil || string(data) != fresh {
		t.Fatalf("tmp-копия не легла на диск: %v %q", err, data)
	}
}

// обрыв посреди файла не должен протекать полями: разворачивать битые
// данные прямо в цель нельзя - «пусто = дефолт» после этого уже не
// дефолт (webPort 9999 из огрызка не переживает загрузку)
func TestRecoverNoPartialLeak(t *testing.T) {
	base := t.TempDir()
	if err := os.WriteFile(filepath.Join(base, "config.json"), []byte(`{"settings":{"webPort":9999`), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := Open(base)
	if err != nil {
		t.Fatal(err)
	}
	if st.root.Settings.WebPort != 8090 {
		t.Fatalf("огрызок webPort протек: %d", st.root.Settings.WebPort)
	}
	if len(st.root.Pools) != 0 {
		t.Fatalf("огрызок пулов протек: %+v", st.root.Pools)
	}
}

// здоровая база: никаких aside-файлов и событий самолечения
func TestRecoverHealthyUntouched(t *testing.T) {
	base := t.TempDir()
	if err := os.WriteFile(filepath.Join(base, "config.json"), []byte(`{"settings":{"webPort":8091}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := Open(base)
	if err != nil {
		t.Fatal(err)
	}
	if st.root.Settings.WebPort != 8091 {
		t.Fatalf("настройки не прочитаны: %d", st.root.Settings.WebPort)
	}
	matches, _ := filepath.Glob(filepath.Join(base, "*.corrupt-*"))
	if len(matches) != 0 {
		t.Fatalf("здоровая база, а aside есть: %v", matches)
	}
	for _, ev := range st.Events() {
		if ev.Kind == "recover" {
			t.Fatalf("здоровая база, а событие самолечения есть: %+v", ev)
		}
	}
}

// расхождение типов (дрейф схемы при обновлении) самолечением не
// маскируется: честной ошибкой наверх, как до него; aside не уводится
func TestRecoverTypeMismatchStillFails(t *testing.T) {
	base := t.TempDir()
	if err := os.WriteFile(filepath.Join(base, "config.json"), []byte(`{"settings":{"webPort":"строка"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Open(base)
	if err == nil {
		t.Fatal("ошибка типов обязана валить Open")
	}
	if !strings.Contains(err.Error(), "json") {
		t.Fatalf("ожидали ошибку json-типов, получили: %v", err)
	}
	matches, _ := filepath.Glob(filepath.Join(base, "*.corrupt-*"))
	if len(matches) != 0 {
		t.Fatalf("файл цел, а aside есть: %v", matches)
	}
}
