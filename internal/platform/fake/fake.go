package fake

import (
	"fmt"
	"net/netip"
	"sync"
	"time"

	"mawg/internal/platform"
	"mawg/internal/store"
	"mawg/internal/wgconf"
)

type Fake struct {
	mu sync.Mutex

	AppliedEndpoints []string
	DownCalled       []string
	DestroyCalled    []string
	UpCalled         []string

	ProbeOK     map[string]bool
	ProbeRTT    map[string]int
	StatusMap   map[string]platform.TunnelStatus
	ApplyErrOn  map[string]error
	DeviceProbe map[string]DevProbe
	// ShellFn - сценарный шелл для ShellRunner (DNS-менеджер в тестах):
	// ключ - подстрока скрипта, значение - вывод; nil функция = ошибка.
	ShellFn func(script string) (string, error)
	// NameOverride - имя платформы для тестов платформенных ветвлений
	// ("keenetic" и пр.); пусто = "fake".
	NameOverride string
	// TunnelsOverride - системные туннели для SysTunnels (тесты списка
	// интерфейсов: туннель чужого софта без слота и пула)
	TunnelsOverride []platform.SlotInfo
	// SubnetsOverride - локальные подсети для LocalSubnets; не задан -
	// метод вернёт ошибку и веб-слой уйдёт в ядерный фолбэк
	SubnetsOverride    []platform.LocalSubnet
	IPv6RoutesOverride map[string][]netip.Prefix
	IPv6RoutesErr      error

	mtRestarts int
}

type DevProbe struct {
	OK    bool
	RTTms int
}

func New() *Fake {
	return &Fake{
		ProbeOK:     map[string]bool{},
		ProbeRTT:    map[string]int{},
		StatusMap:   map[string]platform.TunnelStatus{},
		ApplyErrOn:  map[string]error{},
		DeviceProbe: map[string]DevProbe{},
	}
}

func (f *Fake) Name() string {
	if f.NameOverride != "" {
		return f.NameOverride
	}
	return "fake"
}
func (f *Fake) Detect() error { return nil }

func (f *Fake) Slots() ([]platform.SlotInfo, error) {
	return []platform.SlotInfo{{ID: "Wireguard2", Device: "nwg2", Managed: true}}, nil
}

func (f *Fake) Apply(pool store.Pool, cfg wgconf.Config) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err, ok := f.ApplyErrOn[cfg.Endpoint()]; ok {
		return err
	}
	f.AppliedEndpoints = append(f.AppliedEndpoints, cfg.Endpoint())
	return nil
}

func (f *Fake) Up(pool store.Pool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.UpCalled = append(f.UpCalled, pool.Name)
	return nil
}

func (f *Fake) Down(pool store.Pool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.DownCalled = append(f.DownCalled, pool.Name)
	return nil
}

func (f *Fake) Destroy(pool store.Pool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.DestroyCalled = append(f.DestroyCalled, pool.Name)
	return nil
}

func (f *Fake) Status(pool store.Pool) (platform.TunnelStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	st, ok := f.StatusMap[pool.Name]
	if !ok {
		return platform.TunnelStatus{}, fmt.Errorf("no status for %s", pool.Name)
	}
	return st, nil
}

func (f *Fake) Probe(pool store.Pool, host string) (bool, int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ok, set := f.ProbeOK[pool.Name]
	return set && ok, f.ProbeRTT[pool.Name], nil
}

func (f *Fake) IfaceHandshake(device string) int { return -1 }

func (f *Fake) SysTunnels() ([]platform.SlotInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.TunnelsOverride != nil {
		return f.TunnelsOverride, nil
	}
	return nil, nil
}

func (f *Fake) IPv6Routes() (map[string][]netip.Prefix, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.IPv6RoutesErr != nil {
		return nil, f.IPv6RoutesErr
	}
	return f.IPv6RoutesOverride, nil
}

func (f *Fake) ProbeDevice(device, target string) (bool, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	st, set := f.DeviceProbe[device]
	return set && st.OK, st.RTTms
}

func (f *Fake) SetProbe(pool string, ok bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ProbeOK[pool] = ok
	st := f.StatusMap[pool]
	st.LinkUp = ok
	st.Connected = ok
	f.StatusMap[pool] = st
}

func (f *Fake) Ups() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.UpCalled)
}

func (f *Fake) Downs() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.DownCalled)
}

func (f *Fake) Applied() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, len(f.AppliedEndpoints))
	copy(out, f.AppliedEndpoints)
	return out
}

func (f *Fake) RestartMagitrickle() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mtRestarts++
	return nil
}

// MTRestarts - сколько раз звали RestartMagitrickle (тест кнопки Системы).
func (f *Fake) MTRestarts() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.mtRestarts
}

// RunShell - ShellRunner: вывод задаёт ShellFn (сценарий теста).
func (f *Fake) RunShell(script string, timeout time.Duration) (string, error) {
	if f.ShellFn == nil {
		return "", fmt.Errorf("fake: ShellFn не задан")
	}
	return f.ShellFn(script)
}

// MTConfigPath пуст: в синтетике дискового конфига MT нет, бэкапится
// только shadow.
func (f *Fake) MTConfigPath() string { return "" }

// LocalSubnets - SubnetLister: список задаёт тест, иначе ошибка
// (ядерный фолбэк веб-слоя на тестовой машине выдаёт её реальные подсети).
func (f *Fake) LocalSubnets() ([]platform.LocalSubnet, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.SubnetsOverride == nil {
		return nil, fmt.Errorf("fake: подсети не заданы")
	}
	return f.SubnetsOverride, nil
}

func (f *Fake) SaveConfig() error { return nil }

func (f *Fake) Destroys() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.DestroyCalled)
}
