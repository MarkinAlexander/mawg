package store

import (
	"bytes"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	eventsMemCap   = 500       // сколько событий живёт в памяти
	eventsMaxBytes = 256 << 10 // ротация дискового журнала при превышении
)

// Журнал живёт в tmpfs (слово владельца 2026-10-17: флешку не
// изнашивать - журнал некритичен, теряется только при ребуте роутера,
// рестарт mawg переживает). Легаси-файлы на флеше (base/events.json
// и .old) читаются при старте один раз (апгрейд) и больше не пишутся.
// Суффикс от базового каталога: параллельные инстансы (и параллельные
// же тест-бинари go test) не должны смешивать события в один файл.
func (s *Store) eventsTmpPath() string {
	h := fnv.New64a()
	h.Write([]byte(s.base))
	return filepath.Join(os.TempDir(), fmt.Sprintf("mawg-events-%x.jsonl", h.Sum64()))
}

func (s *Store) eventsPath() string    { return filepath.Join(s.base, "events.json") }
func (s *Store) eventsOldPath() string { return s.eventsPath() + ".old" }

func (s *Store) LogEvent(pool, kind, message string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ev := Event{Time: time.Now(), Pool: pool, Kind: kind, Message: message}
	s.log = append(s.log, ev)
	if len(s.log) > eventsMemCap {
		s.log = s.log[len(s.log)-eventsMemCap:]
	}
	s.appendEventLocked(ev)
}

// appendEventLocked пишет событие в дисковый журнал (JSONL, append).
// События больше не умирают при рестарте mawg: при старте хвост читается
// обратно (loadEvents). Ошибки диска игнорируются - журнал не должен
// ронять работу; при переполнении файл ротируется в .old (одна копия
// истории, старшая теряется).
func (s *Store) appendEventLocked(ev Event) {
	path := s.eventsTmpPath()
	// ротация - в .old РЯДОМ, в том же tmpfs: прежняя цель
	// base/events.json.old жила на другом устройстве, rename падал
	// EXDEV (на ПК том один - тесты зелёные), журнал рос вечно -
	// 18МБ RAM на прод-Кинетике (02.12); флешку журнал не трогает
	// (слово владельца 2026-10-17)
	if st, err := os.Stat(path); err == nil && st.Size() >= eventsMaxBytes {
		_ = os.Rename(path, path+".old")
	}
	line, err := json.Marshal(ev)
	if err != nil {
		return
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	f.Write(append(line, '\n'))
}

// readTailBytes - последние максимум limit байт файла, выровненные до
// границы строки: хвост начинается с целой JSONL-записи.
func readTailBytes(path string, limit int64) []byte {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil
	}
	skip := st.Size() - limit
	if skip < 0 {
		skip = 0
	}
	if _, err := f.Seek(skip, io.SeekStart); err != nil {
		return nil
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return nil
	}
	if skip == 0 {
		return data
	}
	if i := bytes.IndexByte(data, '\n'); i >= 0 && i < len(data)-1 {
		return data[i+1:]
	}
	return nil // обрезка попала в единственную строку - целого хвоста нет
}

// healJournal - самопочинка раздутого журнала при старте (баг ротации
// 02.12: rename через устройства молча падал EXDEV, файл в tmpfs рос
// вечно - 18МБ RAM на прод-Кинетике): файл больше потолка обрезается
// до хвоста - память возвращается сразу, панель теряет только старьё
// за пределами двух поколений журнала.
func (s *Store) healJournal(path string) {
	st, err := os.Stat(path)
	if err != nil || st.Size() < eventsMaxBytes {
		return
	}
	tmp := path + ".trim"
	if err := os.WriteFile(tmp, readTailBytes(path, eventsMaxBytes), 0o600); err != nil {
		return
	}
	_ = os.Rename(tmp, path)
}

func (s *Store) loadEvents() {
	var evs []Event
	var legacyRead []string
	// до чтения - самопочинка раздутых файлов (баг ротации EXDEV):
	// и текущий, и .old могли вырасти до мегабайт на старых версиях
	s.healJournal(s.eventsTmpPath())
	s.healJournal(s.eventsTmpPath() + ".old")
	// журнал до уникальных имён (фиксированный путь) - хвост подхватить
	// один раз и снять, чтобы не висел мёртвым грузом
	legacyTmp := filepath.Join(os.TempDir(), "mawg-events.jsonl")
	for _, path := range []string{s.eventsTmpPath() + ".old", s.eventsTmpPath(), legacyTmp, s.eventsOldPath(), s.eventsPath()} {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		if strings.HasPrefix(path, s.base) || path == legacyTmp {
			// легаси-файлы: после чтения снимаем (слово владельца
			// 2026-10-17: мёртвый груз после апгрейда не должен висеть)
			legacyRead = append(legacyRead, path)
		}
		for _, line := range strings.Split(string(data), "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			var ev Event
			if json.Unmarshal([]byte(line), &ev) == nil {
				evs = append(evs, ev)
			}
		}
	}
	if len(evs) > eventsMemCap {
		evs = evs[len(evs)-eventsMemCap:]
	}
	s.log = evs
	for _, path := range legacyRead {
		_ = os.Remove(path)
	}
}

func (s *Store) Events() []Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Event, len(s.log))
	copy(out, s.log)
	return out
}
