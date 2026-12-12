package relay

import (
	"fmt"
	"net/netip"
	"strings"
	"sync"
)

// RouteSync - per-target маршруты в главной таблице ядра: цель подмены
// (/32 или /128) через системный интерфейс пула. Нужны, потому что
// маршруты WG-пулов на роутерах живут в policy-таблицах MagiTrickle
// (fwmark), а relay звонит без метки: SO_BINDTODEVICE сам по себе
// маршрут не создаёт, и без /128-записи dial получил бы ENETUNREACH.
//
// Отслеживание - в памяти (добавленные маршруты). После падения mawg
// устаревшие /128-записи могут остаться до следующего Apply с изменением
// - безвредно: они ведут трафик лишь к адресам подмены через пул.
type RouteSync struct {
	run func(name string, args ...string) (string, error)

	mu    sync.Mutex
	added map[string]string // канонический префикс -> устройство
}

func NewRouteSync(run func(name string, args ...string) (string, error)) *RouteSync {
	return &RouteSync{run: run, added: map[string]string{}}
}

// Apply - привести маршруты к desired: каждый отсутствующий ставится
// (add + «already exists» = ok, идемпотентно), устаревшие удаляются.
func (r *RouteSync) Apply(desired map[string]string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for prefix, dev := range desired {
		if old, ok := r.added[prefix]; ok && old == dev {
			continue
		}
		if err := r.route("add", prefix, dev); err != nil {
			return err
		}
		r.added[prefix] = dev
	}
	for prefix, dev := range r.added {
		if _, ok := desired[prefix]; ok {
			continue
		}
		if err := r.route("del", prefix, dev); err != nil {
			return err
		}
		delete(r.added, prefix)
	}
	return nil
}

// Clear - снять все добавленные маршруты (отключение IP Override).
func (r *RouteSync) Clear() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	var firstErr error
	for prefix, dev := range r.added {
		if err := r.route("del", prefix, dev); err != nil && firstErr == nil {
			firstErr = err
		}
		delete(r.added, prefix)
	}
	return firstErr
}

// route - `ip [-6] route add|del <префикс> dev <iface>`; «File exists»
// (add) и «No such process» (del) - уже сделано, не ошибка.
func (r *RouteSync) route(op, prefix, dev string) error {
	a, err := netip.ParsePrefix(prefix)
	if err != nil {
		return fmt.Errorf("маршрут %s: %w", prefix, err)
	}
	args := []string{"route"}
	if a.Addr().Is6() {
		args = append(args, "-6")
	}
	args = append(args, op, a.String(), "dev", dev)
	out, err := r.run("ip", args...)
	if err != nil {
		msg := out + err.Error()
		if strings.Contains(msg, "File exists") || strings.Contains(msg, "No such process") {
			return nil
		}
		return fmt.Errorf("маршрут %s dev %s: %w (%s)", prefix, dev, err, strings.TrimSpace(out))
	}
	return nil
}