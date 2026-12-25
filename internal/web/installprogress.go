package web

// Реестр хода установок: установщики рапортуют скачанные байты, панель
// опрашивает по токену из payload - пользователь видит объём, процент
// и скорость вместо беззвучного спиннера. Запись одноразовая: живёт от
// старта установки до её завершения.

import (
	"context"
	"fmt"
	"net/http"
	"sync"
)

type progressState struct {
	done  int64
	total int64
}

type installProgress struct {
	mu    sync.Mutex
	items map[string]*progressState
}

func newInstallProgress() *installProgress {
	return &installProgress{items: map[string]*progressState{}}
}

func (p *installProgress) start(id string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.items[id] = &progressState{}
}

func (p *installProgress) update(id string, done, total int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if st, ok := p.items[id]; ok {
		st.done, st.total = done, total
	}
}

func (p *installProgress) finish(id string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.items, id)
}

func (p *installProgress) get(id string) (done, total int64, active bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	st, ok := p.items[id]
	if !ok {
		return 0, 0, false
	}
	return st.done, st.total, true
}

// ctxProgressToken - токен прогресса в контексте запроса установки:
// postSystemInstall кладёт, установщики достают через progressFromCtx
type ctxProgressToken struct{}

// progressFromCtx - колбэк хода скачивания для установщиков; без токена
// в контекте - заглушка (прогресс не ведётся)
func (s *Server) progressFromCtx(ctx context.Context) func(done, total int64) {
	token, _ := ctx.Value(ctxProgressToken{}).(string)
	if token == "" {
		return func(int64, int64) {}
	}
	return func(done, total int64) {
		s.installProgress.update(token, done, total)
	}
}

func (s *Server) getInstallProgress(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	if id == "" {
		writeErr(w, fmt.Errorf("не указан id установки"))
		return
	}
	done, total, active := s.installProgress.get(id)
	if !active {
		writeJSON(w, http.StatusOK, map[string]any{"active": false})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"active": true, "done": done, "total": total})
}
