package relay

import (
	"context"
	"io"
	"net"
	"net/netip"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

// maxConns - предел одновременно обслуживаемых соединений (MIPS-роутер:
// goroutine на соединение - это дёшево, но fd и память конечны; при
// переполнении новые соединения отклоняются, существующие работают).
const maxConns = 512

// dialTimeout - бюджет установки исходящего соединения.
var dialTimeout = 10 * time.Second

// DeviceProvider - текущий системный интерфейс пула (цель
// SO_BINDTODEVICE). ok=false - пул выключен/без активного конфига/
// движковый: relay не звонит (fail closed, неявного выхода в WAN нет).
type DeviceProvider func(poolID string) (device string, ok bool)

// Stats - счётчики relay для панели: активные соединения, успешные
// исходящие подключения и отказы (нет правила, пул недоступен, ошибка
// dial). Подрбный лог каждого соединения не ведётся (нагрузка).
type Stats struct {
	Active atomic.Int64
	OK     atomic.Int64
	Failed atomic.Int64
}

// Server - TCP listener Native Relay. Принимает перенаправленные
// соединения, читает оригинальный адрес назначения (SO_ORIGINAL_DST),
// резолвит его и звонит через интерфейс пула. Не знает, откуда взялся
// конечный адрес (статика, FakeIP этапа 3) - только интерфейс резолвера.
type Server struct {
	Resolver DestinationResolver
	Device   DeviceProvider
	Port     int
	Log      func(format string, args ...any)

	// lookupDst/dialFn - инъекция для тестов (на Windows SO_ORIGINAL_DST
	// и SO_BINDTODEVICE недоступны, а механику relay надо покрыть везде).
	lookupDst func(conn net.Conn) (netip.AddrPort, error)
	dialFn    func(ctx context.Context, device string, target netip.AddrPort) (net.Conn, error)

	Stats Stats

	ln      net.Listener
	slots   chan struct{}
	wg      sync.WaitGroup
	mu      sync.Mutex
	stopped bool
}

// NewServer - сервер с дефолтами (lookupDst/dialFn - платформенные).
func NewServer(resolver DestinationResolver, device DeviceProvider, port int, logger func(format string, args ...any)) *Server {
	if logger == nil {
		logger = func(string, ...any) {}
	}
	return &Server{
		Resolver:  resolver,
		Device:    device,
		Port:      port,
		Log:       logger,
		lookupDst: originalDst,
		dialFn:    dialViaDevice,
	}
}

// Start - запустить listener (0.0.0.0:Port). Повторный Start после Stop
// не допускается: менеджер пересоздаёт сервер при смене порта.
func (s *Server) Start() error {
	ln, err := net.Listen("tcp", net.JoinHostPort("0.0.0.0", itoa(s.Port)))
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.ln = ln
	s.stopped = false
	s.slots = make(chan struct{}, maxConns)
	s.mu.Unlock()
	s.wg.Add(1)
	go s.acceptLoop()
	return nil
}

// Stop - прекратить приём новых соединений и дождаться активных
// (Graceful: соединения дорабатываются; менеджер вызывает Stop после
// снятия правил перехвата - новых перенаправлений уже нет).
func (s *Server) Stop() {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return
	}
	s.stopped = true
	ln := s.ln
	s.ln = nil
	s.mu.Unlock()
	if ln != nil {
		_ = ln.Close()
	}
	s.wg.Wait()
}

// logf - лог с проверкой nil (тесты конструируют Server напрямую,
// без дефолтного логгера NewServer).
func (s *Server) logf(format string, args ...any) {
	if s.Log != nil {
		s.Log(format, args...)
	}
}

func (s *Server) acceptLoop() {
	defer s.wg.Done()
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return // Stop или ошибка listener'а
		}
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.handle(conn)
		}()
	}
}

func (s *Server) handle(conn net.Conn) {
	defer conn.Close()
	select {
	case s.slots <- struct{}{}:
	default:
		s.Stats.Failed.Add(1)
		return // предел соединений: отказать, не роняя роутер
	}
	defer func() { <-s.slots }()

	original, err := s.lookupDst(conn)
	if err != nil {
		s.Stats.Failed.Add(1)
		s.logf("relay: оригинальный адрес не определён (соединение не перенаправлено?): %v", err)
		return
	}
	target, err := s.Resolver.Resolve(original)
	if err != nil {
		s.Stats.Failed.Add(1)
		s.logf("relay: резолв %s: %v", original, err)
		return
	}
	device, ok := s.Device(target.PoolID)
	if !ok {
		s.Stats.Failed.Add(1)
		s.logf("relay: пул %s недоступен (нет активного конфига или интерфейс не поднят)", target.PoolID)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), dialTimeout)
	upstream, err := s.dialFn(ctx, device, target.Address)
	cancel()
	if err != nil {
		s.Stats.Failed.Add(1)
		s.logf("relay: подключение к %s через %s не удалось: %v", target.Address, device, err)
		return
	}
	defer upstream.Close()
	s.Stats.OK.Add(1)
	s.Stats.Active.Add(1)
	defer s.Stats.Active.Add(-1)
	keepAlive(conn)
	keepAlive(upstream)
	pipeHalfClose(conn, upstream)
}

// pipeHalfClose - двунаправленная передача с TCP half-close: EOF в
// одном направлении закрывает только запись counterpart'а, чтение в
// обратную сторону продолжается до его EOF (иначе FIN клиента обрывал
// бы ещё идущий ответ).
func pipeHalfClose(client, upstream net.Conn) {
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(upstream, client)
		closeWrite(upstream)
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(client, upstream)
		closeWrite(client)
	}()
	wg.Wait()
}

func closeWrite(c net.Conn) {
	if tc, ok := c.(*net.TCPConn); ok {
		_ = tc.CloseWrite()
		return
	}
	_ = c.Close()
}

// keepAlive - обнаружение мёртвого пира без явного idle-таймаута: TCP
// сам заметит разорванное соединение (долгие простаивающие сессии не рвём).
func keepAlive(c net.Conn) {
	if tc, ok := c.(*net.TCPConn); ok {
		_ = tc.SetKeepAlive(true)
		_ = tc.SetKeepAlivePeriod(2 * time.Minute)
	}
}

func itoa(n int) string {
	return strconv.Itoa(n)
}