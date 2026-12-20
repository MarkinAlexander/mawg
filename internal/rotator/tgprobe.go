package rotator

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"time"
)

// MTProto-проба DC Telegram через заданный туннель (инцидент 18.12.2026:
// один DC мёртв через туннель, другой жив через тот же). Туннель бывает
// здоровым генерически (HTTP-проба зелёная) и мёртвым для конкретного DC,
// поэтому живость проверяется только парой (адрес DC, туннель) прикладным
// запросом.

// mtprotoTimeout - бюджет на соединение и ответ; чёрная дыра молчит целиком,
// живой DC отвечает за доли секунды. Var: тесты ужимают.
var mtprotoTimeout = 4 * time.Second

// mtprotoMinReply - минимальный осмысленный кадр abridged (заголовок MTProto
// без тела): короче - DC сессию порвал. Первый байт не проверяем: 0xEF
// шлёт клиент как инициализацию транспорта, сервер отвечает байтом длины.
const mtprotoMinReply = 16

type MTProtoVerdict int

const (
	MTProtoAlive MTProtoVerdict = iota
	MTProtoClosed
	MTProtoTimeout
	MTProtoError
)

func (v MTProtoVerdict) MarshalJSON() ([]byte, error) { return json.Marshal(v.String()) }

func (v MTProtoVerdict) String() string {
	switch v {
	case MTProtoAlive:
		return "alive"
	case MTProtoClosed:
		return "closed"
	case MTProtoTimeout:
		return "timeout"
	default:
		return "error"
	}
}

func (v MTProtoVerdict) Text() string {
	switch v {
	case MTProtoAlive:
		return "отвечает"
	case MTProtoClosed:
		return "закрывает сессию"
	case MTProtoTimeout:
		return "не отвечает (таймаут)"
	default:
		return "ошибка"
	}
}

// MTProtoResult - вердикт одной пары (адрес DC, туннель).
type MTProtoResult struct {
	Addr    string         `json:"addr"`
	Device  string         `json:"device"`
	Verdict MTProtoVerdict `json:"verdict"`
	RttMs   int            `json:"rttMs"`
	Note    string         `json:"note,omitempty"`
	At      time.Time      `json:"at"`
}

const mtprotoReqPQMulti = 0xbe7e8ef1

// mtprotoReqPQ - abridged req_pq_multi: стартовое рукопожатие MTProto, ключа
// не требует, живой DC отвечает resPQ. Незашифрованное сообщение - auth_key_id
// (0), msg_id, длина, тело; поля seq_no в нём нет - с ним сервер получает
// нечитаемое сообщение и молчит до таймаута (поймано на проде 18.12.2026).
// 0xef - инициализация abridged, следом длина сообщения в словах по 4:
// 8+8+4+20 = 40 байт = 10 слов.
func mtprotoReqPQ(msgID uint64, nonce []byte) []byte {
	b := make([]byte, 2, 42)
	b[0], b[1] = 0xef, 10
	var u [8]byte
	b = append(b, u[:]...) // auth_key_id: нулевой, сессии нет
	binary.LittleEndian.PutUint64(u[:], msgID)
	b = append(b, u[:]...)
	binary.LittleEndian.PutUint32(u[:4], 20) // длина тела: конструктор + nonce
	b = append(b, u[:4]...)
	binary.LittleEndian.PutUint32(u[:4], mtprotoReqPQMulti)
	b = append(b, u[:4]...)
	return append(b, nonce...)
}

// mtprotoMsgID - по MTProto: unix-время в старших 32 битах.
func mtprotoMsgID(now time.Time) uint64 {
	return uint64(now.Unix())<<32 | uint64(now.Nanosecond())
}

type mtprotoDialer func(ctx context.Context, device, addr string) (net.Conn, error)

// mtprotoProbeOne - одна пара: дозвон, рукопожатие, вердикт по ответу.
func mtprotoProbeOne(ctx context.Context, dial mtprotoDialer, device, addr string, now time.Time) (res MTProtoResult) {
	res = MTProtoResult{Addr: addr, Device: device, At: now}
	start := time.Now()
	defer func() { res.RttMs = int(time.Since(start).Milliseconds()) }()
	conn, err := dial(ctx, device, addr)
	if err != nil {
		res.Verdict, res.Note = mtprotoVerdict(err, MTProtoError), "дозвон: "+err.Error()
		return res
	}
	defer conn.Close()
	nonce := make([]byte, 16)
	rand.Read(nonce)
	conn.SetDeadline(time.Now().Add(mtprotoTimeout))
	if _, err := conn.Write(mtprotoReqPQ(mtprotoMsgID(now), nonce)); err != nil {
		res.Verdict, res.Note = mtprotoVerdict(err, MTProtoClosed), "запрос: "+err.Error()
		return res
	}
	buf := make([]byte, mtprotoMinReply)
	total := 0
	for total < mtprotoMinReply {
		n, err := io.ReadFull(conn, buf[total:])
		total += n
		if total >= mtprotoMinReply {
			res.Verdict = MTProtoAlive
			return res
		}
		if err != nil {
			res.Verdict = mtprotoVerdict(err, MTProtoClosed)
			res.Note = fmt.Sprintf("ответ %d байт, короче кадра: %v", total, err)
			return res
		}
	}
	res.Verdict = MTProtoAlive
	return res
}

// mtprotoVerdict - тишина до дедлайна - чёрная дыра (SYN не дошёл или tun-стек
// забрал соединение, не дождавшись upstream); иначе fallback: после дозвона
// обрыв или сброс значат, что путь жив, но DC сессию порвал (так умирал DC2
// через tun9), при дозвоне - нет маршрута или интерфейс опущен.
func mtprotoVerdict(err error, fallback MTProtoVerdict) MTProtoVerdict {
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded) {
		return MTProtoTimeout
	}
	return fallback
}

// MTProtoProbe - матрица (адрес, туннель) параллельно: у мёртвых пар тупой
// таймаут, последовательно не уложиться в тик. Порядок не гарантирован.
// На не-linux каждая пара возвращается с вердиктом error.
func MTProtoProbe(devices, addrs []string) []MTProtoResult {
	return mtprotoProbe(devices, addrs, mtprotoDeviceDialer(), time.Now())
}

// MTProtoProbeRouted - ручная матрица с v6-адресами: маршрута к v6-цели в
// основной таблице нет, на время пробы туннеля ставится маршрут /128
// (tgRoute6) и снимается.
func MTProtoProbeRouted(devices, addrs []string) []MTProtoResult {
	var out []MTProtoResult
	for _, d := range devices {
		var undo []func()
		for _, a := range addrs {
			if h, _, err := net.SplitHostPort(a); err == nil {
				if ip, err := netip.ParseAddr(h); err == nil && ip.Is6() && !ip.Is4In6() {
					if u := tgRoute6(h, d); u != nil {
						undo = append(undo, u)
					}
				}
			}
		}
		out = append(out, mtprotoProbe([]string{d}, addrs, mtprotoDeviceDialer(), time.Now())...)
		for i := len(undo) - 1; i >= 0; i-- {
			undo[i]()
		}
	}
	return out
}

func mtprotoProbe(devices, addrs []string, dial mtprotoDialer, now time.Time) []MTProtoResult {
	n := len(devices) * len(addrs)
	out := make([]MTProtoResult, 0, n)
	sem := make(chan struct{}, 8)
	done := make(chan MTProtoResult, n)
	for _, d := range devices {
		for _, a := range addrs {
			sem <- struct{}{}
			go func(d, a string) {
				defer func() { <-sem }()
				ctx, cancel := context.WithTimeout(context.Background(), 2*mtprotoTimeout)
				defer cancel()
				done <- mtprotoProbeOne(ctx, dial, d, a, now)
			}(d, a)
		}
	}
	for range n {
		out = append(out, <-done)
	}
	return out
}
