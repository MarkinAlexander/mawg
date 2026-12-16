package magitrickle

import (
	"context"
	"net/http"
	"regexp"
	"strconv"
	"strings"
)

// GetVersion опрашивает MT по /api/v1/version (форк rev5+). Старые бинари
// эндпоинта не знают (404) - вызывающий обязан tolerate'ить ошибку и
// уходить в фолбэк по configVersion дискового конфига.
func (c *Client) GetVersion(ctx context.Context) (string, error) {
	var out struct {
		Version string `json:"version"`
	}
	if err := c.call(ctx, http.MethodGet, "/api/v1/version", nil, &out); err != nil {
		return "", err
	}
	return out.Version, nil
}

const sourcesRevMin = 3 // первая ревизия с полем sources (0.8.2-rev3)

var revRe = regexp.MustCompile(`rev(\d+)`)

// SourcesSupported: ревизии форка rev3+ (0.8.2-rev3) знают поле sources;
// апстрим, старые ревизии и нечитаемые строки - нет.
func SourcesSupported(version string) bool {
	m := revRe.FindStringSubmatch(version)
	if m == nil {
		return false
	}
	n, err := strconv.Atoi(m[1])
	return err == nil && n >= sourcesRevMin
}

const dnsUpstreamsRevMin = 8 // первая ревизия с /api/v1/dns/upstreams (0.8.2-rev8)

// DnsUpstreamsSupported: rev8+ отдают живой стейт каскада апстримов
// dns-proxy и принимают правку без рестарта демона; на старых ревизиях
// панель показывает апстримы из дискового config.yaml и честно просит
// обновления MT.
func DnsUpstreamsSupported(version string) bool {
	m := revRe.FindStringSubmatch(version)
	if m == nil {
		return false
	}
	n, err := strconv.Atoi(m[1])
	return err == nil && n >= dnsUpstreamsRevMin
}

const dohUpstreamsRevMin = 11 // первая ревизия с DoT/DoH-апстримами каскада (0.8.2-rev11)

// DohUpstreamsSupported: rev11+ понимают схемы tls:// (DoT, RFC 7858) и
// https:// (DoH, RFC 8484) в списке апстримов dns-proxy; на старых
// ревизиях политика с DoT/DoH-уровнями честно отказывается применяться.
func DohUpstreamsSupported(version string) bool {
	m := revRe.FindStringSubmatch(version)
	if m == nil {
		return false
	}
	n, err := strconv.Atoi(m[1])
	return err == nil && n >= dohUpstreamsRevMin
}

const dnsZonesRevMin = 13 // первая ревизия с зонным DNS (0.8.2-rev13)

// DnsZonesSupported: rev13+ умеют зонный DNS - таблица зон dns-proxy
// (зона -> свои упорядоченные апстримы, fail-closed) и API
// GET/PUT /api/v1/dns/zones; на старых ревизиях карточка «Зонные DNS» скрыта.
// DnsHostsSupported: rev21+ умеют статические hosts - имена, на которые
// dns-proxy отвечает сам (мимо апстримов и AAAA-фильтра).
func DnsHostsSupported(version string) bool {
	m := revRe.FindStringSubmatch(version)
	if m == nil {
		return false
	}
	n, err := strconv.Atoi(m[1])
	return err == nil && n >= dnsHostsRevMin
}

func DnsZonesSupported(version string) bool {
	m := revRe.FindStringSubmatch(version)
	if m == nil {
		return false
	}
	n, err := strconv.Atoi(m[1])
	return err == nil && n >= dnsZonesRevMin
}

const dnsHealthRevMin = 14 // первая ревизия с health-политикой зондов (0.8.2-rev14)

// DnsHealthSupported: rev14+ принимают health-блок в PUT
// /api/v1/dns/upstreams (enabled, интервал/таймаут/циклы/пауза) и stagger
// залпа проб; на старых ревизиях редактор зондов скрыт - тело со старым
// форком посылать бессмысленно.
func DnsHealthSupported(version string) bool {
	m := revRe.FindStringSubmatch(version)
	if m == nil {
		return false
	}
	n, err := strconv.Atoi(m[1])
	return err == nil && n >= dnsHealthRevMin
}

// RevOf - номер ревизии форка из строки версии (0.8.2-rev11-mawg-dev -> 11);
// 0 = не форк или ревизия не читается.
func RevOf(version string) int {
	m := revRe.FindStringSubmatch(version)
	if m == nil {
		return 0
	}
	n, _ := strconv.Atoi(m[1])
	return n
}

// MtFlavor - семейство бэкенда MT по строке версии: mt-c (форк на C,
// суффикс -mawg-c), matm (движок mawg, суффикс -mawg-matm), наш Go-форк
// (подстрока mawg: -mawg-dev и старые -mawgfix1/2) или апстрим (в т.ч.
// бинари без /api/v1/version - строка пустая или нечитаемая).
type MtFlavor string

const (
	FlavorMtC      MtFlavor = "mawg-c"
	FlavorMatM     MtFlavor = "mawg-matm"
	FlavorGoFork   MtFlavor = "mawg-dev"
	FlavorUpstream MtFlavor = "upstream"
)

// FlavorOf - flavor бэкенда MT из строки версии. Порядок проверок важен:
// специфические flavor раньше общего "mawg" ("-mawg-c" и "-mawg-matm"
// сами содержат подстроку "mawg").
func FlavorOf(version string) MtFlavor {
	if strings.Contains(version, "-mawg-c") {
		return FlavorMtC
	}
	if strings.Contains(version, "-mawg-matm") {
		return FlavorMatM
	}
	if strings.Contains(version, "mawg") {
		return FlavorGoFork
	}
	return FlavorUpstream
}

var configVersionRe = regexp.MustCompile(`(?m)^\s*configVersion:\s*"?([^"\s"]+)`)

// ConfigVersion вытаскивает configVersion из дискового config.yaml MT:
// строку пишет бинарник, последним сохранявший конфиг. Это фолбэк
// capability-детекта для бинарей без /api/v1/version (rev4 в поле).
func ConfigVersion(configYAML []byte) string {
	m := configVersionRe.FindSubmatch(configYAML)
	if m == nil {
		return ""
	}
	return string(m[1])
}

const dnsHostsRevMin = 21 // rev21: статические hosts

const mtLogLevelRevMin = 22 // rev22: GET/PUT /app/loglevel

// MtLogLevelSupported: rev22+ умеют менять уровень лога демона на лету
// (кноб «Уровень лога MT» в панели; форк применяет уровень глобально и
// пишет app.logLevel в config.yaml); на старых ревизиях контрол скрыт.
func MtLogLevelSupported(version string) bool {
	m := revRe.FindStringSubmatch(version)
	if m == nil {
		return false
	}
	n, err := strconv.Atoi(m[1])
	return err == nil && n >= mtLogLevelRevMin
}

const localOnlyRevMin = 23 // rev23: поле localOnly группы - OUTPUT-прыжок условный

// LocalOnlySupported: rev23+ понимают localOnly у группы - mangle
// OUTPUT-прыжок не ставится и роутер не попадает в группу («вся
// локалка» контроллера). Старые ревизии поле молча проигнорируют
// (json-анмаршаллинг), поэтому гейт обязателен перед отправкой.
func LocalOnlySupported(version string) bool {
	m := revRe.FindStringSubmatch(version)
	if m == nil {
		return false
	}
	n, err := strconv.Atoi(m[1])
	return err == nil && n >= localOnlyRevMin
}

const orderPriorityRevMin = 25 // rev25: терминальный RETURN - порядок групп = приоритет

// OrderPrioritySupported: rev25+ делают матч группы терминальным
// (RETURN после MARK) и держат порядок джампов равным порядку конфига -
// верхняя группа списка выигрывает пересечения адресов (Cloudflare и
// др.), ре-инабл группы больше не уводит её в конец. Только на rev25+
// mawg поднимает служебные группы наверх списка: на старых ревизиях
// выигрывает нижняя, и подъём сломал бы DNS-каскад.
func OrderPrioritySupported(version string) bool {
	m := revRe.FindStringSubmatch(version)
	if m == nil {
		return false
	}
	n, err := strconv.Atoi(m[1])
	return err == nil && n >= orderPriorityRevMin
}

const ipOverrideRevMin = 27 // rev27: IP Override группы - Native Relay в MagiTrickle

// IpOverrideSupported: rev27+ исполняют IP Override группы (модель
// Group.IpOverride, перехват REDIRECT в цепочках групп, listener'ы Native
// Relay, GET /api/v1/relay/status). Старые ревизии поле ipOverride молча
// проигнорируют (json-анмаршаллинг), поэтому гейт обязателен: до rev27
// панель не показывает функцию и не отправляет поле в PUT группы.
func IpOverrideSupported(version string) bool {
	m := revRe.FindStringSubmatch(version)
	if m == nil {
		return false
	}
	n, err := strconv.Atoi(m[1])
	return err == nil && n >= ipOverrideRevMin
}
