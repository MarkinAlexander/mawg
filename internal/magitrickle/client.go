package magitrickle

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Rule struct {
	ID     string `json:"id,omitempty"`
	Name   string `json:"name,omitempty"`
	Type   string `json:"type"`
	Rule   string `json:"rule"`
	Enable bool   `json:"enable"`
}

type Group struct {
	ID        string   `json:"id,omitempty"`
	Name      string   `json:"name"`
	Color     string   `json:"color,omitempty"`
	Interface string   `json:"interface"`
	Enable    bool     `json:"enable"`
	Sources   []string `json:"sources,omitempty"`
	// LocalOnly (rev23+): группа не обрабатывает трафик самого роутера -
	// форк не ставит mangle OUTPUT-прыжок. Гейт LocalOnlySupported
	// обязателен: старые ревизии поле молча проигнорируют.
	LocalOnly bool   `json:"localOnly,omitempty"`
	// IpOverride (rev27+): настройки IP Override группы - Native Relay
	// исполняется MagiTrickle, MAWG только управляет. отсутствие поля
	// в PUT СОХРАНЯЕТ существующую конфигурацию на стороне MT (nil-
	// семантика GroupReq.IpOverride), присутствие = полная замена.
	// Гейт IpOverrideSupported обязателен: старые ревизии поле проигнорируют.
	IpOverride *GroupOverride `json:"ipOverride,omitempty"`
	Rules      []Rule         `json:"rules,omitempty"`
}

// GroupOverride - IP Override группы MagiTrickle (rev27+). Выключено по
// умолчанию; nil = функция не настроена (отсутствие в конфиге группы).
type GroupOverride struct {
	Enabled bool           `json:"enabled"`
	Rules   []OverrideRule `json:"rules,omitempty"`
}

// OverrideRule - одно правило подмены: исходные IPv4/IPv4-CIDR -> адрес
// назначения (IPv4 или IPv6, порт оригинала соединения сохраняется).
// On=nil означает включённое правило (импорт sing-box не несёт
// выключенных правил); порядок правил значим - первое совпадение.
type OverrideRule struct {
	On      *bool    `json:"on,omitempty"`
	Sources []string `json:"sources"`
	Target  string   `json:"target"`
}

// RelayGroupStatus - listener одной relay-группы MagiTrickle
// (GET /api/v1/relay/status, rev27+; формат relay.ServerStatus MT).
// Connections перечисляет только сейчас активные исходящие соединения.
type RelayConnectionStatus struct {
	Original string `json:"original"`
	Target   string `json:"target"`
	Device   string `json:"device"`
	Family   string `json:"family"`
}

type RelayGroupStatus struct {
	GroupID     string                  `json:"groupId"`
	Port        int                     `json:"port"`
	Active      int64                   `json:"active"`
	OK          int64                   `json:"ok"`
	Failed      int64                   `json:"failed"`
	ApplyError  string                  `json:"applyError,omitempty"`
	Connections []RelayConnectionStatus `json:"connections,omitempty"`
}

// RelayStatusRes - состояние Native Relay MagiTrickle. Running=false при
// выключенном IP Override (listener'ов нет, фоновой нагрузки нет).
// Active/OK/Failed - суммарные счётчики всех групп.
type RelayStatusRes struct {
	Running bool               `json:"running"`
	Active  int64              `json:"active"`
	OK      int64              `json:"ok"`
	Failed  int64              `json:"failed"`
	Groups  []RelayGroupStatus `json:"groups"`
}

type Client struct {
	BaseURL string
	HTTP    *http.Client
	// HTTPWrite - клиент для мутаций: пересборка iptables всего списка
	// групп на softfloat-MIPS занимает десятки секунд, 30с-обрезка убивала
	// демона посреди сохранения и запускала шторм рестартов (инцидент
	// 09.12). nil = писать через HTTP.
	HTTPWrite   *http.Client
	BeforeWrite func()
	AfterWrite  func()
}

// ServiceGroupName - группа управляется mawg/форком, а не пользователем:
// путь зонного DNS (dnszone-*, включая dnszone-included-* самого форка),
// туннель общего DNS-каскада или каскадная «Служебная: ». Единый
// предикат для панели (детект дублей, скрытие из редактирования) и для
// лестницы приоритетов порядка групп.
func ServiceGroupName(name string) bool {
	return strings.HasPrefix(name, "dnszone-") || name == "dns-tunnel" || strings.HasPrefix(name, "Служебная: ")
}

// DeviceGroupOf - группа «устройство целиком через пул»: источники +
// включённое правило 0.0.0.0/0 (src-гвард ограничивает действие своими
// устройствами, назначение - весь интернет).
func DeviceGroupOf(g Group) bool {
	if len(g.Sources) == 0 {
		return false
	}
	for _, r := range g.Rules {
		if r.Type == "subnet" && r.Rule == "0.0.0.0/0" && r.Enable {
			return true
		}
	}
	return false
}

// OrderPriorityActive - включает лестницу приоритетов при каждой записи
// списка групп в MT (форк rev25+: терминальный RETURN, верхняя группа
// выигрывает пересечения адресов). Порядок: устройства целиком (самый
// конкретный интент, src-гвард не трогает чужой трафик) → служебные
// (DNS-инфраструктура обязана стоять выше пользовательских подсетей,
// иначе адрес DNS-сервера внутри чужой /12 уведёт каскад мимо туннеля) →
// обычные группы в порядке пользователя. На rev24- и апстриме выигрывает
// НИЖНЯЯ группа: там лестницу не включать - устройство «последним, чтобы
// побеждать» и служебные «в конце» продолжают работать как задумано.
// Устанавливает сервер после детекта ревизии; nil/false = порядок не
// трогаем. Подмена в тестах.
var OrderPriorityActive func() bool

// GroupsPriorityOrder - стабильная пересортировка списка по лестнице
// приоритетов rev25+ (см. OrderPriorityActive); относительный порядок
// внутри ступени сохраняется. Уже упорядоченный список возвращается как
// есть (та же ссылка).
func GroupsPriorityOrder(groups []Group) []Group {
	tier := func(g Group) int {
		switch {
		case DeviceGroupOf(g):
			return 0
		case ServiceGroupName(g.Name):
			return 1
		default:
			return 2
		}
	}
	// быстрый выход: ступени не убывают по списку - перестановок нет
	ordered := true
	for i := 1; i < len(groups) && ordered; i++ {
		if tier(groups[i-1]) > tier(groups[i]) {
			ordered = false
		}
	}
	if ordered {
		return groups
	}
	out := make([]Group, 0, len(groups))
	for t := 0; t < 3; t++ {
		for _, g := range groups {
			if tier(g) == t {
				out = append(out, g)
			}
		}
	}
	return out
}

func New(baseURL string) *Client {
	return &Client{
		BaseURL:    baseURL,
		HTTP:       &http.Client{Timeout: 30 * time.Second},
		HTTPWrite:  &http.Client{Timeout: 120 * time.Second},
	}
}

type statusError struct {
	method string
	path   string
	code   int
	// body - текст ошибки MagiTrickle из тела ответа (живой кейс
	// 17.12.2026: голый «status 500» в тосте панели ничего не говорит,
	// а MT уже несёт причину - нетфилтер-ошибки применения)
	body string
}

func (e *statusError) Error() string {
	if e.body != "" {
		return fmt.Sprintf("MagiTrickle %s %s: status %d: %s", e.method, e.path, e.code, e.body)
	}
	return fmt.Sprintf("MagiTrickle %s %s: status %d", e.method, e.path, e.code)
}

// ретраить можно только ошибки до доставки запроса: ответ с ошибкой или
// таймаут означают, что magitrickle уже начал обрабатывать PUT, и повтор
// параллелится с ним (для массового PUT это добивает список групп).
func retryable(err error) bool {
	var se *statusError
	if errors.As(err, &se) {
		return false
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return false
	}
	return true
}

func (c *Client) call(ctx context.Context, method, path string, body any, out any) error {
	var reader *bytes.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(data)
	} else {
		reader = bytes.NewReader(nil)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	httpc := c.HTTP
	if c.HTTPWrite != nil && method != http.MethodGet {
		httpc = c.HTTPWrite
	}
	resp, err := httpc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		// причина отказа MagiTrickle - в теле; без него панель видит
		// только «status 500» и не понимает, что именно не применилось
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return &statusError{method: method, path: path, code: resp.StatusCode, body: strings.TrimSpace(string(msg))}
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	return nil
}

func (c *Client) Groups(ctx context.Context) ([]Group, error) {
	var out struct {
		Groups []Group `json:"groups"`
	}
	if err := c.call(ctx, http.MethodGet, "/api/v1/groups", nil, &out); err != nil {
		return nil, err
	}
	return out.Groups, nil
}

// GroupsRaw возвращает СЫРОЕ тело /groups?with_rules=true без декодирования:
// вызывающий может хешировать его и декодировать только при изменении
// (декод больших списков правил на softfloat-MIPS дорог).
func (c *Client) GroupsRaw(ctx context.Context) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+"/api/v1/groups?with_rules=true", nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return nil, &statusError{method: http.MethodGet, path: "/api/v1/groups", code: resp.StatusCode}
	}
	return io.ReadAll(io.LimitReader(resp.Body, 16<<20))
}

func DecodeGroups(data []byte) ([]Group, error) {
	var out struct {
		Groups []Group `json:"groups"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, err
	}
	return out.Groups, nil
}

func (c *Client) GroupsWithRules(ctx context.Context) ([]Group, error) {
	var out struct {
		Groups []Group `json:"groups"`
	}
	if err := c.call(ctx, http.MethodGet, "/api/v1/groups?with_rules=true", nil, &out); err != nil {
		return nil, err
	}
	return out.Groups, nil
}

func (c *Client) CreateGroup(ctx context.Context, g Group) (Group, error) {
	var out Group
	if err := c.call(ctx, http.MethodPost, "/api/v1/groups?save=true", g, &out); err != nil {
		return Group{}, err
	}
	return out, nil
}

func (c *Client) DeleteGroup(ctx context.Context, id string) error {
	return c.call(ctx, http.MethodDelete, "/api/v1/groups/"+id+"?save=true", nil, nil)
}

func (c *Client) CreateRule(ctx context.Context, groupID string, r Rule) (Rule, error) {
	var out Rule
	if err := c.call(ctx, http.MethodPost, "/api/v1/groups/"+groupID+"/rules?save=true", r, &out); err != nil {
		return Rule{}, err
	}
	return out, nil
}

func (c *Client) UpdateRule(ctx context.Context, groupID string, r Rule) error {
	path := "/api/v1/groups/" + groupID + "/rules/" + r.ID + "?save=true"
	return c.call(ctx, http.MethodPut, path, r, nil)
}

func (c *Client) DeleteRule(ctx context.Context, groupID, ruleID string) error {
	return c.call(ctx, http.MethodDelete, "/api/v1/groups/"+groupID+"/rules/"+ruleID+"?save=true", nil, nil)
}

func (c *Client) UpdateGroup(ctx context.Context, g Group, save bool) error {
	path := "/api/v1/groups/" + g.ID + "?save=" + strconv.FormatBool(save)
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			select {
			case <-time.After(500 * time.Millisecond):
			case <-ctx.Done():
				return lastErr
			}
		}
		lastErr = c.call(ctx, http.MethodPut, path, g, nil)
		if lastErr == nil {
			return nil
		}
	}
	return lastErr
}

func (c *Client) UpdateGroups(ctx context.Context, groups []Group, save bool) error {
	// лестница приоритетов (rev25+) - на каждой записи списка, какой бы
	// путь её ни вызвал (правка панели, ре-порядок, черновик, бэкап,
	// ремонт из тени): порядок в MT и есть приоритет маршрутизации
	if OrderPriorityActive != nil && OrderPriorityActive() {
		groups = GroupsPriorityOrder(groups)
	}
	body := struct {
		Groups []Group `json:"groups"`
	}{Groups: groups}
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			select {
			case <-time.After(500 * time.Millisecond):
			case <-ctx.Done():
				return lastErr
			}
		}
		lastErr = c.call(ctx, http.MethodPut, "/api/v1/groups?save="+strconv.FormatBool(save), body, nil)
		if lastErr == nil {
			return nil
		}
		if !retryable(lastErr) {
			return lastErr
		}
	}
	return lastErr
}

func (c *Client) GroupByID(ctx context.Context, id string, withRules bool) (Group, error) {
	var g Group
	path := "/api/v1/groups/" + id
	if withRules {
		path += "?with_rules=true"
	}
	if err := c.call(ctx, http.MethodGet, path, nil, &g); err != nil {
		return Group{}, err
	}
	return g, nil
}

// массовый PUT в magitrickle не атомарен: конкурентные вызовы или сбой
// iptables-restore посреди обработки усекают список групп в его рантайме.
// mawg держит теневую копию полного списка и при обнаружении утери
// возвращает пропавшие группы в очередном сохранении. все мутации идут
// через MutateGroups: лок на весь цикл, правила в теле и контроль
// усечения после записи. одиночные удаления (пользователь в UI
// magitrickle) уважаются и переносятся в тень.
var (
	groupsMu   sync.Mutex
	mtShadow   []Group
	LoadShadow func() []Group
	SaveShadow func(groups []Group)
	OnRepair   func(restoredIDs []string)
	OnDedup    func(message string)
	// PreSave вызывается перед каждым фактическим PUT групп в рантайм MT
	// (не на no-op выходах): точка для авто-бэкапа дискового конфига и
	// shadow - сорванный массовый PUT главный враг групп.
	PreSave      func()
	restoredOnce map[string]int
	// pendingFights: группы, спасённые в текущем цикле transformGroups.
	// fight-счётчик растёт только если цикл ДОШЁЛ ДО КОНЦА - запись
	// прошла и проверочное чтение сошлось. Спасение, за которым последовал
	// сбой (усечённое чтение, таймаут PUT), - не свидетельство удаления,
	// и в шторме 09.12 такие незавершённые циклы трижды «спасали» одни и
	// те же группы, сжигая счётчик: тень отдала 12 групп как удалённые.
	pendingFights []string
)

// ShadowGroups - копия теневого списка групп (без HTTP): обновляется
// мониторами и мутациями. Пустая тень = «не знаем» - вызывающий решает
// сам, доставать ли живой список.
func ShadowGroups() []Group {
	groupsMu.Lock()
	defer groupsMu.Unlock()
	return append([]Group(nil), mtShadow...)
}

func SetShadowStorage(load func() []Group, save func([]Group)) {
	groupsMu.Lock()
	defer groupsMu.Unlock()
	LoadShadow = load
	SaveShadow = save
	restoredOnce = map[string]int{}
	pendingFights = nil
	if load == nil {
		// сброс хранилища (тесты): тень обнуляем вместе с ним, иначе
		// состояние предыдущего теста воскресает в рантайме следующего
		mtShadow = nil
		lastShadowJSON = ""
		return
	}
	if mtShadow == nil {
		mtShadow = load()
	}
}

var lastShadowJSON string

func updateShadowLocked(groups []Group) {
	// тень не ужимается вслед за деградировавшим рантаймом: частичные
	// потери (сбой PUT с роллбэком, ReplaceGroups без ремонта) не должны
	// стирать историю - иначе следующая запись закрепляет потерю, а
	// авто-бэкапы становятся хуже оригинала. Живой кейс 2026-10-11:
	// проба ReplaceGroups переписала тень усечённым рантаймом
	// (31 -> 23 группы). Легитимное удаление пары групп проходит
	// (порог -3), массовое - остаётся в тени и уважается логикой
	// fought-групп в repairFromShadow.
	if len(groups)+3 < len(mtShadow) {
		return
	}
	data, err := json.Marshal(groups)
	if err != nil {
		return
	}
	if string(data) == lastShadowJSON {
		return
	}
	mtShadow = append([]Group(nil), groups...)
	lastShadowJSON = string(data)
	if SaveShadow != nil {
		SaveShadow(mtShadow)
	}
}

// repairFromShadow дополняет усечённый список группами из тени, если
// пропало сразу много (транкация). порядок берётся из тени, новые группы
// дописываются в конец. группа, уже дважды спасённая и снова пропавшая,
// считается удалённой пользователем и больше не возвращается.
func repairFromShadow(groups []Group) ([]Group, bool) {
	if len(mtShadow) == 0 {
		return groups, false
	}
	have := make(map[string]bool, len(groups))
	for _, g := range groups {
		have[g.ID] = true
	}
	var lost []Group
	fought := 0
	for _, g := range mtShadow {
		if !have[g.ID] {
			if restoredOnce[g.ID] >= 2 {
				fought++
				continue
			}
			lost = append(lost, g)
		}
	}
	if len(lost) == 0 {
		if fought > 0 {
			dropFought(have)
		}
		return groups, false
	}
	if len(lost) < 3 && len(lost)*2 < len(mtShadow) {
		return groups, false
	}
	if restoredOnce == nil {
		// клиент без SetShadowStorage (тесты/встраивание): карта не инициализирована
		restoredOnce = map[string]int{}
	}
	// счётчик засчитывается не здесь, а в transformGroups по факту
	// верифицированной записи (см. pendingFights)
	pendingFights = pendingFights[:0]
	for _, g := range lost {
		pendingFights = append(pendingFights, g.ID)
	}
	if OnRepair != nil {
		ids := make([]string, 0, len(lost))
		for _, g := range lost {
			ids = append(ids, g.Name)
		}
		OnRepair(ids)
	}
	out := make([]Group, 0, len(groups)+len(lost))
	for _, sg := range mtShadow {
		for _, g := range groups {
			if g.ID == sg.ID {
				out = append(out, g)
				break
			}
		}
	}
	for _, g := range lost {
		out = append(out, g)
	}
	for _, g := range groups {
		known := false
		for _, sg := range mtShadow {
			if sg.ID == g.ID {
				known = true
				break
			}
		}
		if !known {
			out = append(out, g)
		}
	}
	return out, true
}

func dropFought(have map[string]bool) {
	kept := mtShadow[:0]
	for _, g := range mtShadow {
		if !have[g.ID] && restoredOnce[g.ID] >= 2 {
			continue
		}
		kept = append(kept, g)
	}
	mtShadow = kept
	if SaveShadow != nil {
		SaveShadow(mtShadow)
	}
}

// ResetFightCounters обнуляет память «спасённых» групп. Рестарт MT
// перезагружает рантайм с диска: пропажи групп сразу после него - артефакт
// усечённого конфига, а не воля пользователя, и копить fight через
// рестарт нельзя (инцидент 09.12: каскад рестартов за 10 минут сжёг
// счётчики, dropFought отдал тени 12 групп как «удалённые»).
func ResetFightCounters() {
	groupsMu.Lock()
	defer groupsMu.Unlock()
	restoredOnce = map[string]int{}
	pendingFights = nil
}

func (c *Client) MutateGroups(ctx context.Context, mutate func(groups []Group) bool) error {
	return c.transformGroups(ctx, func(groups []Group) ([]Group, bool) {
		return groups, mutate(groups)
	})
}

// AddGroup добавляет группу с правилами одним bulk PUT: атомарно, одна
// запись рантайма (mutate-путь append не поддерживает - срез в замыкании
// уходит по значению).
func (c *Client) AddGroup(ctx context.Context, g Group) error {
	return c.transformGroups(ctx, func(groups []Group) ([]Group, bool) {
		return append(groups, g), true
	})
}

// AddGroups - как AddGroup, но несколько групп (импорт из файла) одним
// bulk PUT: append в mutate-замыкании наружу не выходит.
func (c *Client) AddGroups(ctx context.Context, add []Group) error {
	return c.transformGroups(ctx, func(groups []Group) ([]Group, bool) {
		if len(add) == 0 {
			return groups, false
		}
		return append(groups, add...), true
	})
}

// RelayStatus - состояние Native Relay MagiTrickle (rev27+): listener'ы,
// порты и счётчики по группам с включённым IP Override. При выключенной
// функции Running=false и пустой список listener'ов. На старых ревизиях
// MT (без гейта IpOverrideSupported) вызов не делать - 404.
func (c *Client) RelayStatus(ctx context.Context) (RelayStatusRes, error) {
	var out RelayStatusRes
	if err := c.call(ctx, http.MethodGet, "/api/v1/relay/status", nil, &out); err != nil {
		return RelayStatusRes{}, err
	}
	return out, nil
}

// ReplaceGroups заменяет ВЕСЬ список групп (восстановление из бэкапа)
// одной массовой записью; дедуп и контроль усечения transformGroups действуют.
func (c *Client) ReplaceGroups(ctx context.Context, groups []Group) error {
	return c.transformGroups(ctx, func([]Group) ([]Group, bool) {
		return groups, true
	})
}

func (c *Client) transformGroups(ctx context.Context, transform func([]Group) ([]Group, bool)) error {
	groupsMu.Lock()
	var afterWrite func()
	defer func() {
		groupsMu.Unlock()
		if afterWrite != nil {
			afterWrite()
		}
	}()
	// окно покрывает медленный bulk-PUT (перезапись iptables на mipsle
	// длится десятками секунд) и проверочное чтение за ним; 60с резали
	// здоровые сохранения и провоцировали рестарт-шторм (инцидент 09.12)
	ctx, cancel := context.WithTimeout(ctx, 150*time.Second)
	defer cancel()
	groups, err := c.GroupsWithRules(ctx)
	if err != nil {
		return err
	}
	groups, repaired := repairFromShadow(groups)
	groups, changed := transform(groups)
	// дедуп ПОСЛЕ transform: накрывает и мутацию (импорт/пресеты принесли
	// дубликаты), и дубликаты, уже живущие в рантайме
	groups, dedupInfo := dedupeGroupRules(groups)
	if len(dedupInfo) > 0 && OnDedup != nil {
		OnDedup(strings.Join(dedupInfo, ", "))
	}
	if !changed && !repaired && len(dedupInfo) == 0 {
		updateShadowLocked(groups)
		return nil
	}
	afterWrite = c.AfterWrite
	if c.BeforeWrite != nil {
		c.BeforeWrite()
	}
	if PreSave != nil {
		PreSave()
	}
	if err := c.UpdateGroups(ctx, groups, true); err != nil {
		return err
	}
	check, err := c.GroupsWithRules(ctx)
	if err != nil {
		updateShadowLocked(groups)
		return nil
	}
	rules, checkRules := 0, 0
	for _, g := range groups {
		rules += len(g.Rules)
	}
	for _, g := range check {
		checkRules += len(g.Rules)
	}
	if len(check) != len(groups) || checkRules != rules {
		return fmt.Errorf("magitrickle усёк список: %d групп и %d правил вместо %d и %d, нужен рестарт magitrickle", len(check), checkRules, len(groups), rules)
	}
	// тень - из ВЕРИФИЦИРОВАННОГО чтения: у свежесозданных групп id
	// выдаёт MT на своей стороне, локальный срез его не знает - тень с
	// безыдейной записью на коротких списках (1-2 группы) превращала
	// группу в «потерянную» при следующем transformGroups и восстанавливала
	// её призрака-дубль
	// fight засчитывается только здесь - цикл спасения дошёл до конца;
	// следующая пропажа после такого цикла уже похожа на удаление
	for _, id := range pendingFights {
		restoredOnce[id]++
	}
	pendingFights = nil
	updateShadowLocked(check)
	return nil
}

// EnsureHealthy чинит усечённый рантайм magitrickle до любой другой
// нашей записи в него: одиночные PUT (создание группы, правило) тоже
// сохраняют весь рантайм на диск, и усечённое состояние стало бы
// постоянным.
func (c *Client) EnsureHealthy(ctx context.Context) error {
	return c.MutateGroups(ctx, func(groups []Group) bool { return false })
}

// dedupeGroupRules убирает дубликаты правил внутри каждой группы: внешним
// спискам доверия нет - в скачанных geoblock-ах встречаются прямые
// повторы доменов, и подсветка «одинаковый паттерн в группах» начинает
// ругаться на группу саму на себя. Ключ = тип + нормализованный паттерн
// (как в детекте дубликатов панели); первый экземпляр остаётся.
// Возвращает сообщения вида «имя: N» по затронутым группам.
func dedupeGroupRules(groups []Group) ([]Group, []string) {
	var info []string
	for gi := range groups {
		seen := map[string]bool{}
		kept := groups[gi].Rules[:0]
		for _, rl := range groups[gi].Rules {
			key := rl.Type + " " + strings.ToLower(strings.TrimSpace(rl.Rule))
			if seen[key] {
				continue
			}
			seen[key] = true
			kept = append(kept, rl)
		}
		if removed := len(groups[gi].Rules) - len(kept); removed > 0 {
			groups[gi].Rules = kept
			info = append(info, fmt.Sprintf("%s: %d", groups[gi].Name, removed))
		}
	}
	return groups, info
}

// RefreshShadow перечитывает список групп в тень после одиночных
// операций (создание, удаление) и из периодического монитора. усечённый
// рантайм тень не затирает: утерянным группам занимается ремонт.
func (c *Client) RefreshShadow(ctx context.Context) {
	groupsMu.Lock()
	defer groupsMu.Unlock()
	if groups, err := c.GroupsWithRules(ctx); err == nil {
		if len(mtShadow) > 0 && len(groups)+2 < len(mtShadow) {
			return
		}
		updateShadowLocked(groups)
	}
}

func (c *Client) Available(ctx context.Context) bool {
	_, err := c.Groups(ctx)
	return err == nil
}

func (c *Client) GroupsByInterface(ctx context.Context, device string) ([]Group, error) {
	groups, err := c.Groups(ctx)
	if err != nil {
		return nil, err
	}
	var out []Group
	for _, g := range groups {
		if g.Interface == device {
			out = append(out, g)
		}
	}
	return out, nil
}
