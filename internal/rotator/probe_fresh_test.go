package rotator

import (
	"strings"
	"testing"
	"time"

	"mawg/internal/platform"
	"mawg/internal/store"
)

// прод 20.12: нода proton принимает соединения и вечно обновляет
// рукопожатие, но наружу ничего не выпускает. Пул показывал
// «ok (handshake 29s ago, http lossy)», отказы не копились, ротации не
// было - три группы молча стояли без интернета. Рукопожатие без ответа
// пробы - «ok» только пока туннель свежеприменён.
func TestDeadNodeWithFreshHandshakeRotates(t *testing.T) {
	st, fb, cl := setup(t, store.FallbackDirect)
	e := newEngine(st.Store, fb, cl, "")
	e.checkPool("proton") // применить AT-1

	// туннель осел и давно работает; нода умерла: рукопожатие свежее,
	// проба ответа не даёт
	fb.SetProbe("proton", false)
	fb.StatusMap["proton"] = platform.TunnelStatus{LinkUp: true, Connected: true, HandshakeAgo: 30}
	cl.Add(handshakeConfirmAfter + time.Minute)

	before := strings.ToLower(st.State("proton").ActiveFile)
	e.checkPool("proton")
	if got := st.State("proton").ConsecFails; got != 1 {
		t.Fatalf("рукопожатие без ответа не засчитано отказом: fails=%d result=%q", got, st.State("proton").LastResult)
	}
	if res := st.State("proton").LastResult; !strings.Contains(res, "failed") {
		t.Fatalf("мёртвая нода показана как ok: %q", res)
	}
	cl.Add(20 * time.Second)
	e.checkPool("proton")
	if got := strings.ToLower(st.State("proton").ActiveFile); got == before {
		t.Fatalf("мёртвая нода не ротировалась: active=%s result=%q fails=%d", got, st.State("proton").LastResult, st.State("proton").ConsecFails)
	}
	if res := st.State("proton").LastResult; strings.Contains(res, "ok (") {
		t.Fatalf("мёртвая нода показана как ok: %q", res)
	}
	if st.State("proton").ProbeOK {
		t.Fatal("мёртвая нода помечена ProbeOK")
	}
}

// свежеприменённый туннель с рукопожатием без ответа - по-прежнему не
// отказ: ему дают время на оседание
func TestFreshTunnelWithHandshakeIsNotFailure(t *testing.T) {
	st, fb, cl := setup(t, store.FallbackDirect)
	e := newEngine(st.Store, fb, cl, "")
	e.checkPool("proton")
	fb.SetProbe("proton", false)
	fb.StatusMap["proton"] = platform.TunnelStatus{LinkUp: true, Connected: true, HandshakeAgo: 5}
	cl.Add(20 * time.Second)
	e.checkPool("proton")
	if got := st.State("proton").ConsecFails; got != 0 {
		t.Fatalf("свежему туннелю засчитан отказ: fails=%d result=%q", got, st.State("proton").LastResult)
	}
	if !strings.Contains(st.State("proton").LastResult, "lossy") {
		t.Fatalf("detail = %q", st.State("proton").LastResult)
	}
}
