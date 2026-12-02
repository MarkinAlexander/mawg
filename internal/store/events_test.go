package store

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// tmpfs-журналы (уникальные на инстанс) - перед тестом чистить все
func cleanTmpJournal(t *testing.T) {
	t.Helper()
	matches, _ := filepath.Glob(filepath.Join(os.TempDir(), "mawg-events*"))
	for _, f := range matches {
		if err := os.Remove(f); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
}

func TestEventsPersistAcrossReopen(t *testing.T) {
	cleanTmpJournal(t)
	base := t.TempDir()
	st, err := Open(base)
	if err != nil {
		t.Fatal(err)
	}
	st.LogEvent("p", "test", "первое")
	st.LogEvent("p", "test", "второе")

	st2, err := Open(base)
	if err != nil {
		t.Fatal(err)
	}
	evs := st2.Events()
	if len(evs) != 2 {
		t.Fatalf("хочу 2 события после переоткрытия, есть %d", len(evs))
	}
	if evs[0].Message != "первое" || evs[1].Message != "второе" {
		t.Fatalf("порядок потерян: %q, %q", evs[0].Message, evs[1].Message)
	}
}

// журнал, раздутый старым багом ротации (rename EXDEV - файл рос без
// предела): при старте обрезается до хвоста, память возвращается сразу,
// панель сохраняет последние события
func TestJournalSelfHealsFatFileOnOpen(t *testing.T) {
	cleanTmpJournal(t)
	base := t.TempDir()
	st, err := Open(base)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(st.eventsTmpPath(), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 70; i++ { // 70 * ~4.1КБ > 256КБ - как плодил баг
		line, _ := json.Marshal(Event{Time: time.Now(), Pool: "p", Kind: "test", Message: strings.Repeat("х", 4096)})
		f.Write(append(line, '\n'))
	}
	f.Close()
	if fi, _ := os.Stat(st.eventsTmpPath()); fi.Size() < eventsMaxBytes {
		t.Fatalf("фикстура не раздута: %d байт", fi.Size())
	}

	st2, err := Open(base)
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(st2.eventsTmpPath())
	if err != nil {
		t.Fatal(err)
	}
	if fi.Size() >= eventsMaxBytes {
		t.Fatalf("раздутый журнал не обрезан при старте: %d байт", fi.Size())
	}
	if n := len(st2.Events()); n == 0 {
		t.Fatal("хвост событий потерян после обрезки")
	}
}

func TestEventsRotationAndTailLoad(t *testing.T) {
	cleanTmpJournal(t)
	base := t.TempDir()
	st, err := Open(base)
	if err != nil {
		t.Fatal(err)
	}
	big := strings.Repeat("х", 4096)
	for i := 0; i < 70; i++ { // 70 * ~4.1КБ > 256КБ - должен сработать ротейт
		st.LogEvent("p", "test", big)
	}
	// .old - РЯДОМ в tmpfs: прежняя цель base/events.json.old жила на
	// другом устройстве, rename падал EXDEV и журнал рос вечно (на ПК
	// том один, тест старой цели проходил - прод ловил только роутер)
	if _, err := os.Stat(st.eventsTmpPath() + ".old"); err != nil {
		t.Fatalf("ротация не сработала: %v", err)
	}
	if fi, err := os.Stat(st.eventsTmpPath()); err == nil && fi.Size() >= eventsMaxBytes {
		t.Fatalf("после ротации текущий файл не уменьшился: %d байт", fi.Size())
	}
	// флешку базового каталога журнал не трогает
	if _, err := os.Stat(filepath.Join(base, "events.json.old")); !os.IsNotExist(err) {
		t.Fatalf("журнал ротируется на флешку базового каталога: %v", err)
	}
	st2, err := Open(base)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(st2.Events()); n == 0 {
		t.Fatal("после ротации хвост журнала не поднялся")
	}
}
