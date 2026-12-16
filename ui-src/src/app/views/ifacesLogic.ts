// Чистая логика карточки «Интерфейсы» + WAN-пробы - порт функций легаси
// panel.js (PROBE_DEFAULTS 809, probeTypeOf 810, wireProbeSwitch 822,
// probeStatusBadge 276) для юнит-тестов без DOM.

export const PROBE_DEFAULTS: Record<string, string> = {
  http: 'http://www.gstatic.com/generate_204',
  icmp: '1.1.1.1',
};

// дефолты отдельной IPv6-пробы (слово владельца 16.12.2026: цель - либо
// айпишник, либо сайт по AAAA; icmp-дефолт - anycast-DNS Cloudflare,
// отвечает по v6 из любой сети, тот же адрес - авто-цель бэкенда)
export const PROBE_V6_DEFAULTS: Record<string, string> = {
  http: 'http://www.google.com/',
  icmp: '2606:4700:4700::1111',
};

export function probeTypeOf(target: string): 'http' | 'icmp' {
  return /^https?:\/\//.test(target) ? 'http' : 'icmp';
}

// смена типа пробы (легаси wireProbeSwitch): пустое значение и дефолт
// своего типа заменяются дефолтом нового, пользовательское остаётся.
// placeholder у поля всегда дефолт нового типа.
export function targetOnTypeChange(current: string, newType: string): string {
  const cur = current.trim();
  const curType = probeTypeOf(cur);
  if (!cur || cur === PROBE_DEFAULTS[curType]) return PROBE_DEFAULTS[newType] || '';
  return current;
}

// разбор probeStatus (легаси probeStatusBadge): короткий вердикт в строке,
// развёрнутая причина ошибки из скобок - по клику, иначе длинный
// dial tcp... растягивает карточку на полэкрана
export function probeBadgeOf(
  st: string,
): { short: string; detail: string; ok: boolean } {
  const ok = st.startsWith('проба: ок');
  if (ok || !st.includes('(')) return { short: st, detail: '', ok };
  const short = st.slice(0, st.indexOf('(')).trim();
  const detail = st.slice(st.indexOf('(') + 1).replace(/\)$/, '');
  return { short, detail, ok };
}

// плашка пробы ПУЛА в managed-строке - тем же видом и в том же месте,
// что и у внешних интерфейсов (слово владельца: «чтоб прям плашкой, а
// не чипом ok»): вердикт из probeOk, мс из probeMs (та же единственная
// проба, что в карточке пула); развёрнутая причина из скобок - по клику
export function poolProbeBadge(
  it: { probeOk?: boolean | null; probeMs?: number; probeStatus?: string },
): { short: string; detail: string; ok: boolean } | null {
  if (it.probeOk === undefined || it.probeOk === null) return null;
  const st = (it.probeStatus || '').trim();
  const detail = st.includes('(') ? st.slice(st.indexOf('(') + 1).replace(/\)$/, '') : '';
  if (!it.probeOk) {
    return { short: 'проба: не прошла', detail, ok: false };
  }
  const ms = it.probeMs || 0;
  return { short: ms > 0 ? `проба: ок ${ms}мс` : 'проба: ок', detail, ok: true };
}

export function ipv6BadgeOf(status: string): { short: string; variant: 'ok' | 'err' | 'muted' } {
  switch (status) {
    case 'not_configured': return { short: 'IPv6 не настроен', variant: 'muted' };
    case 'probe_not_configured': return { short: 'IPv6-проба не настроена', variant: 'muted' };
    case 'not_checked': return { short: 'IPv6 не проверен', variant: 'muted' };
    case 'no_route': return { short: 'нет IPv6-маршрута', variant: 'err' };
    case 'unreachable': return { short: 'IPv6-цель недоступна', variant: 'err' };
    case 'ok': return { short: 'IPv6 работает', variant: 'ok' };
    case 'checking': return { short: 'IPv6 проверяется', variant: 'muted' };
    default: return { short: 'IPv6: неизвестно', variant: 'muted' };
  }
}
