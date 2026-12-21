package rotator

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"mawg/internal/magitrickle"
	"mawg/internal/store"
)

// resetMTShadow - пакетная тень MagiTrickle глобальна для процесса: тесты
// монитора зовут RefreshShadow, и тень с их группами попадала в следующий
// тест (repairFromShadow подсовывал чужие группы в PUT). Возвращаем чистую
// тень предыдущим тестам.
func resetMTShadow(t *testing.T) {
	t.Helper()
	magitrickle.SetShadowStorage(nil, nil)
	t.Cleanup(func() { magitrickle.SetShadowStorage(nil, nil) })
}

// fakeMTDNS - DNS-прокси MT на 3553 для тестов монитора: отвечает на любой
// запрос, чтобы прежняя проверка (мёртвые листенеры 3553) не мешала новым.
func fakeMTDNS(t *testing.T) {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:3553")
	if err != nil {
		t.Skipf("порт 3553 занят: %v", err)
	}
	go func() {
		buf := make([]byte, 512)
		for {
			n, addr, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			// заголовок ответа + вопрос как в запросе
			resp := append([]byte{}, buf[:n]...)
			resp[2], resp[3] = 0x81, 0x80
			pc.WriteTo(resp, addr)
		}
	}()
	t.Cleanup(func() { pc.Close() })
}

// Прод 21.12: Кинетик перезагрузил файрвол и снёс все цепочки MT, а MT не
// смог их восстановить. API и DNS-прокси MT живы - старый монитор молчал,
// весь трафик групп шёл напрямую. Монитор обязан увидеть «цепочек в ядре
// нет при включённых группах» и перезапустить демона с записью в журнал.
func TestMonitorRestartsMTWhenRulesVanishedFromKernel(t *testing.T) {
	resetMTShadow(t)
	st, fb, cl := setup(t, store.FallbackDirect)
	e := newEngine(st.Store, fb, cl, "")
	groups := []magitrickle.Group{
		{ID: "a", Name: "ga", Enable: true},
		{ID: "b", Name: "gb", Enable: true},
		{ID: "c", Name: "gc", Enable: false},
	}
	mt := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"groups": groups})
	}))
	t.Cleanup(mt.Close)
	e.mt = magitrickle.New(mt.URL)
	fb.ShellFn = func(script string) (string, error) {
		if strings.Contains(script, "iptables -t mangle -S") {
			return "0\n", nil // файрвол перезагружен: цепочек нет
		}
		return "", nil
	}
	fakeMTDNS(t)
	hermeticDNS(t)
	e.Clock = func() time.Time { return time.Now() }
	// первый проход: MT признан живым
	e.monitorMagitrickle()
	// минуты хватало: due станет true
	e.Clock = func() time.Time { return time.Now().Add(2 * time.Minute) }
	e.monitorMagitrickle()
	if got := fb.MTRestarts(); got != 1 {
		t.Fatalf("рестартов MT %d, хочу 1: монитор не увидел пропажу правил", got)
	}
	var logged bool
	for _, ev := range st.Events() {
		if strings.Contains(ev.Message, "правил MagiTrickle в ядре нет") && strings.Contains(ev.Message, "перезапускаю демона") {
			logged = true
		}
	}
	if !logged {
		t.Fatalf("нет записи в журнале: %+v", st.Events())
	}
}

// hermeticDNS - LAN-резолвер всегда жив: тесты монитора не зависят от DNS
// машины (на стеновой VM ya.ru то отвечает, то нет - тест мигал).
func hermeticDNS(t *testing.T) {
	t.Helper()
	old := lanDNSLookup
	lanDNSLookup = func(context.Context, string) ([]net.IP, error) {
		return []net.IP{net.IPv4(77, 88, 55, 77)}, nil
	}
	t.Cleanup(func() { lanDNSLookup = old })
}

// Правила на месте, или платформа без shell, или iptables не отвечал -
// рестарта быть не должно: ложный рестарт рвёт DNS всей сети.
func TestMonitorKeepsMTWhenRulesFineOrUnknown(t *testing.T) {
	for _, tc := range []struct {
		name   string
		chains string
		err    error
	}{
		{"цепочек хватает", "2\n", nil},
		{"iptables не отвечал", "", errors.New("exit status 4")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetMTShadow(t)
			st, fb, cl := setup(t, store.FallbackDirect)
			e := newEngine(st.Store, fb, cl, "")
			mt := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				json.NewEncoder(w).Encode(map[string]any{"groups": []magitrickle.Group{{ID: "a", Name: "ga", Enable: true}, {ID: "b", Name: "gb", Enable: true}}})
			}))
			t.Cleanup(mt.Close)
			e.mt = magitrickle.New(mt.URL)
			fb.ShellFn = func(string) (string, error) { return tc.chains, tc.err }
			fakeMTDNS(t)
			hermeticDNS(t)
			e.Clock = func() time.Time { return time.Now() }
			e.monitorMagitrickle()
			e.Clock = func() time.Time { return time.Now().Add(2 * time.Minute) }
			e.monitorMagitrickle()
			if got := fb.MTRestarts(); got != 0 {
				t.Fatalf("лишний рестарт MT: %d", got)
			}
		})
	}
}

// Прод 21.12: DNS локалки стоял (реконнекты у всех устройств), а прокси MT
// на 3553 отвечал. LAN-проба безобидным именем ловит разрыв пути
// 53 -> 3553 и весь мёртвый DNS-путь, с записью в журнал.
func TestMonitorRestartsMTWhenLANDNSDead(t *testing.T) {
	resetMTShadow(t)
	st, fb, cl := setup(t, store.FallbackDirect)
	e := newEngine(st.Store, fb, cl, "")
	mt := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"groups": []magitrickle.Group{{ID: "a", Name: "ga", Enable: true}}})
	}))
	t.Cleanup(mt.Close)
	e.mt = magitrickle.New(mt.URL)
	fb.ShellFn = func(string) (string, error) { return "1\n", nil } // правила на месте
	old := lanDNSLookup
	lanDNSLookup = func(context.Context, string) ([]net.IP, error) { return nil, errors.New("i/o timeout") }
	t.Cleanup(func() { lanDNSLookup = old })
	fakeMTDNS(t)
	e.Clock = func() time.Time { return time.Now() }
	e.monitorMagitrickle()
	e.Clock = func() time.Time { return time.Now().Add(2 * time.Minute) }
	e.monitorMagitrickle()
	if got := fb.MTRestarts(); got != 1 {
		t.Fatalf("рестартов MT %d, хочу 1", got)
	}
	found := false
	for _, ev := range st.Events() {
		if strings.Contains(ev.Message, "ya.ru") && strings.Contains(ev.Message, "не резолвится") {
			found = true
		}
	}
	if !found {
		t.Fatalf("нет записи о DNS в журнале: %+v", st.Events())
	}
}

// muClock - потокобезопасные часы: тест монитора двигает время фоновым
// потоком, пока проходы идут в горутине монитора.
type muClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *muClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *muClock) Add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func countEvents(st *Store2, substr string) int {
	n := 0
	for _, ev := range st.Events() {
		if strings.Contains(ev.Message, substr) {
			n++
		}
	}
	return n
}

// Прод 21.12, 13:20: MT убит, а журнал mawg пуст пять минут. Две правки
// закрыли инцидент: монитор уехал в свою горутину, а домашка перестала
// стоять в очереди за чекером (tgManaged - атомарный кэш, tgMu не ждём).
// Здесь обе вместе: при занятом tgMu (марафон проб чекера) домашка
// проходит насквозь, монитор продолжает проверять MT.
func TestMonitorRunsWhileEngineLoopStuck(t *testing.T) {
	resetMTShadow(t)
	st, fb, _ := setup(t, store.FallbackDirect)
	e := newEngine(st.Store, fb, nil, "")
	cl := &muClock{t: time.Date(2026, 12, 21, 13, 0, 0, 0, time.UTC)}
	e.Clock = cl.Now
	mt := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"groups": []magitrickle.Group{{ID: "a", Name: "ga", Enable: true}}})
	}))
	t.Cleanup(mt.Close)
	e.mt = magitrickle.New(mt.URL)
	fb.ShellFn = func(script string) (string, error) {
		if strings.Contains(script, "iptables -t mangle -S") {
			return "0\n", nil // цепочек нет при включённой группе
		}
		return "", nil
	}
	fakeMTDNS(t)
	hermeticDNS(t)
	oldWait := tgStartupWait
	tgStartupWait = 0
	t.Cleanup(func() { tgStartupWait = oldWait })
	oldEvery := mtMonitorEvery
	mtMonitorEvery = 30 * time.Millisecond
	t.Cleanup(func() { mtMonitorEvery = oldEvery })

	// время идёт фоновым потоком: минутные интервалы монитора укладываются
	// в доли секунды
	stopCl := make(chan struct{})
	go func() {
		for {
			select {
			case <-stopCl:
				return
			default:
				cl.Add(20 * time.Second)
				time.Sleep(5 * time.Millisecond)
			}
		}
	}()
	t.Cleanup(func() { close(stopCl) })

	// основной цикл заморожен: чётный тик домашки застрял в очереди за
	// чекером Telegram (tgMu держит тест, как держал бы проход проб)
	hwDone := make(chan struct{})
	e.tgMu.Lock()
	t.Cleanup(func() {
		e.tgMu.Unlock()
		select {
		case <-hwDone:
		case <-time.After(2 * time.Second):
		}
	})
	e.tickN = 0
	go func() {
		e.runHousework()
		close(hwDone)
	}()

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go e.mtMonitorLoop(ctx)

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) &&
		(countEvents(st, "правил MagiTrickle в ядре нет") < 3 || fb.MTRestarts() < 2) {
		time.Sleep(10 * time.Millisecond)
	}
	select {
	case <-hwDone:
	case <-time.After(5 * time.Second):
		t.Fatal("домашка стоит за tgMu марафона чекера - движок заморожен")
	}
	if n := countEvents(st, "правил MagiTrickle в ядре нет"); n < 3 {
		t.Fatalf("событий монитора %d, хочу 3+: монитор не ходит в своей горутине", n)
	}
	if got := fb.MTRestarts(); got < 2 {
		t.Fatalf("рестартов MT %d, хочу 2+", got)
	}
}
