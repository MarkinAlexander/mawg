package rotator

import (
	"context"
	"encoding/binary"
	"io"
	"net"
	"testing"
	"time"
)

func TestMTProtoReqPQLayout(t *testing.T) {
	nonce := make([]byte, 16)
	for i := range nonce {
		nonce[i] = byte(i + 1)
	}
	p := mtprotoReqPQ(0x123456789abcdef0, nonce)
	if len(p) != 42 {
		t.Fatalf("длина %d, хочу 42", len(p))
	}
	if p[0] != 0xef || p[1] != 10 {
		t.Fatalf("заголовок abridged %x %x, хочу ef 0a (40 байт = 10 слов)", p[0], p[1])
	}
	if got := binary.LittleEndian.Uint64(p[2:10]); got != 0 {
		t.Fatalf("auth_key_id %x, хочу 0", got)
	}
	if got := binary.LittleEndian.Uint64(p[10:18]); got != 0x123456789abcdef0 {
		t.Fatalf("msg_id %x", got)
	}
	if got := binary.LittleEndian.Uint32(p[18:22]); got != 20 {
		t.Fatalf("длина тела %d, хочу 20", got)
	}
	if got := binary.LittleEndian.Uint32(p[22:26]); got != 0xbe7e8ef1 {
		t.Fatalf("конструктор %x, хочу req_pq_multi be7e8ef1", got)
	}
	if string(p[26:]) != string(nonce) {
		t.Fatalf("nonce не на месте")
	}
}

// fakeDC - слушатель с заданным поведением: отвечает кадром / рвёт сразу /
// молчит. Вердык по записи в флаг.
func fakeDC(t *testing.T, mode string) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				req := make([]byte, 42)
				if _, err := io.ReadFull(c, req); err != nil {
					return
				}
				if req[0] != 0xef || binary.LittleEndian.Uint32(req[22:26]) != 0xbe7e8ef1 {
					return // не рукопожатие - молчим, тест увидит таймаут
				}
				switch mode {
				case "alive":
					c.Write([]byte{50}) // байт длины abridged
					c.Write(make([]byte, mtprotoMinReply))
				case "closed":
				case "short":
					c.Write([]byte{1, 2, 3})
				default:
					// молчим до дедлайна клиента, не закрывая соединение
					io.Copy(io.Discard, c)
				}
			}(c)
		}
	}()
	return l.Addr().String()
}

func localDialer(ctx context.Context, _, addr string) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, "tcp", addr)
}

func TestMTProtoProbeVerdicts(t *testing.T) {
	old := mtprotoTimeout
	mtprotoTimeout = 300 * time.Millisecond
	t.Cleanup(func() { mtprotoTimeout = old })
	now := time.Unix(1700000000, 0)
	for _, tc := range []struct{ mode, name string }{
		{"alive", "alive"}, {"closed", "closed"}, {"short", "closed"}, {"silent", "timeout"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			addr := fakeDC(t, tc.mode)
			res := mtprotoProbeOne(context.Background(), localDialer, "", addr, now)
			if res.Verdict.String() != tc.name {
				t.Fatalf("%s: вердикт %s (%s), хочу %s", tc.mode, res.Verdict, res.Note, tc.name)
			}
			if !res.At.Equal(now) {
				t.Fatalf("At %v, хочу время вызывающего", res.At)
			}
		})
	}
}

func TestMTProtoProbeDialRefused(t *testing.T) {
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := l.Addr().String()
	l.Close()
	res := mtprotoProbeOne(context.Background(), localDialer, "", addr, time.Now())
	if res.Verdict != MTProtoError {
		t.Fatalf("вердикт %s, хочу error (туннель не годится, не по вине DC)", res.Verdict)
	}
}

func TestMTProtoProbeMatrixShape(t *testing.T) {
	addr := fakeDC(t, "alive")
	got := mtprotoProbe([]string{"tunX", "tunY"}, []string{addr, addr}, localDialer, time.Now())
	if len(got) != 4 {
		t.Fatalf("%d результатов, хочу 4", len(got))
	}
	for _, r := range got {
		if r.Verdict != MTProtoAlive || r.Device == "" || r.Addr != addr {
			t.Fatalf("неверный результат %+v", r)
		}
	}
}

func TestMTProtoMsgID(t *testing.T) {
	now := time.Unix(0x7fffffff, 1500)
	if got := mtprotoMsgID(now); got>>32 != 0x7fffffff || got&0xffffffff != 1500 {
		t.Fatalf("msg_id %x", got)
	}
}
