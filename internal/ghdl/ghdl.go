package ghdl

// Скачивание релизов с GitHub для установщиков mawg: таймауты против
// вечно висящего спиннера (у http.DefaultClient их нет) и счётчик
// прогресса для панели - объём берётся из Content-Length, скорость
// считает UI.

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"
)

// Progress - колбэк хода скачивания: сколько скачано и сколько всего
// (total = 0, если сервер не дал Content-Length).
type Progress func(done, total int64)

// client: шапка ответа 30с (замерший сервер не держит установку), вся
// загрузка - 15 мин (медленный канал до GitHub - норма, ~90 МБ ядра
// должны успевать и на худших маршрутах).
var client = func() *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.ResponseHeaderTimeout = 30 * time.Second
	return &http.Client{Timeout: 15 * time.Minute, Transport: tr}
}()

// progressReader считает байты и дергает onProgress не чаще раза в
// 300мс (финальный вызов гарантирован после io.Copy).
type progressReader struct {
	r      io.Reader
	on     Progress
	done   int64
	total  int64
	lastAt time.Time
}

func (p *progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	p.done += int64(n)
	if p.on != nil && (time.Since(p.lastAt) >= 300*time.Millisecond || err != nil) {
		p.lastAt = time.Now()
		p.on(p.done, p.total)
	}
	return n, err
}

// FetchTo качает url в файл dest и возвращает байты. onProgress опционален.
func FetchTo(ctx context.Context, url, dest string, on Progress) (int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, fmt.Errorf("роутер не смог скачать %s: %v", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("github ответил %d на %s", resp.StatusCode, url)
	}
	f, err := os.Create(dest)
	if err != nil {
		return 0, err
	}
	// размер неизвестен (Content-Length <= 0) - прогресс бессмысленен
	var pr io.Reader = resp.Body
	if total := resp.ContentLength; total > 0 && on != nil {
		pr = &progressReader{r: resp.Body, on: on, total: total}
	}
	n, err := io.Copy(f, pr)
	if total := resp.ContentLength; total > 0 && on != nil {
		on(n, total) // финальный
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(dest)
		return 0, err
	}
	return n, nil
}
