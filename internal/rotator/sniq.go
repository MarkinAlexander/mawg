package rotator

// Поллер sniq (126-док, этап 4): раз в 30с дельта дампа таблицы «имя ->
// адрес», локальный матчинг против доменных правил групп, age-out и дрейф-синк
// managed subnet-правил через каскад. Здесь же надзор демоном: healthz болен
// несколько тиков подряд при включённой интеграции - рестарт init-скриптом с
// бюджетом в час (как healMagitrickle; автозапуск роутера - сам init-скрипт,
// mawg выключен - sniq живёт своей жизнью).

import (
	"context"
	"sync"
	"time"

	"mawg/internal/cascade"
	"mawg/internal/magitrickle"
	"mawg/internal/sniq"
	"mawg/internal/store"
)

const (
	sniqInterval    = 30 * time.Second
	sniqSickTicks   = 3 // тиков подряд без healthz до рестарта надзора
	sniqRestartCap  = 6 // рестартов за скользящий час
	sniqRestartHour = time.Hour
	// sniqSyncMinInterval - фактические записи в MT не чаще: новые адреса
	// сыплются постоянно, а каждый PUT пересобирает цепочки группы в форке
	// (шум в iptables на ровном месте). Изменившееся состояние ждёт следующего
	// тика за окном; демонтаж окна не ждёт.
	sniqSyncMinInterval = 2 * time.Minute
)

type sniqWorker struct {
	store *store.Store
	mt    *magitrickle.Client
	casc  *cascade.Manager

	// Restart/BinPresent подключает установщик (sniqinstall): без него надзор
	// выключен - поллер лишь отмечает болезнь в статусе
	Restart    func(ctx context.Context) error
	BinPresent func() bool

	mu         sync.Mutex
	client     *sniq.Client
	learned    *sniq.Learned
	seq        uint64
	epoch      uint32
	haveCursor bool
	fails      int
	restarts   []time.Time
	lastErr    string
	lastOK     time.Time
	enabled    bool
	// teardownDone - демонтаж managed-правил после выключения сделан
	teardownDone bool
	// skippedSeen - regex-правила вне stdlib уже помечены в журнал
	skippedSeen map[string]bool
	// антиспам-окно записи: что последний раз ушло в MT и когда
	lastSynced map[string][]string
	lastSyncAt time.Time
	// now подменяется в тестах
	now func() time.Time
}

func newSniqWorker(st *store.Store, mt *magitrickle.Client, casc *cascade.Manager) *sniqWorker {
	w := &sniqWorker{
		store:       st,
		mt:          mt,
		casc:        casc,
		learned:     sniq.NewLearned(),
		skippedSeen: map[string]bool{},
		now:         time.Now,
	}
	enabled, url, token := st.SniqSettings()
	w.enabled = enabled
	w.client = sniq.New(url, token)
	return w
}

func (w *sniqWorker) loop(ctx context.Context) {
	t := time.NewTicker(sniqInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			w.tick(ctx)
		}
	}
}

// Status - снимок для карточки «Система».
type SniqStatus struct {
	Enabled   bool           `json:"enabled"`
	Healthy   bool           `json:"healthy"`
	LastError string         `json:"lastError,omitempty"`
	LastOK    string         `json:"lastOk,omitempty"`
	Groups    map[string]int `json:"groups"`
	Total     int            `json:"total"`
}

func (w *sniqWorker) status() SniqStatus {
	w.mu.Lock()
	defer w.mu.Unlock()
	st := SniqStatus{
		Enabled:   w.enabled,
		Healthy:   w.fails == 0 && !w.lastOK.IsZero(),
		LastError: w.lastErr,
		Groups:    w.learned.Counts(),
		Total:     w.learned.Total(),
	}
	if !w.lastOK.IsZero() {
		st.LastOK = w.now().Sub(w.lastOK).Truncate(time.Second).String()
	}
	return st
}

func (w *sniqWorker) tick(ctx context.Context) {
	enabled, url, token := w.store.SniqSettings()
	w.mu.Lock()
	if url != w.client.BaseURL || token != w.client.Token {
		// адрес/токен сменились - курсор и выученное недействительны
		w.client = sniq.New(url, token)
		w.haveCursor = false
		w.learned.Reset()
	}
	enabledToggled := enabled != w.enabled
	if enabledToggled {
		w.enabled = enabled
		w.teardownDone = false
	}
	client := w.client
	// выключена (или mawg перезапущен уже выключенным) - дотянуть демонтаж
	// managed-правил: флаг взводится только успешной зачисткой
	needTeardown := !enabled && !w.teardownDone
	w.mu.Unlock()
	if needTeardown {
		w.teardown()
	}

	if !client.Healthz(ctx) {
		w.mu.Lock()
		w.fails++
		fails := w.fails
		w.lastErr = "демон не отвечает"
		w.mu.Unlock()
		w.supervise(ctx, fails)
		return
	}
	w.mu.Lock()
	w.fails = 0
	w.lastErr = ""
	w.lastOK = w.now()
	w.mu.Unlock()
	if !enabled {
		return
	}
	w.poll(ctx)
}

// supervise - рестарт больного демона: только при включённой интеграции
// (пользовательский «стоп» из карточки не воюем), установленном бинаре и
// в рамках бюджета; иначе просто ждём.
func (w *sniqWorker) supervise(ctx context.Context, fails int) {
	if fails < sniqSickTicks || !w.enabled {
		return
	}
	if w.Restart == nil || w.BinPresent == nil || !w.BinPresent() {
		return
	}
	w.mu.Lock()
	now := w.now()
	keep := w.restarts[:0]
	for _, t := range w.restarts {
		if now.Sub(t) < sniqRestartHour {
			keep = append(keep, t)
		}
	}
	w.restarts = keep
	if len(w.restarts) >= sniqRestartCap {
		w.mu.Unlock()
		return
	}
	w.restarts = append(w.restarts, now)
	w.mu.Unlock()
	if err := w.Restart(ctx); err != nil {
		w.store.LogEvent("sniq", "supervise", "рестарт не удался: "+err.Error())
		return
	}
	w.store.LogEvent("sniq", "supervise", "демон не отвечал, перезапущен надзором mawg")
}

func (w *sniqWorker) poll(ctx context.Context) {
	w.mu.Lock()
	client, seq, epoch, haveCursor := w.client, w.seq, w.epoch, w.haveCursor
	w.mu.Unlock()

	dump, err := client.Dump(ctx, seq, epoch)
	if err != nil {
		w.mu.Lock()
		w.lastErr = err.Error()
		w.mu.Unlock()
		return
	}
	// MT лежит - выучим на следующем тике: правила нужны для матчинга
	groups, err := w.mt.GroupsWithRules(ctx)
	if err != nil {
		return
	}
	type target struct {
		id      string
		matcher *sniq.Matcher
	}
	var targets []target
	matchers := make(map[string]*sniq.Matcher, len(groups))
	for _, g := range groups {
		if cascade.SniqSkipGroup(g.Name) {
			continue
		}
		m := sniq.BuildMatcher(g.Rules)
		if m.Empty() {
			w.noteSkipped(g.Name, m.Skipped)
			continue
		}
		targets = append(targets, target{id: g.ID, matcher: m})
		matchers[g.ID] = m
	}
	w.mu.Lock()
	if dump.Full || !haveCursor {
		w.learned.Reset()
	}
	for _, e := range dump.Entries {
		for _, t := range targets {
			if t.matcher.Match(e.Name) {
				w.learned.Observe(t.id, e.CIDR, e.Name, e.LastSeen)
			}
		}
	}
	// ревалидация против живых правил (кейс 09.12: выключенное правило
	// оставляло адреса в группе до суток - имя не сверялось ни с чем);
	// до Expire: снятое ревалидацией не должно переживать age-out
	w.learned.Revalidate(matchers)
	w.seq, w.epoch, w.haveCursor = dump.Seq, dump.Epoch, true
	w.mu.Unlock()

	w.learned.Expire()
	w.syncLearned(ctx, w.learned.Snapshot())
}

// syncLearned - окно антиспама: пишем только изменившееся и не чаще
// sniqSyncMinInterval; разошедшееся состояние догонит следующий тик.
func (w *sniqWorker) syncLearned(ctx context.Context, snap map[string][]string) {
	w.mu.Lock()
	if sniqSnapEqual(snap, w.lastSynced) {
		w.mu.Unlock()
		return
	}
	if !w.lastSyncAt.IsZero() && w.now().Sub(w.lastSyncAt) < sniqSyncMinInterval {
		w.mu.Unlock()
		return
	}
	w.mu.Unlock()
	if _, err := w.casc.SyncSniqRules(ctx, snap); err != nil {
		return // следующий тик повторит: состояние всё ещё разошлось
	}
	w.mu.Lock()
	w.lastSynced = snap
	w.lastSyncAt = w.now()
	w.mu.Unlock()
}

// sniqSnapEqual - сравнение сортированных снапшотов (Learned.Snapshot
// отдаёт сортированные списки, поэтому достаточно поэлементно).
func sniqSnapEqual(a, b map[string][]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, va := range a {
		vb, ok := b[k]
		if !ok || len(va) != len(vb) {
			return false
		}
		for i := range va {
			if va[i] != vb[i] {
				return false
			}
		}
	}
	return true
}

// noteSkipped - regex-правило синтаксисом .NET (regexp2 у форка), которое
// stdlib не взял: в выученном не участвует, пользователь должен знать.
func (w *sniqWorker) noteSkipped(group string, skipped []string) {
	if len(skipped) == 0 {
		return
	}
	w.mu.Lock()
	var fresh []string
	for _, s := range skipped {
		if !w.skippedSeen[s] {
			w.skippedSeen[s] = true
			fresh = append(fresh, s)
		}
	}
	w.mu.Unlock()
	for _, s := range fresh {
		w.store.LogEvent("sniq", "sync", "regex-правило вне stdlib Go, в выученном не участвует ("+group+"): "+s)
	}
}

// teardown - снять все managed-правила (выключение интеграции, удаление,
// старт mawg при выключенной интеграции). Сбой (MT лежит) молча
// повторяется следующим тиком: событие об успешной зачистке напишет сам
// синк, а неудача каждые 30с журнал бы просто заспамила.
func (w *sniqWorker) teardown() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := w.casc.SyncSniqRules(ctx, nil); err != nil {
		return
	}
	w.mu.Lock()
	w.teardownDone = true
	w.learned.Reset()
	w.lastSynced = nil
	w.mu.Unlock()
}
