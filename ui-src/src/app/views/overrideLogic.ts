// IP Override (Native Relay): типы и шаблон Telegram IPv6.
// Чистая логика - тесты в overrideLogic.test.ts.
//
// Исполнительная часть перенесена в MagiTrickle (форк rev27+): правила
// живут в модели группы MT (Group.ipOverride), панель только управляет
// через /mt/groups/{id}/override. Здесь - только данные шаблона и тип
// правила; разбор JSON sing-box делает сервер (POST .../override/import):
// валидация параметров - на бэкенде (MAWG быстро + MT авторитетно).
//
// Шаблон (§10 ТЗ): соответствия адресов Telegram его дата-центров
// IPv6-адресам в исходном порядке; после применения редактируется
// как обычные правила. Специфичная логика Telegram в relay не
// зашита - это только данные для таблицы группы.

export interface OverrideRule {
  on?: boolean;
  sources: string[];
  target: string;
}

interface OrdinaryRule {
  type: string;
  rule: string;
  enable?: boolean;
}

function parseIPv4Cidr(value: string): { network: number; prefix: number } | null {
  const parts = value.trim().split('/');
  if (parts.length > 2 || !/^\d+(?:\.\d+){3}$/.test(parts[0])) return null;
  const octets = parts[0].split('.').map(Number);
  if (octets.some((n) => n > 255)) return null;
  const prefix = parts.length === 2 ? Number(parts[1]) : 32;
  if (!Number.isInteger(prefix) || prefix < 0 || prefix > 32) return null;
  const ip = (((octets[0] * 256 + octets[1]) * 256 + octets[2]) * 256 + octets[3]) >>> 0;
  const mask = prefix === 0 ? 0 : (0xffffffff << (32 - prefix)) >>> 0;
  return { network: (ip & mask) >>> 0, prefix };
}

/** True when cover is the same or wider IPv4 network than target. */
export function cidrCovers(cover: string, target: string): boolean {
  const a = parseIPv4Cidr(cover);
  const b = parseIPv4Cidr(target);
  if (!a || !b || a.prefix > b.prefix) return false;
  const mask = a.prefix === 0 ? 0 : (0xffffffff << (32 - a.prefix)) >>> 0;
  return (((b.network & mask) >>> 0) === a.network);
}

export function telegramCoverageGaps(template: OverrideRule[], ordinaryRules: OrdinaryRule[]): string[] {
  const coveredBy = ordinaryRules
    .filter((r) => r.enable !== false && r.type === 'subnet')
    .map((r) => r.rule);
  return [...new Set(template.flatMap((r) => r.sources))]
    .filter((source) => !coveredBy.some((rule) => cidrCovers(rule, source)));
}

function samePrefix(a: string, b: string): boolean {
  return cidrCovers(a, b) && cidrCovers(b, a);
}

function overlaps(a: string, b: string): boolean {
  return cidrCovers(a, b) || cidrCovers(b, a);
}

function sameTarget(a: string, b: string): boolean {
  return a.trim().toLowerCase() === b.trim().toLowerCase();
}

/** Put all standard rows in source order; keep non-template user rows after. */
export function mergeTelegramRules(template: OverrideRule[], existing: OverrideRule[]): OverrideRule[] {
  const rows = template.map((r) => ({ ...r, on: true, sources: [...r.sources] }));
  const rest = existing.flatMap((rule) => {
    const sources = rule.sources.filter((source) => !(rule.on !== false && template.some((row) =>
      sameTarget(row.target, rule.target) && row.sources.some((range) => samePrefix(range, source)),
    )));
    return sources.length ? [{ ...rule, sources }] : [];
  });
  return [...rows, ...rest];
}

/** Find active user rules that overlap template sources with a different target. */
export function telegramOverrideConflicts(template: OverrideRule[], existing: OverrideRule[]): OverrideRule[] {
  return existing.filter((rule) => rule.on !== false && rule.sources.some((source) =>
    template.some((row) => !sameTarget(rule.target, row.target) &&
      row.sources.some((range) => overlaps(source, range))),
  ));
}

export function sameOverrideRules(a: OverrideRule[], b: OverrideRule[]): boolean {
  return a.length === b.length && a.every((r, i) => {
    const other = b[i];
    return r.on !== false === (other.on !== false) && sameTarget(r.target, other.target) &&
      r.sources.length === other.sources.length && r.sources.every((source, j) => samePrefix(source, other.sources[j]));
  });
}

export function telegramTemplate(): OverrideRule[] {
  return [
    { sources: ['149.154.175.100/32'], target: '2001:b28:f23d:f003::a' },
    { sources: ['149.154.175.55/32', '149.154.175.50/32', '149.154.175.54/32'], target: '2001:b28:f23d:f001::a' },
    { sources: ['149.154.167.151/32', '149.154.167.222/32'], target: '2001:67c:4e8:f002::b' },
    { sources: ['149.154.167.91/32', '149.154.167.92/32'], target: '2001:67c:4e8:f004::a' },
    { sources: ['149.154.166.120/32'], target: '2001:67c:4e8:f004::b' },
    { sources: ['149.154.167.41/32', '149.154.167.51/32', '95.161.76.100/32'], target: '2001:67c:4e8:f002::a' },
    { sources: ['91.108.56.185/32', '149.154.171.5/32'], target: '2001:b28:f23f:f005::a' },
    { sources: ['149.154.172.0/22', '91.108.12.0/22'], target: '2001:b28:f23d:f001::a' },
    { sources: ['149.154.164.0/23', '149.154.166.0/24'], target: '2001:67c:4e8:f004::a' },
    {
      sources: ['149.154.160.0/22', '149.154.167.0/24', '91.108.4.0/22', '91.108.8.0/22', '95.161.64.0/20'],
      target: '2001:67c:4e8:f002::a',
    },
    { sources: ['149.154.168.0/22', '91.108.16.0/22', '91.108.56.0/22'], target: '2001:b28:f23f:f005::a' },
  ];
}