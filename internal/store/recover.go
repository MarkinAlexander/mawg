package store

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"time"
)

// loadRecovered - чтение файла базы с самолечением: json, битый после
// сбоя питания (пустой или оборванный на середине записи), не роняет
// Open - движок и панель нужны даже на побитой базе. Проба идёт в any,
// а не в v: частичный разбор не подмусоривает поля (семантика
// «пусто = дефолт» ломается, если в цель успеют лечь огрызки значений).
// Ошибки диска и расхождения типов (дрейф схемы при обновлении) не
// лечим - самолечение про сбой питания, а не про маскировку бага.
func (s *Store) loadRecovered(path string, v any) error {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var probe any
	if json.Unmarshal(data, &probe) == nil {
		// синтаксис цел: несовпадение типов с v - честной ошибкой наверх
		return json.Unmarshal(data, v)
	}
	return s.recoverCorrupt(path, v)
}

type recoverSource struct {
	label string
	data  []byte
}

// recoverCorrupt - замена битого файла: копия уводится aside, источник
// ищется от самого свежего к старому, никого - дефолты (v не трогаем,
// как при отсутствующем файле). Кандидат разворачивается в копию v -
// битой копии-кандидата и дрейфнувшей схемы в старом архиве даём
// откатиться на источник постарее, не подмусорив цель. Принятое пишется
// на диск, чтобы следующий старт не лечился заново.
func (s *Store) recoverCorrupt(path string, v any) error {
	entry := filepath.Base(path)
	// best-effort: на read-only ФС aside не выйдет, лечение в памяти
	// всё равно нужнее падения всей панели
	aside := path + ".corrupt-" + time.Now().Format("20060102-150405")
	_ = os.Rename(path, aside)
	for _, src := range s.recoverSources(path, entry) {
		fresh := reflect.New(reflect.ValueOf(v).Elem().Type()).Interface()
		if json.Unmarshal(src.data, fresh) != nil {
			continue
		}
		reflect.ValueOf(v).Elem().Set(reflect.ValueOf(fresh).Elem())
		_ = writeAtomically(path, src.data)
		s.recoverLog = append(s.recoverLog, fmt.Sprintf("%s: битый json, восстановлено из %s, битая копия: %s", entry, src.label, filepath.Base(aside)))
		return nil
	}
	if entry == "config.json" {
		// без источника дефолты теряют реестр пулов; сами конфиги в
		// pools/ не убиваемы - путь обратно вручную или полным бэкапом
		s.recoverLog = append(s.recoverLog, fmt.Sprintf("%s: битый json, восстановлено на дефолтах; конфиги пулов в pools целы - перевведите их или подтяните полный бэкап на вкладке Резервные копии; битая копия: %s", entry, filepath.Base(aside)))
		return nil
	}
	s.recoverLog = append(s.recoverLog, fmt.Sprintf("%s: битый json, восстановлено на дефолтах, битая копия: %s", entry, filepath.Base(aside)))
	return nil
}

func (s *Store) recoverSources(path, entry string) []recoverSource {
	var out []recoverSource
	// запись идёт tmp-then-rename и tmp всегда пишется целиком: уцелевший
	// tmp - это не долетевшая до rename самая свежая копия, новее бэкапов
	if raw, err := os.ReadFile(path + ".tmp"); err == nil {
		out = append(out, recoverSource{label: entry + ".tmp", data: raw})
	}
	for _, arc := range s.fullBackupArchives() {
		// архив сам мог не пережить сбой - битый пропускаем, старее жив
		if raw, err := readTarEntry(arc, "mawg/"+entry); err == nil {
			out = append(out, recoverSource{label: "бэкапа " + filepath.Base(arc), data: raw})
		}
	}
	return out
}

// fullBackupArchives - полные бэкапы от свежего к старому: свежее =
// лексически больше (метка времени в имени сортируется сама).
func (s *Store) fullBackupArchives() []string {
	entries, err := os.ReadDir(s.backupDir())
	if err != nil {
		return nil
	}
	var files []string
	for _, e := range entries {
		n := e.Name()
		if strings.HasPrefix(n, "mawg-full-") && strings.HasSuffix(n, ".tar.gz") {
			files = append(files, n)
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(files)))
	for i, n := range files {
		files[i] = filepath.Join(s.backupDir(), n)
	}
	return files
}

// readTarEntry - один файл из tar.gz полного бэкапа (архивы пишет сам
// mawg через archive/tar, системный tar на роутере не нужен). Имя ищем
// точное - список приходит из наших пяти файлов базы, обхода путей нет.
func readTarEntry(archive, name string) ([]byte, error) {
	f, err := os.Open(archive)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err != nil {
			return nil, err // io.EOF = записи нет
		}
		if hdr.Typeflag != tar.TypeReg || filepath.ToSlash(filepath.Clean(hdr.Name)) != name {
			continue
		}
		return io.ReadAll(tr)
	}
}
