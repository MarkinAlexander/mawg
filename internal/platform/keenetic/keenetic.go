package keenetic

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"mawg/internal/platform"
	"mawg/internal/store"
	"mawg/internal/wgconf"
)

// var (не const) - тесты подменяют адресом httptest-сервера
var rciBase = "http://127.0.0.1:79"

var (
	slotRe    = regexp.MustCompile(`(?i)^wireguard(\d+)$`)
	releaseRe = regexp.MustCompile(`release:\s+(\d+)\.(\d+)`)
	compRe    = regexp.MustCompile(`components:\s*(.+)`)
)

type Backend struct {
	token func() string
	ndmcFn func(string) (string, error)
	// ipRun - раннер ip-команд пина v6-пробы (см. Apply); подменяется в
	// тестах, nil - реальный ip с ограничением времени
	ipRun func(args ...string) (string, error)
	// dumpMu/dump/dumpAt - общий дамп /rci/show/interface с TTL 5с: ротатор,
	// Slots и ручные статусы дергают его пачками в один цикл - один HTTP к
	// ndm вместо пяти; парс один на дамп.
	dumpMu sync.Mutex
	dump   map[string]rciInterface
	dumpAt time.Time
}

func New() *Backend { return &Backend{} }

// SetTokenProvider подключает источник токена локального API: на Keenetic
// 5.2+ RCI без него отдаёт 401 (NDM-4515), заголовок X-NDMA-TKN.
func (b *Backend) SetTokenProvider(fn func() string) { b.token = fn }

func (b *Backend) rciDoStatus(path string) (int, []byte, error) {
	req, err := http.NewRequest(http.MethodGet, rciBase+path, nil)
	if err != nil {
		return 0, nil, err
	}
	if b.token != nil {
		if tk := strings.TrimSpace(b.token()); tk != "" {
			req.Header.Set("X-NDMA-TKN", tk)
		}
	}
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	return resp.StatusCode, body, err
}

func (b *Backend) rciDo(path string) ([]byte, error) {
	_, body, err := b.rciDoStatus(path)
	return body, err
}

// RciPing - быстрая проверка доступа к локальному RCI: с прошивки 5.2
// без токена роутер отвечает 401 (NDM-4515). Зовётся настройками панели
// для индикации у поля токена.
func (b *Backend) RciPing() error {
	code, body, err := b.rciDoStatus("/rci/show/version")
	if err != nil {
		return err
	}
	if code != http.StatusOK {
		return fmt.Errorf("HTTP %d: %s", code, strings.TrimSpace(string(body)))
	}
	return nil
}

func (b *Backend) Name() string { return store.PlatformKeenetic }

type versionInfo struct {
	title      string
	major      int
	minor      int
	components map[string]bool
}

func (b *Backend) parseVersion(out string) versionInfo {
	info := versionInfo{components: map[string]bool{}}
	if m := releaseRe.FindStringSubmatch(out); m != nil {
		info.major, _ = strconv.Atoi(m[1])
		info.minor, _ = strconv.Atoi(m[2])
	}
	lines := strings.Split(out, "\n")
	inComponents := false
	for _, line := range lines {
		if m := compRe.FindStringSubmatch(line); m != nil {
			inComponents = true
			collectComponents(info.components, m[1])
			continue
		}
		if inComponents {
			if line != "" && line[0] == ' ' {
				collectComponents(info.components, strings.TrimSpace(line))
			} else {
				inComponents = false
			}
		}
	}
	return info
}

func collectComponents(dst map[string]bool, list string) {
	for _, c := range strings.FieldsFunc(list, func(r rune) bool { return r == ',' || r == ' ' }) {
		c = strings.TrimSpace(c)
		if c != "" {
			dst[c] = true
		}
	}
}

// SupportsNativeAWG3 - нативный слот применяет AWG 3.x (HP-ключ) только
// с прошивки 5.2; до неё слот умеет AWG 2.0 и нативный Premium не
// поднимет (только движок). Версию кэшируем на час - прошивка на лету
// не меняется, а /status панель дёргает часто.
var (
	kawg3Mu   sync.Mutex
	kawg3At   time.Time
	kawg3Prev bool
)

func (b *Backend) SupportsNativeAWG3() bool {
	kawg3Mu.Lock()
	defer kawg3Mu.Unlock()
	if !kawg3At.IsZero() && time.Since(kawg3At) < time.Hour {
		return kawg3Prev
	}
	kawg3At = time.Now()
	out, err := b.ndmc("show version")
	info := b.parseVersion(out)
	kawg3Prev = err == nil && (info.major > 5 || (info.major == 5 && info.minor >= 2))
	return kawg3Prev
}

// ErrNDMDown - NDM CLI не инициализирует сессию на старте (system failed
// / failed to initialize, инцидент пользователя 15.11: ndmc [0xcffd0062]
// валил запуск mawg целиком): прошивку и компоненты проверить не удалось,
// но детект платформы файловый - панель стартует в деградировавшем
// режиме, ndmc-проверки повторятся на действиях.
var ErrNDMDown = errors.New("ndm недоступен")

const (
	ndmDetectAttempts = 3
	ndmDetectPause    = 3 * time.Second
)

func (b *Backend) Detect() error {
	if _, err := os.Stat("/bin/ndmc"); err != nil {
		return fmt.Errorf("ndmc не найден: это не Keenetic")
	}
	// CLI может быть не готов на буте Entware или временно перегружен -
	// несколько попыток, прежде чем признать NDM лежащим
	var out string
	var err error
	for attempt := 0; ; attempt++ {
		out, err = b.ndmc("show version")
		if err == nil && b.parseVersion(out).major > 0 {
			break
		}
		if attempt >= ndmDetectAttempts-1 {
			return verdictDetect(out, err)
		}
		time.Sleep(ndmDetectPause)
	}
	return verdictDetect(out, nil)
}

// verdictDetect - финальный вердикт detекта: версию не разобрали (CLI
// не ответил/чужой формат) - ErrNDMDown (деградированный старт),
// разобрали - семантические проверки (окончательные, ndmc жив).
func verdictDetect(out string, err error) error {
	info := (&Backend{}).parseVersion(out)
	if info.major == 0 {
		return fmt.Errorf("%w: show version не ответил валидной версией: %v", ErrNDMDown, err)
	}
	if info.major < 5 || (info.major == 5 && info.minor < 1) {
		return fmt.Errorf("прошивка %d.%d ниже 5.1: расширенные AWG-параметры asc не поддерживаются", info.major, info.minor)
	}
	if !info.components["wireguard"] {
		return fmt.Errorf("компонент WireGuard не установлен: установите его в веб-интерфейсе кинетика (Система - Настройки компонентов) и повторите")
	}
	return nil
}

var ndmcConflictRe = regexp.MustCompile(`network (\S+) conflicts with interface "([^"]+)"`)
var ndmcErrorRe = regexp.MustCompile(`error\[\d+\]: ([^
]+)`)
var ndmcJunkRe = regexp.MustCompile(`\[K|\[K`)

// cleanNdmcError превращает сырой вывод ndmc в понятную ошибку: известные
// случаи получают готовый совет, управляющие символы вырезаются.
func cleanNdmcError(command string, err error, text string) error {
	text = ndmcJunkRe.ReplaceAllString(text, "")
	if m := ndmcConflictRe.FindStringSubmatch(text); m != nil {
		return fmt.Errorf("адрес %s из конфига уже занят интерфейсом %s: отключите его или выберите другой конфиг", m[1], m[2])
	}
	if m := ndmcErrorRe.FindStringSubmatch(text); m != nil {
		return fmt.Errorf("ndmc %q: %s", command, strings.TrimSpace(m[1]))
	}
	if err != nil {
		return fmt.Errorf("ndmc %q: %v: %s", command, err, strings.TrimSpace(text))
	}
	return fmt.Errorf("ndmc %q: %s", command, strings.TrimSpace(text))
}

func (b *Backend) ndmc(command string) (string, error) {
	if b.ndmcFn != nil {
		return b.ndmcFn(command)
	}
	cmd := exec.Command("/bin/ndmc", "-c", command)
	out, err := platform.RunBoundedCombined(cmd, 30*time.Second)
	text := ndmcJunkRe.ReplaceAllString(out, "")
	if err != nil || strings.Contains(text, "Error") || strings.Contains(text, "error:") {
		return text, cleanNdmcError(command, err, text)
	}
	return text, nil
}

func (b *Backend) Ndmc(command string) (string, error) {
	return b.ndmc(command)
}

type rciPeer struct {
	PublicKey     string `json:"public-key"`
	Online        bool   `json:"online"`
	LastHandshake int64  `json:"last-handshake"`
	Enabled       bool   `json:"enabled"`
	// удалённый адрес пира: RCI новых прошивок - remote-endpoint-address,
	// часть полей/прошивок зовёт поле endpoint
	Endpoint string `json:"endpoint"`
	Remote   string `json:"remote-endpoint-address"`
}

type rciInterface struct {
	ID          string `json:"id"`
	Description string `json:"description"`
	Link        string `json:"link"`
	Connected   string `json:"connected"`
	State       string `json:"state"`
	Address     string `json:"address"`
	Mask        string `json:"mask"`
	Wireguard   struct {
		Peers []rciPeer `json:"peer"`
	} `json:"wireguard"`
}

func (b *Backend) rciGet(path string) (rciInterface, error) {
	iface, ok, dumpErr := b.ifaceFromDump(path)
	if dumpErr == nil && ok {
		return iface, nil
	}
	out, err := b.rciDoIface(path)
	if err == nil {
		return out, nil
	}
	// RCI недоступен (5.2 alpha: 401) - тот же интерфейс через CLI
	slot := path[strings.LastIndex(path, "/")+1:]
	iface, cerr := b.ndmcInterface(slot)
	if cerr != nil {
		return out, err
	}
	return iface, nil
}

func (b *Backend) rciDoIface(path string) (rciInterface, error) {
	var out rciInterface
	body, err := b.rciDo(path)
	if err == nil {
		err = json.Unmarshal(body, &out)
	}
	return out, err
}

// IfaceEndpoints - адреса (без портов) удалённых пиров роутерного
// WG-интерфейса, реализация platform.Endpointer для каскадов с
// iface-источником (баг владельца: адреса просили от руки).
func (b *Backend) IfaceEndpoints(device string) ([]string, error) {
	slot := slotFromDevice(device)
	if slot == "" {
		return nil, fmt.Errorf("%q не похож на WG-слот Кинетика (nwg<N>)", device)
	}
	// общий дамп пиров НЕ содержит (в 5.2-alpha список отдаётся без
	// peer-блоков) - одиночный запрос всегда свежий и с пирами
	iface, err := b.rciDoIface("/rci/show/interface/" + slot)
	if err != nil {
		if iface, err = b.ndmcInterface(slot); err != nil {
			return nil, err
		}
	}
	out := peerEndpoints(iface.Wireguard.Peers)
	if len(out) == 0 {
		return nil, fmt.Errorf("у интерфейса %s (%s) нет пиров с endpoint", device, slot)
	}
	return out, nil
}

// peerEndpoints - хост-часть endpoint/remote-endpoint-address пиров,
// без порта и дубликатов.
func peerEndpoints(peers []rciPeer) []string {
	var out []string
	seen := map[string]bool{}
	for _, p := range peers {
		ep := p.Endpoint
		if ep == "" {
			ep = p.Remote
		}
		if ep == "" {
			continue
		}
		if h, _, herr := net.SplitHostPort(ep); herr == nil {
			ep = h
		}
		if !seen[ep] {
			seen[ep] = true
			out = append(out, ep)
		}
	}
	return out
}

func (b *Backend) ndmcInterface(slot string) (rciInterface, error) {
	out, err := b.ndmc("show interface " + slot)
	if err != nil {
		return rciInterface{}, err
	}
	ifaces := parseNDMCInterfaces(out)
	iface, ok := ifaces[slot]
	if !ok {
		return rciInterface{}, fmt.Errorf("интерфейс %s не найден в ndmc", slot)
	}
	return iface, nil
}

func (b *Backend) slotOf(pool store.Pool) (string, int, error) {
	m := slotRe.FindStringSubmatch(pool.Settings.KeeneticSlot)
	if m == nil {
		return "", -1, fmt.Errorf("у пула %q неверный слот keenetic: %q", pool.Name, pool.Settings.KeeneticSlot)
	}
	idx, _ := strconv.Atoi(m[1])
	return m[0], idx, nil
}

// interfaces - полный дамп интерфейсов ndm, не чаще раза в 5 секунд:
// все вызывающие (ротатор, Slots, /ifaces) в одном цикле проверок делят
// один HTTP-вызов вместо персональных.
func (b *Backend) interfaces() (map[string]rciInterface, error) {
	b.dumpMu.Lock()
	defer b.dumpMu.Unlock()
	if b.dump != nil && time.Since(b.dumpAt) < 5*time.Second {
		return b.dump, nil
	}
	body, err := b.rciDo("/rci/show/interface")
	if err == nil {
		var raw map[string]rciInterface
		if json.Unmarshal(body, &raw) == nil && len(raw) > 0 {
			b.dump, b.dumpAt = raw, time.Now()
			return raw, nil
		}
	}
	// 5.2 alpha закрыла локальный RCI паролем (NDM-4515): CLI работает всегда
	out, cerr := b.ndmc("show interface")
	if cerr != nil {
		return nil, err
	}
	b.dump, b.dumpAt = parseNDMCInterfaces(out), time.Now()
	return b.dump, nil
}

func (b *Backend) Slots() ([]platform.SlotInfo, error) {
	ifaces, err := b.interfaces()
	if err != nil {
		return nil, err
	}
	return slotInfos(ifaces), nil
}

func ndmcSlots(ifaces map[string]rciInterface) []platform.SlotInfo {
	var out []platform.SlotInfo
	for id, ifc := range ifaces {
		if slotRe.FindStringSubmatch(id) == nil {
			continue
		}
		out = append(out, platform.SlotInfo{
			ID:          id,
			Device:      DeviceName(id),
			Description: ifc.Description,
			LinkUp:      ifc.Link == "up",
			Connected:   ifc.Connected == "yes",
			Address:     cidrOf(ifc.Address, ifc.Mask),
		})
	}
	sortSlots(out)
	return out
}

func cidrOf(addr, mask string) string {
	if addr == "" {
		return ""
	}
	ip := net.ParseIP(addr)
	if ip == nil {
		return ""
	}
	if mask == "" {
		return addr
	}
	m := net.ParseIP(mask)
	if m == nil {
		return addr
	}
	ones, _ := net.IPMask(m.To4()).Size()
	return fmt.Sprintf("%s/%d", addr, ones)
}

// LocalSubnets - все локальные IPv4-подсети сегментов роутера (домашняя
// LAN и гостевые мосты): полный RCI-дамп несёт address+mask каждого
// интерфейса, Slots() из него берёт одни wireguard-слоты. Сегменты у
// NDM - объекты Bridge<N> (живой дамп KN-1011: Bridge0 «Home network»,
// Bridge1 «Guest network»); WAN-порты (GigabitEthernet1, Usb*, PPPoE)
// и туннели не Bridge - мимо, провайдерскую подсеть в галочках
// показывать нечего. Гостевые точки доступа (AccessPoint_*) адреса не
// имеют и отфильтруются сами; /32 (пир-адреса) - не сегменты.
func (b *Backend) LocalSubnets() ([]platform.LocalSubnet, error) {
	ifaces, err := b.interfaces()
	if err != nil {
		return nil, err
	}
	return lanSegments(ifaces), nil
}

func lanSegments(ifaces map[string]rciInterface) []platform.LocalSubnet {
	var out []platform.LocalSubnet
	for id, ifc := range ifaces {
		if !strings.HasPrefix(strings.ToLower(id), "bridge") || ifc.Address == "" || ifc.Mask == "" {
			continue
		}
		ip := net.ParseIP(ifc.Address)
		mask := net.ParseIP(ifc.Mask)
		if ip == nil || mask == nil || ip.To4() == nil {
			continue
		}
		m := net.IPMask(mask.To4())
		ones, bits := m.Size()
		if bits != 32 || ones >= 32 || ip.To4().IsLoopback() || ip.To4().IsLinkLocalUnicast() {
			continue
		}
		ipn := net.IPNet{IP: ip.To4().Mask(m), Mask: m}
		out = append(out, platform.LocalSubnet{CIDR: ipn.String(), Iface: id, Title: ifc.Description})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CIDR < out[j].CIDR })
	return out
}

// RCI разных прошивок отдаёт список интерфейсов то объектом, то массивом;
// 5.2 alpha известна изменениями формата.
func parseSlots(body []byte) ([]platform.SlotInfo, error) {
	var raw map[string]rciInterface
	if err := json.Unmarshal(body, &raw); err != nil {
		var list []rciInterface
		if err2 := json.Unmarshal(body, &list); err2 != nil {
			return nil, err
		}
		return slotInfosList(list), nil
	}
	return slotInfos(raw), nil
}

func slotInfos(ifaces map[string]rciInterface) []platform.SlotInfo {
	var out []platform.SlotInfo
	for _, ifc := range ifaces {
		if !strings.HasPrefix(strings.ToLower(ifc.ID), "wireguard") {
			continue
		}
		out = append(out, platform.SlotInfo{
			ID:          ifc.ID,
			Device:      DeviceName(ifc.ID),
			Description: ifc.Description,
			LinkUp:      ifc.Link == "up",
			Connected:   ifc.Connected == "yes",
			Address:     cidrOf(ifc.Address, ifc.Mask),
		})
	}
	sortSlots(out)
	return out
}

func sortSlots(out []platform.SlotInfo) {
	sort.Slice(out, func(i, j int) bool {
		return slotNum(out[i].ID) < slotNum(out[j].ID)
	})
}

func slotNum(id string) int {
	if m := slotRe.FindStringSubmatch(id); m != nil {
		n, _ := strconv.Atoi(m[1])
		return n
	}
	return 1 << 30
}

func slotInfosList(list []rciInterface) []platform.SlotInfo {
	var out []platform.SlotInfo
	for _, ifc := range list {
		if !strings.HasPrefix(strings.ToLower(ifc.ID), "wireguard") {
			continue
		}
		out = append(out, platform.SlotInfo{
			ID:          ifc.ID,
			Device:      DeviceName(ifc.ID),
			Description: ifc.Description,
			LinkUp:      ifc.Link == "up",
			Connected:   ifc.Connected == "yes",
		})
	}
	return out
}

// SaveConfig сбрасывает running-config в сохраненный: веб-интерфейс
// Keenetic показывает состояние подключений из сохраненного конфига, без
// сохранения его тумблеры врут после CLI-изменений.
func (b *Backend) SaveConfig() error {
	_, err := b.ndmc("system configuration save")
	return err
}

// CreateSlot создает следующий слот WireguardN голой CLI-командой (грабли
// №3: сначала создание, потом подккоманды) и возвращает его id.
func (b *Backend) CreateSlot() (string, error) {
	slots, err := b.Slots()
	if err != nil {
		return "", err
	}
	max := -1
	for _, sl := range slots {
		if m := slotRe.FindStringSubmatch(sl.ID); m != nil {
			if n, e := strconv.Atoi(m[1]); e == nil && n > max {
				max = n
			}
		}
	}
	id := fmt.Sprintf("Wireguard%d", max+1)
	if _, err := b.ndmc("interface " + id); err != nil {
		return "", err
	}
	// сброс кэша show-interface (TTL 5с): без этого слот не виден в
	// списке до второго нажатия «+ слот» - живой кейс владельца
	b.dumpMu.Lock()
	b.dump, b.dumpAt = nil, time.Time{}
	b.dumpMu.Unlock()
	return id, nil
}

func DeviceName(slot string) string {
	m := slotRe.FindStringSubmatch(slot)
	if m == nil {
		return slot
	}
	return "nwg" + m[1]
}

func (b *Backend) Apply(pool store.Pool, cfg wgconf.Config) error {
	slot, _, err := b.slotOf(pool)
	if err != nil {
		return err
	}
	current, err := b.rciGet("/rci/show/interface/" + slot)
	if err != nil {
		return fmt.Errorf("failed to read current WireGuard peers for %s: %w", slot, err)
	}
	for _, p := range current.Wireguard.Peers {
		if p.PublicKey == "" {
			continue
		}
		if _, err := b.ndmc("interface " + slot + " no wireguard peer " + p.PublicKey); err != nil {
			return err
		}
	}
	steps := []string{
		"interface " + slot,
		"interface " + slot + " description " + pool.Name,
		"interface " + slot + " security-level public",
		"interface " + slot + " wireguard private-key " + cfg.PrivateKey,
	}
	if cfg.AWG.Present() {
		if cfg.AWG.AWG3() && !b.SupportsNativeAWG3() {
			return fmt.Errorf("конфиг AmneziaWG 3.x: прошивка ниже 5.2 не применяет его нативно (нужен движок sing-box или mihomo)")
		}
		if err := b.applyAsc(slot, cfg.AWG); err != nil {
			return err
		}
	} else {
		steps = append(steps, "interface "+slot+" no wireguard asc")
	}
	if cfg.MTU > 0 {
		steps = append(steps,
			"interface "+slot+" ip mtu "+strconv.Itoa(cfg.MTU),
			"interface "+slot+" ip tcp adjust-mss pmtu",
		)
	}
	steps = append(steps, addressSteps(slot, cfg)...)
	keepalive := pool.Settings.Keepalive
	if cfg.Peer.PersistentKeepalive > 0 {
		keepalive = cfg.Peer.PersistentKeepalive
	}
	if cfg.Peer.KeepaliveRange != "" {
		// 3.x-диапазон «min-max»: CLI слота берёт одно число - нижняя
		// граница (jitter NAT-keepalive на обфускацию не влияет)
		if n, err := strconv.Atoi(strings.SplitN(cfg.Peer.KeepaliveRange, "-", 2)[0]); err == nil && n > 0 {
			keepalive = n
		}
	}
	peer := "interface " + slot + " wireguard peer " + cfg.Peer.PublicKey
	steps = append(steps, peer)
	steps = append(steps,
		peer+" allow-ips 0.0.0.0/0",
		peer+" endpoint "+cfg.Endpoint(),
	)
	steps = append(steps, allowedIPSteps(peer, cfg.Peer.AllowedIPs)...)
	if cfg.Peer.PresharedKey != "" {
		steps = append(steps, peer+" preshared-key "+cfg.Peer.PresharedKey)
	}
	if keepalive > 0 {
		steps = append(steps, peer+" keepalive-interval "+strconv.Itoa(keepalive))
	}
	steps = append(steps, "interface "+slot+" up")
	if store.ValidProbeHost(pool.Settings.ProbeHost) {
		steps = append(steps, "ip route "+pool.Settings.ProbeHost+" 255.255.255.255 "+slot+" auto")
	}
	steps = append(steps, "system configuration save")
	soft := staleV6ClearStep(peer)
	for _, s := range steps {
		if _, err := b.ndmc(s); err != nil {
			// очистка устаревшего ::/0 не валид применение: часть прошивок
			// не парсит аргумент (staleV6ClearStep)
			if s == soft {
				continue
			}
			return err
		}
	}
	// пин v6-цели пробы прямо в kernel (аналог ensureProbePins openwrt):
	// ndm не строит ядровых маршрутов из allow-ips, и без пина ping -6
	// падает «Network unreachable» - живой v6-туннель выглядел
	// «unreachable», v6-гейты фейловера решали по битым данным (кейс owrt
	// 17.12.2026; precondition выката rev27+ на Кинетик - слово владельца).
	// Best-effort: отказ пина применению конфига не мешает, ndm-пин v4
	// продолжает ставиться из шагов выше.
	if target := platform.ProbeV6PinTarget(pool, cfg); target != "" {
		runIp := b.ipRun
		if runIp == nil {
			runIp = func(args ...string) (string, error) {
				return platform.RunBoundedOutput(exec.Command(args[0], args[1:]...), 10*time.Second)
			}
		}
		_, _ = runIp("ip", "-6", "route", "replace", target, "dev", DeviceName(slot))
	}
	return nil
}

func allowedIPSteps(peer string, allowed []string) []string {
	steps := []string{staleV6ClearStep(peer)}
	for _, raw := range allowed {
		raw = strings.TrimSpace(raw)
		ip, _, err := net.ParseCIDR(raw)
		if err == nil && ip.To4() == nil {
			steps = append(steps, peer+" allow-ips "+raw)
		}
	}
	return steps
}

// staleV6ClearStep - очистка устаревшего ::/0 при переходе на v4-only
// конфиг (bf0fc46). Шаг МЯГКИЙ при исполнении (см. Apply): ndm части
// прошивок отвечает argument parse error даже при живом ::/0 у пира -
// сорванный Apply оставлял слот в полуприменённом состоянии и ронял
// генерацию/ротацию конфигов (прод-Кинетик 17.12.2026). Висящий v6-
// маршрут на v4-only туннеле безвреден: v6-проба честно уйдёт в
// unreachable, а очистка дождётся прошивки, которая поймёт синтаксис.
func staleV6ClearStep(peer string) string {
	return peer + " no allow-ips ::/0"
}

// addressSteps - NDM-команды назначения адресов слота. Dual-stack:
// IPv6-адрес из конфига уходит на слот так же, как v4 (команды проверены
// live на 5.2 Beta 1: «ipv6 address <addr>/128», «no ipv6 address» -
// обе идемпотентны, «no ipv6 address» на интерфейсе без адреса NDM
// принимает без ошибки). IPv4-only конфиги не трогаем - обратная
// совместимость. Глобальный маршрут по умолчанию НЕ меняем: IPv6 внутри
// туннеля идёт по маршрутам из allow-ips пира.
func addressSteps(slot string, cfg wgconf.Config) []string {
	var steps []string
	if v4 := cfg.FirstIPv4(); v4 != "" {
		if !strings.Contains(v4, "/") {
			v4 += "/32"
		}
		steps = append(steps,
			"interface "+slot+" no ip address",
			"interface "+slot+" ip address "+v4,
			"interface "+slot+" no ipv6 address",
		)
	}
	if v6 := cfg.FirstIPv6(); v6 != "" {
		if !strings.Contains(v6, "/") {
			v6 += "/128"
		}
		if cfg.FirstIPv4() == "" {
			steps = append(steps, "interface "+slot+" no ipv6 address")
		}
		steps = append(steps,
			"interface "+slot+" ipv6 address "+v6,
		)
	}
	return steps
}

// applyAsc - asc-параметры слота. I-поля с <r>/<rc>/<rd>-токенами идут
// как есть (прошивка 5.2 их понимает, сохраняя в running-config); если
// конкретная сборка токены не знает (argument parse error) - один повтор
// чистой статикой: <b>-блобы сохраняются, случайные куски выпадают
// (сервер статику принимает - проверено live на 5.01).
func (b *Backend) applyAsc(slot string, p wgconf.AWGParams) error {
	cmd := "interface " + slot + " wireguard asc "
	args := p.AscArgs()
	_, err := b.ndmc(cmd + strings.Join(args, " "))
	if err == nil {
		return nil
	}
	if retry, ok := p.AscArgsNoRandom(); ok {
		if _, err2 := b.ndmc(cmd + strings.Join(retry, " ")); err2 == nil {
			return nil
		}
	}
	return err
}

// Destroy вычищает слот при удалении пула: Down гасит линк и адрес,
// но сам интерфейс остаётся призраком в вебе Кинетика (peer, asc,
// описание) и числится в нумерации слотов. Удаляем целиком, но только
// когда слот явно наш: mawg пишет description = имя пула; слот, который
// юзер выбрал из своих существующих, не трогаем.
func (b *Backend) Destroy(pool store.Pool) error {
	slot, _, err := b.slotOf(pool)
	if err != nil {
		return err
	}
	iface, err := b.ndmcInterface(slot)
	if err == nil && iface.Description != "" && iface.Description != pool.Name {
		if err := b.Down(pool); err != nil {
			return err
		}
		return b.SaveConfig()
	}
	if _, err := b.ndmc("no interface " + slot); err != nil {
		return err
	}
	return b.SaveConfig()
}

func (b *Backend) Up(pool store.Pool) error {
	slot, _, err := b.slotOf(pool)
	if err != nil {
		return err
	}
	_, err = b.ndmc("interface " + slot + " up")
	return err
}

func (b *Backend) Down(pool store.Pool) error {
	slot, _, err := b.slotOf(pool)
	if err != nil {
		return err
	}
	// down гасит линк, но адрес остаётся в конфиге роутера и продолжает
	// считаться занятым - другой пул с тем же адресом (клон warp-конфига)
	// тогда не включить. Снимаем и адрес (идемпотентно, проверено live).
	if _, err := b.ndmc("interface " + slot + " no ip address"); err != nil {
		return err
	}
	// IPv6-адрес снимаем тоже: он остаётся «занятым» в конфиге роутера
	// (то же поведение, что у v4). Команда идемпотентна - на интерфейсе
	// без IPv6-адреса NDM её принимает без ошибки.
	if _, err := b.ndmc("interface " + slot + " no ipv6 address"); err != nil {
		return err
	}
	_, err = b.ndmc("interface " + slot + " down")
	return err
}

func (b *Backend) Status(pool store.Pool) (platform.TunnelStatus, error) {
	var st platform.TunnelStatus
	slot, _, err := b.slotOf(pool)
	if err != nil {
		return st, err
	}
	iface, err := b.rciGet("/rci/show/interface/" + slot)
	if err != nil {
		return st, err
	}
	st.LinkUp = iface.Link == "up" && iface.Connected == "yes"
	st.HandshakeAgo = -1
	for _, p := range iface.Wireguard.Peers {
		if !p.Enabled || p.LastHandshake <= 0 || p.LastHandshake > 86400*365 {
			continue
		}
		if st.HandshakeAgo < 0 || int(p.LastHandshake) < st.HandshakeAgo {
			st.HandshakeAgo = int(p.LastHandshake)
			st.Connected = p.Online
		}
	}
	if !st.LinkUp {
		st.Connected = false
	}
	return st, nil
}

// ifaceFromDump - слот из свежего общего дампа (5с); ok=false - не из дампа.
func (b *Backend) ifaceFromDump(path string) (rciInterface, bool, error) {
	const slotPrefix = "/rci/show/interface/"
	if !strings.HasPrefix(path, slotPrefix) || path == "/rci/show/interface/" {
		return rciInterface{}, false, nil
	}
	slot := path[len(slotPrefix):]
	if slot == "" || strings.Contains(slot, "/") {
		return rciInterface{}, false, nil
	}
	b.dumpMu.Lock()
	defer b.dumpMu.Unlock()
	if b.dump == nil || time.Since(b.dumpAt) >= 5*time.Second {
		return rciInterface{}, false, nil
	}
	ifc, ok := b.dump[slot]
	return ifc, ok, nil
}

var rttRe = regexp.MustCompile(`(?:rtt|round-trip) min/avg/max(?:/(?:mdev|stddev))? = ([\d.]+)/([\d.]+)/`)

func pingRTT(out string) int {
	if m := rttRe.FindStringSubmatch(out); m != nil {
		if ms, err := strconv.ParseFloat(m[2], 64); err == nil {
			return int(ms)
		}
	}
	return 0
}

func (b *Backend) Probe(pool store.Pool, host string) (bool, int, error) {
	slot, _, err := b.slotOf(pool)
	if err != nil {
		return false, 0, err
	}
	cmd := exec.Command("ping", "-I", DeviceName(slot), "-c", "3", "-W", "3", host)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return false, 0, nil
	}
	return true, pingRTT(string(out)), nil
}

func (b *Backend) ProbeDevice(device, target string) (bool, int) {
	cmd := exec.Command("ping", platform.PingArgs(device, target)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return false, 0
	}
	return true, pingRTT(string(out))
}

var devRe = regexp.MustCompile(`^nwg(\d+)$`)

func slotFromDevice(device string) string {
	m := devRe.FindStringSubmatch(device)
	if m == nil {
		return ""
	}
	return "Wireguard" + m[1]
}

var sysTunnelRe = regexp.MustCompile(`^(tun|tap|wg|awg|nwg)[0-9]+$`)

func (b *Backend) SysTunnels() ([]platform.SlotInfo, error) {
	return sysTunnelsImpl()
}

func (b *Backend) IPv6Routes() (map[string][]netip.Prefix, error) {
	out, err := platform.RunBoundedOutput(exec.Command("ip", "-6", "route", "show", "table", "all"), 15*time.Second)
	if err != nil {
		return nil, err
	}
	return platform.ParseIPv6Routes(out), nil
}

func sysTunnelsImpl() ([]platform.SlotInfo, error) {

	entries, err := os.ReadDir("/sys/class/net")
	if err != nil {
		return nil, err
	}
	var out []platform.SlotInfo
	for _, e := range entries {
		name := e.Name()
		if !sysTunnelRe.MatchString(name) && !slotRe.MatchString(strings.ToLower(name)) {
			continue
		}
		linkUp := linkUpFlag(name)
		out = append(out, platform.SlotInfo{Device: name, LinkUp: linkUp, Address: ifaceAddrCIDR(name)})
	}
	return out, nil
}

// linkUpFlag: бит IFF_UP (0x1) из /sys/class/net/<dev>/flags. Hex-значение
// вроде 0x91 (UP|NOARP|POINTOPOINT) нельзя сравнивать префиксом - у 0x90
// (выключенный wg) префикс тот же "0x9"; смотрим именно младший бит.
func linkUpFlag(device string) bool {
	flags, err := os.ReadFile("/sys/class/net/" + device + "/flags")
	if err != nil {
		return false
	}
	t := strings.TrimSpace(string(flags))
	t = strings.TrimPrefix(strings.TrimPrefix(t, "0x"), "0X")
	v, err := strconv.ParseUint(t, 16, 32)
	return err == nil && v&1 == 1
}

// ifaceAddrCIDR - первый IPv4 с маской ("10.2.0.2/32").
func ifaceAddrCIDR(device string) string {
	out, err := platform.RunBoundedOutput(exec.Command("ip", "-4", "-o", "addr", "show", "dev", device), 15*time.Second)
	if err != nil {
		return ""
	}
	for _, field := range strings.Fields(string(out)) {
		if strings.Contains(field, "/") && net.ParseIP(strings.SplitN(field, "/", 2)[0]) != nil {
			return field
		}
	}
	return ""
}

func (b *Backend) IfaceHandshake(device string) int {
	slot := slotFromDevice(device)
	if slot == "" {
		return -1
	}
	iface, err := b.rciGet("/rci/show/interface/" + slot)
	if err != nil {
		return -1
	}
	best := -1
	for _, p := range iface.Wireguard.Peers {
		if !p.Enabled || p.LastHandshake <= 0 || p.LastHandshake > 86400*365 {
			continue
		}
		if best < 0 || int(p.LastHandshake) < best {
			best = int(p.LastHandshake)
		}
	}
	return best
}

// RestartMagitrickle - рестарт АКТИВНОГО MT-бэкенда: сначала процесс
// (magitrickled-c vs magitrickled), затем +x init-скрипта (heal/monitor,
// решив «MT умер», молча поднял бы Go-MT поверх живого mt-c - 107-док).
// Выбор только по -x ломался, когда скрипт «разряжен» (S98mtc -rw), но
// существует, а живой вариант - другой (слово владельца 03.11 - кнопка
// «перезапустить MT»).
// RestartMagitrickle - рестарт демона. Init-скрипт на Кинетике не всегда
// останавливает зависший процесс (shutdown-петля Disable под nfMu, док 127;
// прод 21.12: restart вернул «failed, already running», процесс пережил
// TERM, правила в ядре не восстановились). Поэтому после рестарта сверяем
// pid: не сменился - останавливаем жёстко и стартуем заново.
func (b *Backend) RestartMagitrickle() error {
	old := b.magitricklePID()
	if _, err := platform.RunBoundedCombined(mtServiceCmd("/opt/etc/init.d", "restart"), 60*time.Second); err != nil {
		return err
	}
	if old == "" || b.magitricklePID() != old {
		return nil
	}
	// TERM, затем KILL: зависший в отложенном cleanup процесс TERM игнорирует
	// killall, не pkill: на Entware Кинетика pkill нет (прод 21.12)
	_, _ = platform.RunBoundedOutput(exec.Command("/bin/sh", "-c",
		"killall magitrickled 2>/dev/null; sleep 3; killall -9 magitrickled 2>/dev/null"), 20*time.Second)
	if b.magitricklePID() != "" {
		return errors.New("magitrickled пережил KILL")
	}
	_, err := platform.RunBoundedCombined(mtServiceCmd("/opt/etc/init.d", "start"), 60*time.Second)
	return err
}

// mtServiceCmd - действие init-скрипта того демона, что стоит в системе
// (S98mtc - форк mawg, S99magitrickle - оригинал).
func mtServiceCmd(initDir, action string) *exec.Cmd {
	const script = `
if ps w | grep -v grep | grep -q 'magitrickled-c'; then
  INITDIR/S98mtc ACTION
elif ps w | grep -v grep | grep -qE 'magitrickled( |$)'; then
  INITDIR/S99magitrickle ACTION
elif [ -x INITDIR/S98mtc ]; then
  INITDIR/S98mtc ACTION
else
  INITDIR/S99magitrickle ACTION
fi`
	return exec.Command("/bin/sh", "-c", strings.NewReplacer("INITDIR", initDir, "ACTION", action).Replace(script))
}

// magitricklePID - pid демона, пусто если не запущен. Форма ps на
// Кинетике: «PID USER VM STAT COMMAND»; ищем строку, где команда и есть
// демон (не init-скрипт и не grep).
func (b *Backend) magitricklePID() string {
	out, err := platform.RunBoundedOutput(exec.Command("/bin/sh", "-c",
		"ps w | grep -v grep | grep -E 'magitrickled( |$)'"), 10*time.Second)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(out, string(rune(10))) {
		if fields := strings.Fields(line); len(fields) >= 5 && strings.HasPrefix(fields[4], "magitrickled") {
			return fields[0]
		}
	}
	return ""
}

func (b *Backend) MTConfigPath() string { return "/opt/var/lib/magitrickle/config.yaml" }

// RunShell - ShellRunner для DNS-менеджера (71-док): ограниченный
// /bin/sh -c с потолком времени, как на OpenWrt.
func (b *Backend) RunShell(script string, timeout time.Duration) (string, error) {
	return platform.RunBoundedCombined(exec.Command("/bin/sh", "-c", script), timeout)
}
