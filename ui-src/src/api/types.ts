// ЗЕРКАЛО бэкенд-JSON (44-дока): только поля, которыми панель реально
// оперирует (бэкенд - internal/web/server.go; меняется payload - правится
// и здесь). Даты строками (time.Time JSON) - парсинг на стороне UI.

// --- MagiTrickle: группы/правила ---

export interface Rule {
  id: string
  type: string // domain | namespace | wildcard | regex | subnet | subnet6
  rule: string
  name?: string
  enable: boolean
}

// политика «кто ходит в группу» + поведение при отвале
export interface GroupPolicy {
  onDead?: '' | 'direct' | 'iface'
  iface?: string
  // чекер Telegram для группы с адресами DC: 'off' = выключен, пусто = включён
  tgCheck?: '' | 'off'
  sourcesMode?: '' | 'all' | 'all+router' | 'list'
  sources?: string[]
  sourcesRouter?: boolean
}

// локальная IPv4-подсеть роутера (GET /lan/segments): домашняя LAN и
// гостевые сегменты; title - имя сегмента с платформы (описание RCI,
// uci-секция), если известно
export interface LanSegment {
  cidr: string
  iface?: string
  title?: string
}

export interface LanSegmentsRes {
  segments: LanSegment[]
  routerAddrs?: string[]
}

export interface Group {
  id: string
  name: string
  color?: string
  interface: string
  enable: boolean
  sources?: string[]
  rules?: Rule[]
  // IP Override группы (форк rev27+): Native Relay исполняется MagiTrickle,
  // панель только управляет. отсутствие = функция не настроена.
  ipOverride?: GroupOverride
}

// Одно правило подмены: исходные IPv4/IPv4-CIDR → цель IPv4 или IPv6
// (порт оригинального соединения сохраняется MagiTrickle). on=false -
// правило выключено; порядок правил значим (первое совпадение побеждает).
export interface OverrideRule {
  on?: boolean
  sources: string[]
  target: string
}

export interface GroupOverride {
  enabled: boolean
  rules?: OverrideRule[]
}

// Состояние Native Relay MagiTrickle (GET /api/v1/relay/status, прокси
// панели): формат relay.ServerStatus MT - listener'ы по группам с
// включённым IP Override плюс суммарные счётчики.
export interface RelayGroupStatus {
  groupId: string
  port: number
  active: number
  ok: number
  failed: number
  applyError?: string
  connections?: RelayConnectionStatus[]
}

export interface RelayConnectionStatus {
  original: string
  target: string
  device: string
  family: 'ipv4' | 'ipv6'
}

export interface RelayStatusRes {
  running: boolean
  active: number
  ok: number
  failed: number
  groups?: RelayGroupStatus[]
}

// служебная группа-каскад (store.CascadeEntry); приходит внутри GroupView
export interface CascadeEntry {
  group: string
  name?: string
  source: string // "pool:x" | "iface:wg0"
  via: string
  domains?: string[]
}

export interface GroupView extends Group {
  policy?: GroupPolicy | null
  cascade?: CascadeEntry | null
  // служебные группы DNS (путь зоны / туннель общего DNS-каскада);
  // управляются вкладкой DNS, вручную редактировать бессмысленно
  dnsZone?: boolean
  dnsTunnel?: boolean
  degraded?: string // '' | 'direct' | 'direct-pending' | 'iface' | 'iface:<...>'
  interfaceTitle?: string
  // интерфейса группы нет в системе: трафик уходит в никуда (аудит 12.11)
  ifaceDead?: boolean
  // запасной интерфейс группы удалён: основной живой, но фолбэк вести
  // некуда
  fallbackDead?: boolean
  // включённая сирота: основной интерфейс мёртв и запасного нет -
  // mawg выключил группу сам (свитчер orphanSweep)
  orphan?: boolean
  // группа состоит в наборе (вкладка «Интерфейсы», «Наборы»): набор
  // переписывает интерфейс группы на своего участника раз в минуту
  bundle?: string
  // адресов, выученных sniq в этой группе (126-док): сами managed
  // subnet-правила в списке правил скрыты, виден только счётчик
  sniqCount?: number
  // статус IPv6 текущего интерфейса группы: для групп с v6-целями
  // привязки (ok / not_configured / no_route / unreachable / ...), для
  // остальных - статус v6-пробы интерфейса. Чип «привязка
  // деактивирована» - при включённом ipOverride с активными v6-целями и
  // статусе без рабочего v6 (слово владельца 17.12.2026)
  ipv6Status?: string
  // привязка автоприостановлена автопилотом: текущий интерфейс без
  // рабочего IPv6; при появлении v6 включится сама (слово владельца
  // 19.12.2026)
  bindingSuspended?: true
  // чекер Telegram: в правилах группы есть адреса DC, она сама выбирает
  // туннель среди кандидатов (набор или политика группы)
  tg?: TGGroupView
  // в правилах группы есть адреса DC: чекер ей предлагается (включён по
  // умолчанию, tgCheck: 'off' выключает)
  tgOffered?: true
}

// запись реестра «пул ↔ устройство через пул» (97-док): зеркало
// MT-группы устройства; ID группы не хранится - связь по имени
export interface DeviceBinding {
  pool: string
  ips: string[]
  name: string
  created?: string
}

// черновик записей MagiTrickle (114-док): автосохранение выключено - правки
// копятся в черновике и применяются одной кнопкой «Сохранить»;
// active - черновик требует применения, dirty - число неприменённых изменений
export interface MtDraft {
  active: boolean
  dirty: number
  // ID затронутых черновиком групп/правил ("gid/rid") - золотая обводка
  // «что уйдёт в Сохранить» (114-док, слово владельца 08.11)
  groupIds?: string[]
  ruleIds?: string[]
}

export interface MtGroupsRes {
  available: boolean
  groups: GroupView[]
  glitchy: boolean // глючная сборка MT: массовые записи усекают группы
  wrapper: boolean // в OUTPUT видна обёртка юзера (MR_*)
  sources: boolean // MT понимает sources (форк rev3+)
  backendFlavor?: string // семейство бэкенда MT: mawg-c | mawg-dev | upstream
  localOnlyCapable?: boolean // MT понимает localOnly (форк rev23+): «вся локалка» не захватывает роутера
  orderPriority?: boolean // порядок групп = приоритет (форк rev25+): верхняя выигрывает пересечения адресов
  overrideCapable?: boolean // MT исполняет IP Override группы (форк rev27+): Native Relay, поле ipOverride
  // черновик записей (114-док): включён - каждое действие сразу пишется в MT
  autoSave?: boolean
  draft?: MtDraft // состояние черновика записей; бэкенд шлёт всегда объектом
}

// POST /mt/autosave (114-док): переключение автосохранения;
// 409 - черновик активен, включать автосохранение нельзя
export interface AutoSaveRes {
  ok: boolean
  autoSave: boolean
  draft: MtDraft
}

// POST /mt/apply-draft (114-док): applied - сколько групп записано в MT;
// 404 - применять нечего
export interface ApplyDraftRes {
  ok: boolean
  applied: number
}

// ссылка на вхождение паттерна (GET /mt/duplicates): где ещё живёт правило
export interface DupInfo {
  groupId?: string
  groupName?: string
  ruleId?: string
  ruleType?: string
}

export interface DuplicatesRes {
  duplicates: Record<string, DupInfo[]>
}

export interface MtIface {
  device: string
  title?: string
}

export interface PresetRule {
  type: string
  rule: string
  enable?: boolean
}

export interface Preset {
  id: string
  title: string
  source?: string
  note?: string // предупреждение о составе (общие подсети Meta и т.п.)
  rules: PresetRule[]
}

export interface PresetsRes {
  presets: Preset[]
  sourceUrl: string
  sourceNote: string
}

// ответ mtImportRules (server.go): импорт правил текстом
export interface ImportRulesRes {
  added: number
  skipped: number
  bad?: string[]
}

// GET /cascades (cascade.Info = CascadeEntry + статусы хука)
export interface CascadeInfo extends CascadeEntry {
  enabled: boolean
  hook: boolean
  rules: number
  err?: string
}

export interface CascadesRes {
  available: boolean
  cascades?: CascadeInfo[]
  wrapper?: boolean
  backendFlavor?: string // семейство бэкенда MT: mawg-c | mawg-dev | upstream
}

// гистерезис политик (server.go getPolicyCycles)
export interface PolicyCycles {
  failCycles: number
  restoreCycles: number
}

export interface BackupInfo {
  name: string
  kind: 'shadow' | 'config' | 'full'
  size: number
  modified: string
}

export interface IPAllow {
  v: string
  on: boolean
}

export interface ServerSettings {
  listenAddr: string
  port: number
  allowedIps: IPAllow[]
  authDisabled: boolean
  authEnabled: boolean
  hasCreds: boolean
  clientIp: string
  runningAddr?: string
  runningPort?: number
}

// --- статус/пулы ---

export interface PoolSettings {
  platform?: string
  engineMode?: string // "singbox" - пул через tun-движок
  engineCore?: string // "mihomo" - пул крутит второе ядро (88-док); пусто = sing-box
  groupMode?: string // движковый пул: "selector" - ручной выбор узла; "rotate" - ротация по таймеру; "fallback" - первый живой по порядку; "urltest" (дефолт) - лучший пинг
  rotateSec?: number // интервал ротации для groupMode="rotate", сек
  nodeOrder?: string[] // ручной порядок узлов: переживает обновление подписок, новые - в конец
  nodeOff?: Record<string, boolean> // выключенные узлы подписки (имя -> true)
  tunName?: string
  source?: string
  probeHost?: string
  probeV6?: ProbeConfig | null
  probeType?: string
  checkIntervalSec?: number
  failThreshold?: number
  cooldownMin?: number
  fallback?: string
  keepalive?: number
  maxRttMs?: number
  keeneticSlot?: string
  openwrtProto?: string
  magitrickleGroupID?: string
  engineDetour?: string
  updateInt?: number
  updateIntervalH?: number
  // источник Amnezia: доступные локации у gateway (легаси updateSpAmneziaCountry)
  amnezia?: {
    country?: string
    countries?: { code: string; name?: string; protocols?: string[] }[]
  }
  // генератор WARP (77-док): параметры пула - кнопка «Генерация нового
  // конфига» в карточке добавляет конфиг с теми же параметрами
  warp?: {
    mode: string // random | fixed
    endpoint?: string
    sites?: string[]
    subnets?: string[] // разрешённые подсети (AllowedIPs), не домены
  }
  // умный каскад (86-док): при блокировке пула трафик заворачивается
  // через первый живой пул via, с возвратом по интервалу/расписанию/кнопке
  smartCascade?: SmartCascadeSettings
  // исключения пула (94-док): адреса, которые этот пул не обрабатывает;
  // общий список на все пулы - GET/PUT /excludes (страница правил)
  excludes?: string[]
}

export interface SmartCascadeSettings {
  via?: string[] // пулы запасного пути в порядке приоритета
  // когда включать: fails - после triggerFails отказов подряд активного
  // конфига (тот же конфиг сразу пробуется через Via); exhaust (пусто) -
  // после перебора всех конфигов пула
  triggerMode?: string
  triggerFails?: number // для fails, 0 = 3
  return?: {
    mode?: string // interval | schedule | manual (пусто = schedule 03:00)
    intervalH?: number // для interval, 0 = 6
    timeOfDay?: string[] // для schedule, "HH:MM"
  }
  minDwellMin?: number // антифлап: минут в состоянии до авто-возврата, 0 = 10
}

// зеркало автомата умного каскада (PoolView.smart, /status)
export interface SmartCascadeState {
  on?: boolean
  via?: string // активный запасной пул
  group?: string // id служебной группы каскада
  since?: string
  nextCheck?: string
  lastDetail?: string
  ensureErr?: string // служебная группа не создалась (MT недоступен?)
}

export interface ConfigView {
  file: string
  original?: string
  endpoint?: string
  enabled: boolean
  coolForSec?: number
  conflict?: string
  awg?: string // plain | awg2 | awg3 - какие кнопки скачивания показывать
  awgVer?: string // wg | awg2.0 | awg3.0 | awg3.1 - жёлтый чип у имени конфига
  addresses?: string[] // локальные v4+v6 конфига: перенумерация мультипула (120-док)
}

export interface PremiumCountry {
  code: string
  name: string
}

export interface PremiumView {
  imported: boolean
  country?: string
  countries: PremiumCountry[]
  pending?: boolean
}

export interface ProtoBadge {
  label: string
  kind: string // awg3 | awg | wg | proxy
  count: number
}

export interface PoolView {
  name: string
  platform: string
  device: string
  slot?: string
  mode: string // up | down | ...
  activeFile: string
  activeEndpoint: string
  lastResult: string
  lastError: string
  // структурированный итог той же пробы (время - unix-сек)
  probeOk?: boolean | null
  probeMs?: number
  probeAt?: number
  rotations: number
  disabled: boolean
  consecFails: number
  refreshFails?: number
  lastRefreshErr?: string
  subRefreshAt?: string
  smart?: SmartCascadeState | null
  settings: PoolSettings
  configs: ConfigView[]
  premium: PremiumView
  protos: ProtoBadge[]
  free?: boolean
  // цель фоллбека «pool:имя»/«iface:устройство» не существует (аудит 12.11)
  fallbackDead?: boolean
}

export interface Status {
  version: string
  platform: string
  backendName: string
  authEnabled: boolean
  nativeAWG3: boolean
  mtSources: boolean
  // функционал исключений выключен (95-док, слово владельца 30.10):
  // UI гасит блоки исключений плашкой и disabled-кнопками
  excludesDisabled?: boolean
  pools: PoolView[]
  engine?: EngineInfo
  // ядра движков (88-док): singbox (копия engine) и mihomo;
  // available=false - ядро не установлено
  engines?: Record<string, EngineInfo>
}

// GET /magitrickle: шапке нужен только available (легаси MTState);
// groups читает карточка групп, здесь зеркалим как неизвестное
export interface MagitrickleRes {
  available: boolean
  error?: string
  groups?: unknown[]
}

// GET /dns/probe: проба одного DNS-уровня канарейкой (63-док).
// verdict: clean | spoof | noanswer | error
// ip - нога сервиса, которая ответила (перебор Level.IPs, Фаза E)
export interface DnsProbeRow {
  level: string
  kind: 'udp' | 'dot' | 'doh' | string
  server: string
  verdict: 'clean' | 'spoof' | 'noanswer' | 'error' | string
  canonical: number
  total: number
  ms: number
  ip?: string
  detail?: string
}

// свой сервер карточки «Проверка DNS и сети» (GET/PUT /dns/probe/servers):
// kind udp - обычный DNS (host:port), dot - tls://host[:853],
// doh - https://host/dns-query
export interface DnsProbeServer {
  name: string
  kind: 'udp' | 'dot' | 'doh' | string
  server: string
}

// GET /dns/keenetic/own: собственные DNS-серверы Keenetic из
// running-config (только просмотр, 71-док; вердикты - GET /dns/probe)
export interface KeeneticOwn {
  doh: { uri: string; format?: string }[]
  dot: { address: string; port?: string; sni?: string }[]
  udp: { interface: string; servers: string[] }[]
  v6?: { interface: string; servers: string[] }[]
  // контролька «DNS роутера завязан на туннели» (кейс 17.11): nil -
  // вердикта нет (есть незаинтерфейсный upstream или апстримов нет)
  tunnelDep?: {
    dependent: boolean
    tunnels: { interface: string; up: boolean; servers: number }[]
  }
}

// GET/PUT /dns/keenetic/dns: режим «DNS самого роутера» (98-док). По
// явному согласию mawg пишет в ndm одну запись ip name-server
// (страховочный сервер или MT:3553); applied - что записано (аргументы
// RCI после "ip name-server"), по ней же рестор.
export interface KeeneticDNSState {
  mode: 'off' | 'spare' | 'mt' | ''
  spare?: string
  iface?: string
  applied?: string
  live: boolean
  // глобальный перехват ndm (system profile): весь :53 отвечает Keenetic
  intercept: boolean
}

// GET/PUT /dns/managed: «маршрутизация DNS» (115-док, слово владельца
// 09.11 второе). Суть MagiTrickle - ловить запросы и вести по ним трафик -
// не отключается никогда (MT_DNSOR живёт в обоих положениях). routing:
// null/true = MT сам отвечает на запросы (каскад «Резервных серверов»,
// зоны); false = отвечает резолвер роутера: апстримы форка подменены на
// 127.0.0.1:53, зоны форка приостановлены, доменные группы продолжают
// наполняться, наблюдение (пробы/статусы) живёт.
export interface DnsRoutingState {
  routing: boolean | null
  mtFlavor?: string
  remap53: boolean
  platform: 'openwrt' | 'keenetic'
}

// GET /dns/state: состояние DNS-стека роутера (46-док §3).
// platform: "openwrt" - полный разрез (dnsmasq/кэш/перенаправление);
// "keenetic" - только перехват MT_DNSOR + апстримы MT (71-док: свои
// серверы Keenetic панель не трогает), dnsmasq нулевой.
export interface DnsState {
  platform: 'openwrt' | 'keenetic'
  dnsmasq: {
    servers: string[]
    inMT: boolean
    noresolv: boolean
    cacheSize?: number
    strict: boolean
  }
  mt: {
    upstream: string
    upstreams?: string[]
    remap53: boolean
  }
  // собственные IPv4 роутера (петлезащита upstream: адрес dnsmasq
  // на собственном IP при dnsmasq.inMT замыкает петлю)
  self?: string[]
}

// GET /dns/upstreams: живой стейт каскада апстримов dns-proxy MT
// (форк rev8+, 64-док §6). capable=false - MT старой ревизии: статус и
// редактор недоступны, апстримы видны в /dns/state из config.yaml.
export interface DnsUpstream {
  address: string
  alive: boolean
  active: boolean
  fails: number
  oks: number
  lastSwap: string
  reason?: string
}

export interface DnsUpstreamsState {
  available: boolean
  health: {
    enabled: boolean
    interval: string
    timeout: string
    failCycles: number
    restoreCycles: number
    restoreGap: string
  }
  upstreams: DnsUpstream[]
}

export interface DnsUpstreamsRes {
  capable: boolean
  // форк rev14+: можно править политику автопроверки (health) из панели;
  // отсутствует/ложь - редактор политики скрыт (старый форк)
  healthCapable?: boolean
  state?: DnsUpstreamsState
  // хосты страховых серверов, дописанных самолечением (dnsheal.go):
  // панель помечает такие записи «страховая»; при ручной правке списка
  // маркер пересекается с новым списком
  auto?: string[]
}

// Политика каскада DNS (46-док §3, 66-док): уровни L1-L5 mawg компонирует
// в порядок апстримов MT (один PUT в форк); гистерезис переключений -
// в форке (канарейка K/M/restoreGap).
export interface DnsCascadePolicy {
  enabled: boolean
  primary?: string[] // L1: основные (host[:port]); с tunnel - L2 через пул
  tunnel?: string // пул для пресета dns-tunnel; пусто - основные напрямую
  fallback?: string[] // L3: запасные напрямую
  yandex?: boolean // L4: 77.88.8.8
  provider?: boolean // L5: DNS провайдера (resolv.conf.auto, срез при применении)
}

export interface DnsPolicyRes {
  capable: boolean
  dohCapable?: boolean // MT rev11+: уровни DoT (tls://) и DoH (https://)
  policy: DnsCascadePolicy
  composed?: string[] // порядок из сохранённой политики
  active?: string[] // живой порядок апстримов MT
  tunnelGroup?: { id?: string; interface?: string }
}

// Зонный DNS (80-док, форк rev13): доменная зона -> свои упорядоченные
// DNS-серверы, путь до них - через пул (группа dnszone-*, заводится
// применением). FallbackOpen=false = fail-closed: все серверы зоны
// недоступны - зона молчит (SERVFAIL), имена не утекают в общий DNS.
export interface DnsZone {
  id: string
  zone: string
  upstreams: string[]
  pool?: string
  fallbackOpen?: boolean
  enable: boolean
  // пути зоны нет: пул/iface-устройство исчез (аудит 12.11)
  poolDead?: boolean
}

export interface DnsZonesRes {
  capable: boolean
  zones: DnsZone[]
  live?: {
    available: boolean
    zones: { zone: string; fallback: boolean; upstreams: DnsUpstream[] }[]
  }
  warnings?: string[]
}

// проба здоровья (store.ProbeConfig): цель - публичный IPv4 или http(s) URL;
// PUT с target:'' = убрать проверку (бэкенд превращает в nil)
export interface ProbeConfig {
  type: string // http | icmp
  target: string
  maxRttMs?: number
}

export interface IfaceInfo {
  device: string
  slot?: string
  description?: string
  mode: string // managed | external | hidden
  pool?: string
  linkUp: boolean
  connected: boolean
  handshakeAgo: number
  probe?: ProbeConfig | null
  probeStatus?: string
  probeV6?: ProbeConfig | null
  probeV6Status?: string
  // итог пробы ПУЛА (managed-строки): те же данные, что в карточке пула
  probeOk?: boolean | null
  probeMs?: number
  probeAt?: number
}

export interface WanProbeInfo {
  enabled: boolean
  probe?: ProbeConfig | null
}

// --- события/система ---

export interface AppEvent {
  time: string
  pool: string
  kind: string
  message: string
}

export interface SystemItem {
  id: string
  title: string
  installed: boolean
  version: string
  action?: string
  actionLabel?: string
  flavors?: string[]
  confirm?: string
  requiresReboot?: boolean
  note?: string
  statusText?: string
  // источник установленного ядра sing-box (lx|extended|upstream) - диалог
  // установки предвыбирает его
  source?: string
  // для замены ядра: сколько займёт копия старого и сколько свободно
  backupBytes?: number
  freeBytes?: number
}

// STATUS.engine: движок sing-box (зеркало internal/web/server.go)
export interface TunInfo {
  pool?: string
  name?: string
  nodes?: number
  disabled?: boolean
  probePort?: number
  [key: string]: unknown
}

export interface EngineInfo {
  // available = «ядро установлено» (бинарь на месте); ready=false - оно
  // установлено, но не отвечает на запрос версии (на роутере без памяти
  // version-зонд убивает OOM): в выбор движка не входит, «отсутствующим»
  // не считается
  available?: boolean
  ready?: boolean
  running?: boolean
  api?: boolean
  version?: string
  mode?: string
  fragment?: string
  cacheFile?: string
  tuns?: TunInfo[]
  [key: string]: unknown
}

// POST /cores/binary (фаза analyze): что загрузил пользователь - детект
// панели (sing-box/mihomo по ELF+version, пакет MT по .ipk/.apk)
export interface UploadAnalyzeRes {
  ok: boolean
  error?: string
  kind?: 'singbox' | 'mihomo' | 'magitrickle'
  label?: string // «ядро sing-box 1.14.4-lx.30» / «пакет MagiTrickle (…)»
  version?: string
  arch?: string
  routerArch?: string
  needsBackup?: boolean
  hint?: string
}

// POST /system/install: вывод установки (легаси showResult)
export interface InstallRes {
  ok: boolean
  output?: string
  error?: string
  // ядро sing-box: источник установки - диалог показывает «источник: ...»
  source?: string
  sourceTitle?: string
}

// ядро VPN для карточки «Ядра VPN» (GET /cores): lifecycle-менеджмент
export interface CoreInfo {
  id: string
  title: string
  installed: boolean
  version?: string
  lx?: boolean
  extended?: boolean
  source?: string // источник сборки sing-box: lx | extended | upstream
  mode?: string // own | shared
  running: boolean
  autostart: boolean
  autostartNote?: string
  managedByMawg: boolean
  disabled: boolean
  note?: string
  lastError?: string // причина последнего неудачного старта (112-док 3.6)
  caps: { start: boolean; stop: boolean; enable: boolean; disable: boolean; uninstall: boolean; install?: boolean }
}

export interface SystemCheckRes {
  platform: string
  items: SystemItem[]
}

// ===== sniq: SNI-помощник (126-док, зеркало internal/web/sniq.go) =====

// GET /sniq/status: счётчики демона (GET /stats sniq без изменений имён)
export interface SniqStats {
  version: string
  uptime_s: number
  packets: number
  kernel_drops: number
  observations: number
  table: { names: number; addresses: number; memory: number }
  flows: { memory: number }
}

export interface SniqStatus {
  installed: boolean
  managed: boolean // ставила панель (маркер): обновлять/удалять можно
  enabled: boolean // синк адресов в группы включён
  healthy: boolean
  running?: boolean
  version: string
  url: string
  tokenConfigured: boolean
  // суффикс релизных архивов sniq для архитектуры этого роутера
  // (linux-mipsel, ...): подсказка «Загрузить архив» называет точный файл
  arch?: string
  stats?: SniqStats
  learned?: { groups: Record<string, number>; total: number }
  lastError?: string
  lastOk?: string
}

// GET /sniq/releases: последний релиз GitHub под архитектуру роутера
export interface SniqReleases {
  tag: string
  arch: string
  archDetail: string
  asset: { name: string; url: string; size: number } | null
  current: string
  updateAvailable?: boolean
}

// PUT /sniq/settings
export interface SniqSettingsRes {
  enabled: boolean
  url: string
  tokenConfigured: boolean
}

// GET /cores/singbox/sources: источники установки ядра sing-box
export interface SingboxSourceInfo {
  id: string
  title: string
  note: string
  latest?: string
  upx: boolean
  available: boolean
  error?: string
}

// один файл релиза (прямая ссылка)
export interface AssetLink {
  asset: string
  url: string
  size?: number
}

// GET /cores/downloads: сборки движков ПОД ЭТОТ роутер (112-док 4.1):
// одна рекомендованная сборка sing-box (остальные - в singboxAlt),
// у каждой - обычный бинарь и сжатый профиль, когда источник его делает
export interface CoreDownloadInfo {
  label: string
  plain?: AssetLink
  compact?: AssetLink // сжатая сборка (upx/-compressed): качать и заливать меньше
  note?: string
}

export interface CoreDownloadsRes {
  arch: string
  singbox: CoreDownloadInfo[]
  singboxAlt: CoreDownloadInfo[]
  mihomo: CoreDownloadInfo[]
  magitrickle: CoreDownloadInfo[]
}

// GET /system/engines: диагностика движков (112-док 3.7)
export interface EngineDiagInfo {
  id: string
  running: boolean
  version?: string
  pid?: number
  startedAt?: string
  lastError?: string
  logPath?: string
  logTail?: string[]
  note?: string
}

export interface EnginesDiagRes {
  engines: EngineDiagInfo[]
  mt: EngineDiagInfo
}

export interface UpdateInfo {
  current: string
  latest: string
  update: boolean
  url?: string
  error?: string
}

// GET /system/update/manual-info: какой файл релиза качать этому роутеру
// (без GitHub - подсказка нужна и когда с роутера его нет)
export interface ManualUpdateInfo {
  current: string
  arch: string
  archDetail?: string
  assetName: string
  releasesURL: string
}

// POST /system/update/upload (фаза проверки загруженного бинаря)
export interface ManualUploadAnalyze {
  ok: boolean
  error?: string
  version?: string
  current?: string
  relation?: 'same' | 'newer' | 'older'
  sizeBytes?: number
  arch?: string
}

export interface LanClient {
  ip: string
  mac?: string
  name?: string
}

// --- пулы: создание/действия ---

export interface Captcha {
  id: string
  image: string
  hint?: string
}

export interface SourcePlan {
  pool?: string
  premium?: boolean
  tun?: string
  applied?: number
  added?: number
  probeOk?: boolean
  probeMs?: number
  duplicates?: string[]
  skipped?: string[]
  warnings?: string[]
  captchaRequired?: boolean
  captcha?: Captcha
  // узлы, идущие в движок sing-box (легаси renderSourcePlan)
  engine?: { tag: string; type: string }[]
  // выданный конфиг Amnezia (обмен ключа / Free)
  amnezia?: {
    protocol?: string
    serverCountry?: string
    serverCountryName?: string
    maxDevices?: number
    activeDevices?: number
    issuedConfigs?: number
    availableCountries?: { code: string; name?: string }[]
  }
}

// --- наборы интерфейсов (ротация) ---

export interface MemberHealth {
  device: string
  ok: boolean
  note: string
  // результата проверки ещё нет
  pending?: boolean
}

export interface BundleView {
  name: string
  members: string[]
  groups: string[]
  currentMember?: string
  memberDevices: Record<string, string>
  // жив ли участник и почему нет
  memberHealth?: Record<string, MemberHealth>
  // мёртвые ссылки набора: участник/группа, которых больше нет
  issues?: string[]
  // чекер Telegram по группам набора с адресами DC
  tg?: TGGroupView[]
}

// вердикт MTProto-пробы пары (адрес DC, туннель)
export interface TGProbeResult {
  addr: string
  device: string
  verdict: 'alive' | 'closed' | 'timeout' | 'error'
  rttMs: number
  note?: string
  at: string
}

export interface TGMemberVerdict {
  member: string
  device: string
  ok: boolean
  // проба через этого участника ещё не шла
  unknown?: boolean
  results?: TGProbeResult[]
}

export interface TGGroupView {
  groupId: string
  name: string
  device: string
  alive: boolean
  // причина последнего решения чекера
  note?: string
  members: TGMemberVerdict[]
}

// когда участник набора считается живым и гистерезис переключения (GET /mt/bundle-rules)
export interface BundleRules {
  healthSource: 'probe' | 'state'
  failCycles: number
  restoreCycles: number
}

// --- пулы: слоты/разбор ссылок/состав (Ф3.5б) ---

// GET /slots (platform.SlotInfo)
export interface SlotInfo {
  id: string
  device: string
  description: string
  linkUp: boolean
  connected: boolean
  managed: boolean
  address?: string
}

// POST /links/inspect (web/linksapi.go)
export interface LinkInspect {
  error?: string
  native: number
  engine: number
  types?: string[]
  tags?: string[]
  userinfo?: string
  intervalHours?: number
  warnings?: string[]
  amnezia?: {
    serviceType: string
    serviceProtocol: string
  }
}

// GET /pools/{name}/members (web/members.go)
export interface PoolMember {
  name: string
  proto: string
  detail?: string
  endpoint?: string
  active?: boolean
  enabled: boolean
}

// GET /pools/{name}/engine: узлы движкового пула из clash_api движка
// (60-док). mode: "urltest" (авто-лучший пинг) | "selector" (ручной
// выбор); delay - последний успешный замер, мс (0 = не измерен/мёртв).
// type/transport - протокол узла и транспорт (VLESS/grpc; слово
// владельца 2026-10-17: у подключений разнобой - показывать тип).
export interface EngineNode {
  tag: string
  name?: string // ConfName узла: ключ ручного порядка (nodeOrder)
  delay: number
  type?: string
  transport?: string
  off?: boolean // исключён из пула (в конфиг движка не попадает)
}

export interface PoolEngine {
  mode: string
  groupMode?: string // режим по настройкам mawg: urltest | selector | rotate | fallback
  now: string
  nodes: EngineNode[]
}

// GET/PUT /dns/hosts: «Локальные записи» (115-док, слово владельца 09.11
// третье). Своё список (имя + IPv4 и/или IPv6) mawg применяет в резолвер
// роутера: Keenetic - ip host через ndmc (ipv6-половина неприменима -
// ndm не знает ipv6 host, v6Capable=false), OpenWrt - файл
// /etc/hosts.d/mawg из addn-hosts dnsmasq. router - записи резолвера
// роутера как он их хранит; own=true - имя есть в своём списке.
// Проба GET /dns/hosts/probe?name= - запрос через путь устройств
// (dns-proxy MT :3553): то, что реально увидит устройство.
export interface DnsHostEntry {
  name: string
  ipv4?: string
  ipv6?: string
  source: 'ndm' | 'hosts' | 'mawg'
  own: boolean
}

export interface DnsHostRecord {
  id: string
  name: string
  ipv4?: string
  ipv6?: string
}

// mt - таблица статических hosts MagiTrickle (форк rev21+) против «свои +
// записи роутера». MT перехватывает DNS устройств и на имена из таблицы
// отвечает сам, раньше резолвера роутера; таблицу ведёт mawg (таймер,
// правки записей, POST /dns/hosts/resync). capable=false - MT без rev21;
// error - MT не ответил; synced - расхождений нет. Пустые списки
// приходят массивами, не null. changed/removed/added - только в ответе
// resync (сделан PUT, сколько пар убрано и добавлено).
export interface DnsHostsMtRes {
  capable: boolean
  error?: string
  synced: boolean
  count: number
  changed?: boolean
  removed?: number
  added?: number
  // в MT, но адреса нет ни в своём списке, ни у роутера - устаревшая копия
  stale: { name: string; address: string }[]
  // имя в MT есть, у своего списка и роутера его нет
  mtOnly: { name: string; address: string }[]
  // свои/роутер, которых в MT нет
  missing: { name: string; address: string }[]
  // имя есть и у своих, и у роутера с разными адресами одной семьи
  conflicts: { name: string; family: string; own: string; router: string }[]
}

export interface DnsHostsRes {
  platform: 'openwrt' | 'keenetic'
  router: DnsHostEntry[]
  own: DnsHostRecord[]
  v6Capable: boolean
  // старый бинарь отдаёт карточку без таблицы MT
  mt?: DnsHostsMtRes
}

// ответ PUT /dns/hosts и POST /dns/hosts/router: mtError - таблица MT не
// обновилась (список при этом применён и сохранён)
export interface DnsHostsAppliedRes {
  ok: boolean
  own?: DnsHostRecord[]
  mtError?: string
}

export interface DnsHostProbeRes {
  name: string
  // device - путь устройств (dns-proxy MT :3553), router - резолвер
  // роутера (:53, ip host/hosts); разница атрибутирует ответ
  device?: { ipv4?: string[]; ipv6?: string[] }
  router?: { ipv4?: string[]; ipv6?: string[] }
  deviceError?: string
  routerError?: string
  error?: string
}
