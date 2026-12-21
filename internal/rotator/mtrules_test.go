package rotator

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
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
	lanDNSLookup = func(string) ([]net.IP, error) { return nil, errors.New("i/o timeout") }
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
