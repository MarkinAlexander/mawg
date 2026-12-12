// IP Override (Native Relay, этап 1): типы и шаблон Telegram IPv6.
// Чистая логика - тесты в overrideLogic.test.ts.
//
// Шаблон (§10 ТЗ): соответствия адресов Telegram его дата-центров
// IPv6-адресам в исходном порядке; после применения редактируется
// как обычные правила. Специфичная логика Telegram в relay не
// зашита - это только данные для таблицы пула.
// Разбор JSON sing-box делает сервер (POST /override/import):
// валидация параметров и конфликтов - на бэкенде.

export interface OverrideRule {
  on?: boolean;
  sources: string[];
  target: string;
}

export interface RelaySnapshot {
  running: boolean;
  port: number;
  active: number;
  ok: number;
  failed: number;
  pools?: string[];
  lastError?: string;
}

export interface V6Status {
  ok: boolean;
  detail?: string;
  at?: string;
}

export interface OverrideState {
  enabled: boolean;
  rules: OverrideRule[];
  relay?: RelaySnapshot;
  ipv6?: V6Status;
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