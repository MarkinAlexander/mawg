package rotator

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mawg/internal/magitrickle"
	"mawg/internal/platform/fake"
	"mawg/internal/store"
)

// fakeTGNet - карта (туннель, адрес) -> поведение DC: "" жив, иначе мёртв.
type fakeTGNet struct {
	mu   sync.Mutex
	dead map[string]bool
}

func (n *fakeTGNet) dial(ctx context.Context, device, addr string) (net.Conn, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	dead, dialDead := n.dead[device+"|"+addr], n.dead[device+"|"+addr+"|dial"]
	if dialDead {
		return nil, &fakeTimeoutErr{}
	}
	c1, c2 := net.Pipe()
	go func() {
		defer c2.Close()
		buf := make([]byte, 42)
		if _, err := c2.Read(buf); err != nil {
			return
		}
		if dead {
			return // закрыл сессию не ответив
		}
		c2.Write(make([]byte, 40))
	}()
	return c1, nil
}

type fakeTimeoutErr struct{}

func (*fakeTimeoutErr) Error() string { return "i/o timeout" }
func (*fakeTimeoutErr) Timeout() bool { return true }

type tgCase struct {
	mtFail bool // MT отвечает 500 на чтение
	fb     *fake.Fake
	cl     *clock
	t      *testing.T
	st     *store.Store
	e      *Engine
	net    *fakeTGNet
	state  *[]magitrickle.Group
	puts   int
}

const (
	dc2Addr = "149.154.166.121:443" // DC2 main
	dc2b    = "149.154.167.41:443"  // DC2 main, второй адрес того же DC
	dc4Addr = "149.154.167.91:443"  // DC4 main
)

// newTGCase - набор tg в режиме telegram, участники primary (nwg7) и backup
// (nwg5), группы tg-dc2 и tg-dc4 с подсетями DC.
func newTGCase(t *testing.T) *tgCase {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	addTestPool(t, st, "primary", "Wireguard7", "primary.example.net")
	addTestPool(t, st, "backup", "Wireguard5", "backup.example.net")
	if _, err := st.CreateBundle(store.Bundle{Name: "tg",
		Members: []string{"primary", "backup"}, Groups: []string{"dc2", "dc4"}}); err != nil {
		t.Fatal(err)
	}
	state := &[]magitrickle.Group{
		{ID: "dc2", Name: "tg-dc2", Interface: "nwg7", Enable: true,
			Rules: []magitrickle.Rule{{ID: "r1", Type: "subnet", Rule: "149.154.166.121/32", Enable: true},
				{ID: "r1b", Type: "subnet", Rule: "149.154.167.41/32", Enable: true}}},
		{ID: "dc4", Name: "tg-dc4", Interface: "nwg7", Enable: true,
			Rules: []magitrickle.Rule{{ID: "r2", Type: "subnet", Rule: "149.154.167.91/32", Enable: true}}},
	}
	c := &tgCase{t: t, st: st, state: state, net: &fakeTGNet{dead: map[string]bool{}}}
	mt := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case c.mtFail && r.Method == http.MethodGet:
			w.WriteHeader(500)
		case r.Method == http.MethodGet:
			json.NewEncoder(w).Encode(map[string]any{"groups": *state})
		case r.Method == http.MethodPut:
			var req struct {
				Groups []magitrickle.Group `json:"groups"`
			}
			json.NewDecoder(r.Body).Decode(&req)
			*state = req.Groups
			c.puts++
			w.WriteHeader(200)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(mt.Close)
	oldDial := tgDial
	tgDial = c.net.dial
	t.Cleanup(func() { tgDial = oldDial })
	fb := fake.New()
	fb.SetProbe("primary", true)
	fb.SetProbe("backup", true)
	c.fb = fb
	c.e = New(st, fb, magitrickle.New(mt.URL))
	// чекер в стендe не запущен через Start: ожидание первого прохода
	// стоило бы 20с на каждом тесте. Регрессионный тест старта включает
	// его обратно - там ждёт настоящий tgLoop
	oldWait := tgStartupWait
	tgStartupWait = 0
	t.Cleanup(func() { tgStartupWait = oldWait })
	c.cl = &clock{t: time.Date(2026, 12, 18, 20, 0, 0, 0, time.UTC)}
	c.e.Clock = c.cl.Now
	// применить и подтвердить пробой: обычный набор считает пул живым
	// только после подтверждения (между проверками нужен интервал)
	for _, p := range []string{"primary", "backup"} {
		c.e.checkPool(p)
		c.cl.Add(20 * time.Second)
		c.e.checkPool(p)
	}
	return c
}

func (c *tgCase) iface(id, want string) {
	c.t.Helper()
	for _, g := range *c.state {
		if g.ID == id && g.Interface != want {
			c.t.Fatalf("группа %s на %q, хочу %q", id, g.Interface, want)
		}
	}
}

func (c *tgCase) kill(key string, dead bool) {
	c.net.mu.Lock()
	defer c.net.mu.Unlock()
	if dead {
		c.net.dead[key] = true
	} else {
		delete(c.net.dead, key)
	}
}

// killDC2 - оба адреса DC2 main через туннель мертвы (или живы).
func (c *tgCase) killDC2(device string, dead ...bool) {
	c.t.Helper()
	on := len(dead) == 0 || dead[0]
	c.kill(device+"|"+dc2Addr, on)
	c.kill(device+"|"+dc2b, on)
}

func (c *tgCase) tick(n int) {
	// гистерезис считается тиками, а не временем: шаг в секунду не доводит
	// часы до минутной DNS-пробы MT (на машине разработки 3553 молчит)
	for i := 0; i < n; i++ {
		c.cl.Add(time.Second)
		c.e.tgPass(true)
		c.e.checkBundles(true)
	}
}

func (c *tgCase) eventsContain(s string) bool {
	for _, ev := range c.st.Events() {
		if strings.Contains(ev.Message, s) {
			return true
		}
	}
	return false
}

func TestTGTargetsOnlyStaticSubnets(t *testing.T) {
	g := magitrickle.Group{Rules: []magitrickle.Rule{
		{ID: "1", Type: "subnet", Rule: "149.154.166.0/24", Enable: true},
		{ID: "2", Type: "subnet", Rule: "149.154.167.41/32", Enable: false},
		{ID: "3", Type: "subnet", Rule: "91.108.56.0/24", Enable: true},
		{ID: "4", Type: "subnet", Rule: "10.0.0.0/8", Enable: true},
		{ID: "5", Type: "namespace", Rule: "telegram.org", Enable: true},
		{ID: "6", Type: "subnet", Rule: "broken", Enable: true},
	}}
	got := tgTargets(g)
	want := strings.Join([]string{"149.154.166.111:443", "149.154.166.120:443", dc2Addr, "91.108.56.100:443", "91.108.56.111:443", "91.108.56.130:443"}, " ")
	if strings.Join(got, " ") != want {
		t.Fatalf("цели %v, хочу %s", got, want)
	}
}

// сценарий 18.12.2026: один адрес DC2 мёртв, второй адрес того же DC жив
// через текущий туннель - DC жив, туннель не трогаем
func TestTGDeadAddressWithLiveSiblingStays(t *testing.T) {
	c := newTGCase(t)
	c.tick(1)
	c.kill("nwg7|"+dc2Addr, true)
	c.kill("nwg5|"+dc2Addr, true)
	c.tick(8)
	c.iface("dc2", "nwg7")
	c.iface("dc4", "nwg7")
	if c.eventsContain("tg-dc2") {
		t.Fatalf("лишнее событие о переводе: %+v", c.st.Events())
	}
}

// оба адреса DC2 мёртв через приоритетный туннель - уходит только tg-dc2,
// tg-dc4 (другой DC) через тот же туннель стоит на месте
func TestTGDeadDCMovesOnlyItsGroup(t *testing.T) {
	c := newTGCase(t)
	c.tick(1)
	c.iface("dc2", "nwg7")
	c.iface("dc4", "nwg7")

	c.killDC2("nwg7")
	c.tick(1) // первый отказ: держимся (гистерезис failCycles=2)
	c.iface("dc2", "nwg7")
	c.tick(1)
	c.iface("dc2", "nwg5")
	c.iface("dc4", "nwg7")
	if !c.eventsContain("tg-dc2") || !c.eventsContain("перевожу на nwg5 (backup)") {
		t.Fatalf("нет события о переводе: %+v", c.st.Events())
	}

	// приоритетный снова довозит DC2 - возврат после restoreCycles живых проб
	c.killDC2("nwg7", false)
	c.tick(10)
	c.iface("dc2", "nwg7")
}

// некуда уходить: группа стоит, событие пишется один раз
func TestTGNoCandidateStays(t *testing.T) {
	c := newTGCase(t)
	c.tick(1)
	c.killDC2("nwg7")
	c.killDC2("nwg5")
	c.tick(6)
	c.iface("dc2", "nwg7")
	n := 0
	for _, ev := range c.st.Events() {
		if strings.Contains(ev.Message, "живого туннеля") {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("событий «некуда» %d, хочу 1", n)
	}
	// запасной ожил - уходим
	c.killDC2("nwg5", false)
	c.tick(4)
	c.iface("dc2", "nwg5")
}

func TestTGViewForPanel(t *testing.T) {
	c := newTGCase(t)
	c.tick(1)
	c.killDC2("nwg7")
	c.tick(2)
	vv := c.e.TGViews(*c.state, c.st.Bundles())
	v := vv["dc2"]
	if v.Device != "nwg5" || !v.Alive || v.Note == "" {
		t.Fatalf("вид %+v", v)
	}
	// текущий туннель жив, приоритетный проверен матрицей и мёртв для DC2
	if len(v.Members) != 2 || !v.Members[1].OK || v.Members[0].OK || v.Members[0].Unknown {
		t.Fatalf("кандидаты %+v", v.Members)
	}
}

// warp (18.12.2026): по v4 DC - чёрная дыра, по v6-цели привязки - живой.
// Привязка снята автопилотом (на прежнем туннеле не было v6) - вернётся.
func TestTGDeadV4AliveV6TargetMoves(t *testing.T) {
	c := newTGCase(t)
	pinRoute6(t, func() {})
	(*c.state)[0].IpOverride = &magitrickle.GroupOverride{Enabled: false, Rules: []magitrickle.OverrideRule{
		{Sources: []string{"149.154.160.0/20"}, Target: "2001:67c:4e8:f004::a"},
	}}
	c.st.MutateBindingSuspended("dc2", true)
	c.tick(1)
	v6 := "[2001:67c:4e8:f004::a]:443"
	// на прежнем туннеле нет v6: цель мертва и по v4, и по v6
	c.killDC2("nwg7")
	c.kill("nwg7|"+v6, true)
	c.killDC2("nwg5")
	c.tick(2)
	c.iface("dc2", "nwg5")
	c.iface("dc4", "nwg7")
	if !c.eventsContain("перевожу на nwg5 (backup)") {
		t.Fatalf("нет события о переводе по v6: %+v", c.st.Events())
	}
	// v6-цель тоже умерла - некуда идти, а по v4 варп DC не довозит
	c.killDC2("nwg5", false)
	c.killDC2("nwg5")
	c.kill("nwg5|"+v6, true)
	c.tick(2)
	c.tick(6)
	c.iface("dc2", "nwg5")
}

// привязка выключена вручную (не автопилотом): по v6 трафик не пойдёт,
// туннель без живого v4 кандидатом не становится
func TestTGManuallyDisabledOverrideIgnoresV6(t *testing.T) {
	c := newTGCase(t)
	pinRoute6(t, func() {})
	(*c.state)[0].IpOverride = &magitrickle.GroupOverride{Enabled: false, Rules: []magitrickle.OverrideRule{
		{Sources: []string{"149.154.160.0/20"}, Target: "2001:67c:4e8:f004::a"},
	}}
	c.killDC2("nwg7")
	c.killDC2("nwg5")
	c.tick(4)
	c.iface("dc2", "nwg7")
}

// маршрут не поставился - v6-цель остаётся непроверенной, не живой
func TestTGV6PinFailureIsNotAlive(t *testing.T) {
	c := newTGCase(t)
	pinRoute6(t, nil)
	(*c.state)[0].IpOverride = &magitrickle.GroupOverride{Enabled: true, Rules: []magitrickle.OverrideRule{
		{Sources: []string{"149.154.160.0/20"}, Target: "2001:67c:4e8:f004::a"},
	}}
	c.killDC2("nwg7")
	c.killDC2("nwg5")
	c.tick(4)
	c.iface("dc2", "nwg7")
}

func TestRouteListed(t *testing.T) {
	out := strings.Join([]string{
		"2606:4700:4700::1111  metric 1024  pref medium",
		"2001:b28:f23d:f001::a dev nwg2  metric 1024",
	}, string(rune(10)))
	if !routeListed(out, "2001:b28:f23d:f001::a", "nwg2") {
		t.Fatal("свой маршрут не найден")
	}
	if routeListed(out, "2606:4700:4700::1111", "nwg2") || routeListed(out, "2001:b28:f23d:f001::a", "nwg4") {
		t.Fatal("чужой маршрут принят за свой")
	}
}

func pinRoute6(t *testing.T, undo func()) {
	t.Helper()
	old := tgRoute6
	tgRoute6 = func(string, string) func() { return undo }
	t.Cleanup(func() { tgRoute6 = old })
}

// смешанный набор: группа с адресами DC выбирает туннель сама, обычная
// группа набора ходит первым живым участником - общая механика чекерную
// группу не трогает
func TestTGMixedBundleKeepsCheckerGroups(t *testing.T) {
	c := newTGCase(t)
	*c.state = append(*c.state, magitrickle.Group{ID: "plain", Name: "обычная", Interface: "nwg7", Enable: true})
	c.st.UpdateBundle("tg", store.Bundle{Name: "tg", Members: []string{"primary", "backup"}, Groups: []string{"dc2", "dc4", "plain"}})
	c.tick(1)
	// приоритетный пул умер генерически (пробы пула): обычную группу уводит
	// набор, tg-группы уводит чекер - пул признал участника мёртвым (вариант
	// А), механики не спорят о группах друг друга
	c.fb2(false)
	c.killPool("primary")
	c.tick(3)
	c.iface("plain", "nwg5")
	c.iface("dc2", "nwg5")
	c.iface("dc4", "nwg5")
}

// одиночная группа с политикой «через интерфейс»: кандидаты - текущий
// туннель и запасной из политики
func TestTGStandaloneGroupUsesPolicyIface(t *testing.T) {
	c := newTGCase(t)
	c.st.DeleteBundle("tg")
	pol := c.st.Settings()
	if pol.GroupPolicies == nil {
		pol.GroupPolicies = map[string]store.GroupPolicy{}
	}
	pol.GroupPolicies["dc2"] = store.GroupPolicy{OnDead: store.PolicyIface, Iface: "backup"}
	c.st.SetSettings(pol)
	c.killDC2("nwg7")
	c.tick(3)
	c.iface("dc2", "nwg5")
	if !c.eventsContain("группа tg-dc2") {
		t.Fatalf("нет события: %+v", c.st.Events())
	}
	// без цепочки - только сигнал, группа стоит
	pol.GroupPolicies["dc2"] = store.GroupPolicy{}
	c.st.SetSettings(pol)
	c.e.tgMu.Lock()
	delete(c.e.tg, "dc2")
	c.e.tgMu.Unlock()
	c.iface("dc2", "nwg5")
	c.killDC2("nwg5")
	c.tick(3)
	c.iface("dc2", "nwg5")
}

// fb2 - генерическая живость приоритетного пула (обычная проба набора).
func (c *tgCase) fb2(ok bool) { c.fb.SetProbe("primary", ok) }

// killPool - прогнать проверки пула, пока он не уйдёт в фоллбэк.
func (c *tgCase) killPool(name string) {
	c.t.Helper()
	for i := 0; i < 6 && c.st.State(name).Mode == store.ModeUp; i++ {
		c.cl.Add(20 * time.Second)
		c.e.checkPool(name)
	}
	if c.st.State(name).Mode == store.ModeUp {
		c.t.Fatalf("пул %s не ушёл в фоллбэк", name)
	}
}

// ручная проверка раньше первого тика: целей ещё нет - ни решений, ни
// событий, и общий набор группу не трогает (иначе унёс бы её на первого
// генерически живого участника)
func TestTGManualBeforeFirstTickIsSilent(t *testing.T) {
	c := newTGCase(t)
	c.e.tgPass(false)
	c.e.checkBundles(false)
	c.iface("dc2", "nwg7")
	c.iface("dc4", "nwg7")
	if c.eventsContain("не отвечает") {
		t.Fatalf("ложное событие до первого тика: %+v", c.st.Events())
	}
	// первый тик заполняет цели, группа под чекером
	c.tick(1)
	vv := c.e.TGViews(*c.state, c.st.Bundles())
	if v, ok := vv["dc2"]; !ok || !v.Alive {
		t.Fatalf("после первого тика состояния нет: %+v", vv)
	}
}

// MT не читается: чекер решений не принимает, а общий набор не имеет права
// увести группу с адресами DC на первого генерически живого участника -
// тот может быть мёртвым для Telegram
func TestTGMTUnreadableKeepsGroupOffGenericChoice(t *testing.T) {
	c := newTGCase(t)
	c.tick(1)
	c.fb2(false)
	c.killPool("primary") // генерически мёртв: обычный набор ушёл бы на запасной
	c.mtFail = true       // после: код пула ждёт MT по 90с
	c.tick(3)
	c.iface("dc2", "nwg7")
	c.iface("dc4", "nwg7")
}

// чекер ходит в своей горутине: пока основной цикл держит замок движка
// (применение ротации пула - до минуты), чекер успевает пройти несколько
// раз. Раньше он шёл внутри домашки основного цикла и ждал замок.
func TestTGLoopRunsWhileEngineLockHeld(t *testing.T) {
	c := newTGCase(t)
	e := c.e
	e.tgPass(true) // цели заполнены, группа под чекером
	// подменить пробу на счётчик: каждый проход чекера - плюс один
	var passes atomic.Int32
	oldDial := tgDial
	tgDial = func(ctx context.Context, device, addr string) (net.Conn, error) {
		if device == "nwg7" {
			passes.Add(1)
		}
		return oldDial(ctx, device, addr)
	}
	t.Cleanup(func() { tgDial = oldDial })

	// период чекера меняется ДО старта горутины: цикл читает tgEvery при
	// создании тикера, менять её под работающим циклом - гонка
	oldEvery := tgEvery
	setTGEvery(20 * time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		tgEvery = oldEvery
	})
	go e.tgLoop(ctx)

	// основной цикл занят: держим замок движка, как применение ротации
	e.actMu.Lock()
	unlocked := make(chan struct{})
	go func() {
		c.cl.Add(2 * time.Second)
		e.actMu.Unlock()
		close(unlocked)
	}()
	deadline := time.Now().Add(3 * time.Second)
	before := passes.Load()
	for passes.Load() == before && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	<-unlocked
	if got := passes.Load(); got <= before {
		t.Fatalf("чекер не прошёл ни разу, пока движок держал замок (проб %d)", got-before)
	}
}

// сохранение набора из панели дважды подряд: ручные проходы и проход
// чекера идут одновременно и сериализуются замком движка, состояние
// набора не портится
func TestTGConcurrentManualChecksAreSafe(t *testing.T) {
	c := newTGCase(t)
	c.tick(1)
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if i%2 == 0 {
				c.e.tgPass(false)
			} else {
				c.e.checkBundles(false)
			}
		}(i)
	}
	wg.Wait()
	c.iface("dc2", "nwg7")
	c.iface("dc4", "nwg7")
}

// выключатель чекера на группе: пользователю телеграм нужен не в ущерб
// остальным сервисам - группа с адресами DC возвращается под обычный
// набор и никуда не гоняется. Включение возвращает её чекеру.
func TestTGCheckSwitchOffReturnsGroupToBundle(t *testing.T) {
	c := newTGCase(t)
	c.tick(1)
	c.iface("dc2", "nwg7")

	// выключаем: DC2 мёртв через приоритетный, но чекер группы не трогает
	c.setTgCheck("dc2", true)
	c.killDC2("nwg7")
	c.tick(6)
	c.iface("dc2", "nwg7")
	for _, ev := range c.st.Events() {
		if strings.Contains(ev.Message, "tg-dc2") {
			t.Fatalf("чекер тронул выключенную группу: %+v", ev)
		}
	}
	// состояния чекера по группе больше нет - чип в панели снимается
	if v := c.e.TGViews(*c.state, c.st.Bundles())["dc2"]; v.GroupID != "" {
		t.Fatalf("состояние чекера осталось: %+v", v)
	}

	// включаем обратно: чекер снова ведёт, DC2 мёртв - уходит на запасной
	c.setTgCheck("dc2", false)
	c.tick(4)
	c.iface("dc2", "nwg5")
}

// setTgCheck - переключить чекер Telegram группы (off = выключен).
func (c *tgCase) setTgCheck(id string, off bool) {
	c.t.Helper()
	pol := c.st.GroupPolicy(id)
	if off {
		pol.TgCheck = "off"
	} else {
		pol.TgCheck = ""
	}
	if err := c.st.SetGroupPolicy(id, &pol); err != nil {
		c.t.Fatal(err)
	}
}

// старт mawg: тик наборов приходит раньше, чем чекер завершит первый
// проход. Группа с адресами DC стоит на запасном (так её оставил чекер до
// рестарта), первый участник генерически жив, но мёртв для DC. Без защиты
// набор унёс бы её на первого - и телеграм умирает (прод 20.12, kinetic23).
func TestTGStartupKeepsGroupWhereCheckerLeftIt(t *testing.T) {
	c := newTGCase(t)
	c.killDC2("nwg7")
	(*c.state)[0].Interface = "nwg5"
	// настоящий старт: чекер идёт в своей горутине и сразу делает первый
	// проход (гистерезис: чтобы не переводить, DC через запасной жив)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tgStartupWait = 20 * time.Second
	go c.e.tgLoop(ctx)
	c.e.checkBundles(true)
	c.iface("dc2", "nwg5")
	c.iface("dc4", "nwg7")
}

// группа стоит на запасном, приоритетный мёртв. Пользователь поднимает
// запасной на первое место - порядок прямое указание, ничего менять не
// надо. А вот когда группа на ВТОРОМ, а первый ожил только что - без
// правки порядка ждём полосу. Главный сценарий прода: группа на tun9,
// пользователь поднял tun3 выше - tun3 жив, группа обязана уехать на него
// сразу, по одной пробе
func TestTGOrderChangeMovesToRaisedCandidateAtOnce(t *testing.T) {
	c := newTGCase(t)
	c.tick(1)
	// приоритетный мёртв для DC - группа уходит на запасной
	c.killDC2("nwg7")
	c.tick(3)
	c.iface("dc2", "nwg5")
	// пользователь поднимает ещё не текущий туннель выше: в стенде только
	// два туннеля, поэтому поднимаем оживший приоритетный - он выше nwg5
	// и был текущим раньше; но порядок тот же, полоса нужна
	c.killDC2("nwg7", false)
	c.tick(1)
	c.iface("dc2", "nwg5") // полоса: одна проба не переводит

	// а теперь правка порядка: сначала nwg5 был вторым, делаем его вторым
	// снова после того как он стал первым - снимаем nwg7 совсем и вернём
	c.st.UpdateBundle("tg", store.Bundle{Name: "tg", Members: []string{"backup"}, Groups: []string{"dc2", "dc4"}})
	c.tick(1)
	c.st.UpdateBundle("tg", store.Bundle{Name: "tg", Members: []string{"primary", "backup"}, Groups: []string{"dc2", "dc4"}})
	// порядок только что менялся: живой приоритетный забирает группу сразу
	c.tick(1)
	c.iface("dc2", "nwg7")
}

// порядок не менялся: возврат к приоритетному - по-прежнему полоса из
// restoreCycles живых проб, одна проба группу не перебрасывает
func TestTGOrderUnchangedKeepsRestoreHysteresis(t *testing.T) {
	c := newTGCase(t)
	c.tick(1)
	c.killDC2("nwg7")
	c.tick(3)
	c.iface("dc2", "nwg5")
	c.killDC2("nwg7", false)
	c.tick(1) // одна живая проба приоритетного
	c.iface("dc2", "nwg5")
	c.tick(3)
	c.iface("dc2", "nwg7")
}

// Вариант А (слово владельца 21.12): участника мёртвым признаёт пул.
// Приоритетный пул ушёл в фоллбэк - его туннель для чекера мёртв, даже
// если DC через него пока отвечают: вслед за пулом интерфейс уйдёт вниз
// и телеграм умрёт целиком. Группы с адресами DC уходят на запасной.
func TestTGFallbackPoolMemberIsDeadForChecker(t *testing.T) {
	c := newTGCase(t)
	c.tick(1)
	c.fb2(false)
	c.killPool("primary")
	c.tick(3)
	c.iface("dc2", "nwg5")
	c.iface("dc4", "nwg5")
}

// неподтверждённый участник не цель: после ротации пул обязан подтвердить
// туннель пробой, пока этого нет - переводить на него группу нельзя
// (обычный набор неподтверждённого тоже не берёт)
func TestTGUnconfirmedMemberIsNotTarget(t *testing.T) {
	c := newTGCase(t)
	c.tick(1)
	c.killDC2("nwg7")
	c.st.MutateState("backup", func(s *store.PoolState) { s.Confirmed = false })
	c.tick(3)
	c.iface("dc2", "nwg7") // мёртв по DC, живой цели нет
	// пул подтвердил запасной - уходим
	c.st.MutateState("backup", func(s *store.PoolState) { s.Confirmed = true })
	c.tick(1)
	c.iface("dc2", "nwg5")
}

// группа на туннеле вне кандидатов (текущего нет среди кандидатов, прод
// 21.12): это не возврат, а обычный перевод к первому доверенному -
// событие «возвращаю» здесь ложно, возвращать некуда
func TestTGClaimFromForeignTunnelIsSwitchNotReturn(t *testing.T) {
	c := newTGCase(t)
	c.tick(1)
	(*c.state)[0].Interface = "nwg9" // туннель вне набора
	c.tick(3)
	c.iface("dc2", "nwg7")
	for _, ev := range c.st.Events() {
		if strings.Contains(ev.Message, "возвращаю") {
			t.Fatalf("ложный возврат к своему туннелю: %+v", ev)
		}
	}
}

// Прод 21.12 вечер: чекер перевёл telegram на tun9, где весь v4 мёртв
// (0/22), а живы только v6-цели - их хватало на «хоть один адрес узла»,
// и туннель-инвалид стал целью. Для клиентов v4 (ПК) телеграм умер.
// Кандидат с мёртвым v4 не цель, пока текущий v4 жив.
func TestTGV4DeadMemberIsNotTarget(t *testing.T) {
	c := newTGCase(t)
	// поднимаем ещё один туннель первым в порядке: v4 мёртв, v6 жив
	c.st.UpdateBundle("tg", store.Bundle{Name: "tg", Members: []string{"backup", "primary"}, Groups: []string{"dc2", "dc4"}})
	(*c.state)[0].IpOverride = &magitrickle.GroupOverride{Enabled: true, Rules: []magitrickle.OverrideRule{
		{Sources: []string{"0.0.0.0/0"}, Target: "2001:67c:4e8:f004::a"},
	}}
	c.tick(1)
	v6 := "[2001:67c:4e8:f004::a]:443"
	// запасной первый в порядке: v4 мёртв целиком, v6 жив
	c.kill("nwg5|"+dc2Addr, true)
	c.kill("nwg5|"+dc2b, true)
	c.kill("nwg5|"+dc4Addr, true)
	c.kill("nwg5|"+v6, false)
	pinRoute6(t, func() {})
	c.tick(4)
	c.iface("dc2", "nwg7")
	c.iface("dc4", "nwg7")
}

// Текущий - v6-only инвалид (весь v4 мёртв): чекер обязан уйти на
// кандидата с живым v4, даже если у текущего все «юниты» живы через v6.
func TestTGLeavesV6OnlyCurrentForV4Candidate(t *testing.T) {
	c := newTGCase(t)
	(*c.state)[0].IpOverride = &magitrickle.GroupOverride{Enabled: true, Rules: []magitrickle.OverrideRule{
		{Sources: []string{"149.154.160.0/20"}, Target: "2001:67c:4e8:f004::a"},
	}}
	c.tick(1)
	v6 := "[2001:67c:4e8:f004::a]:443"
	pinRoute6(t, func() {})
	// текущий nwg7: v4 мёртв целиком, v6 жив - «юниты» формально живы
	c.killDC2("nwg7")
	c.kill("nwg7|"+v6, false)
	c.tick(4)
	c.iface("dc2", "nwg5")
	c.iface("dc4", "nwg7")
}
