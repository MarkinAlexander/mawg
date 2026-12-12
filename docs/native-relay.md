# MAWG Native Relay и IP Override

Этап 1 реализован (тестируемая бета). Этапы 2–4 — архитектурный ориентир,
в коде не реализованы намеренно (слово владельца: «Не реализовывать их
заранее»).

## 1. Что делает механизм

Прозрачное проксирование TCP-соединений через существующие нативные
WireGuard/AmneziaWG-интерфейсы пулов MAWG с подменой адреса назначения
(IP Override). Целевой сценарий — IPv4-соединения Telegram на IPv6-адреса
его дата-центров через нативный WARP-пул.

Ограничения из ТЗ соблюдаются: без sing-box/mihomo для этой
функциональности, без отдельного процесса и TUN-интерфейсов, без
userspace WG/AWG, без тяжёлых зависимостей (только stdlib + BusyBox
утилиты роутера). Через userspace проходит только трафик, которому
нужна подмена; остальная маршрутизация остаётся нативной.

## 2. Компоненты

```text
                 Netfilter (REDIRECT)
                      │
           Перехваченное соединение
                      ▼
            TCP relay (internal/relay/server.go)
                      │  SO_ORIGINAL_DST (getsockopt 80)
                      ▼
            Destination Resolver (resolver.go)
            StaticResolver: таблица правил пулов
            fail closed: нет правила - соединения нет
                      │
        адрес назначения + пул
                      ▼
            исходящий dial через SO_BINDTODEVICE
            (dial_linux.go; 386 - socketcall-вариант)
```

| Файл | Ответственность |
|---|---|
| `internal/relay/server.go` | TCP listener на `0.0.0.0:RelayPort` (по умолчанию 9050), `maxConns = 512`, `dialTimeout = 10s`, счётчики active/ok/failed, keepalive 2 мин |
| `internal/relay/resolver.go` | `StaticResolver` (атомарный снапшот), `CompileRules`, `ParseSource` (IPv4/IPv4-CIDR; IPv6-источники отклоняются), `ParseTarget` (IPv4/IPv6), `ErrNoRule` |
| `internal/relay/interceptor.go` | `InterceptSpec` (источник + порт), `CompileIntercept` — объединение источников активных пулов |
| `internal/relay/interceptor_keenetic.go` | цепочка `MAWG_OVERRIDE` в nat-таблице, jump `-I PREROUTING 1`, правила REDIRECT, diff через `-C`/`-A`/`-D` |
| `internal/relay/interceptor_openwrt.go` | генерация nft-скрипта (`type nat hook prerouting priority dstnat`, правила `ip saddr <сегмент> ip daddr <цель> meta l4proto tcp redirect to :<порт>`); снос таблицы перед созданием (`nft -f` дописывает правила, а не заменяет цепочку), канонический diff без полной маски |
| `internal/relay/routes.go` | `RouteSync`: per-target маршруты `/32`|`/128 dev <iface>` в main-таблице, идемпотентный diff |
| `internal/relay/manager.go` | жизненный цикл: store → resolver → server → interceptor → routes; `Sync()` однопоточен, housekeeping раз в 60 с (diff без изменений = ни одной команды), `ProbeV6` (кэш 2 мин), `CheckOverrideConflicts` |
| `internal/relay/dial_linux.go`, `dial_other.go`, `getsockopt_*.go` | платформенный dial: `SO_BINDTODEVICE` + `SO_ORIGINAL_DST`; 386 — через socketcall (нет прямого syscall) |

## 3. Ключевые решения и эмпирика

- **Перехват в начале PREROUTING.** Live-проверка KeeneticOS 5.2 Beta 1:
  правило REDIRECT в конце nat-цепочки не матчится (0 пакетов — verdict
  цепочки NDM/MagiTrickle), в позиции 1 срабатывает. Отсюда `-I PREROUTING 1`.
- **Per-target маршруты обязательны.** Live-проверка: маршруты WG-пулов
  живут только в policy-таблицах MagiTrickle (fwmark); relay звонит без
  метки, `SO_BINDTODEVICE` маршрут не создаёт — без `/32|/128 dev <iface>`
  в main-таблице dial получил бы ENETUNREACH.
- **Relay слушает `0.0.0.0`**, не только loopback: Keenetic REDIRECT
  доставляет на адрес приёмлемого интерфейса (подтверждено live).
- **Fail closed.** Адрес вне таблицы подмены отклоняется
  (`ErrNoRule`); неявного выхода в WAN нет.
- **Исходящий интерфейс — `SO_BINDTODEVICE`**, не fwmark: правило
  привязано к пулу напрямую, не зависит от маркировок MT.
- **Дифф вместо пересоздания.** Housekeeping раз в 60 с сравнивает
  желаемое и текущее состояние; без изменений не выполняется ни одной
  команды (нагрузка на маломощных роутерах).
- **Переживает перезагрузку и ротацию.** Правила восстанавливаются
  housekeeping-синком из store; отключение IP Override снимает созданные
  правила и маршруты (`RouteSync.Clear`).

## 4. Модель данных и API

Правила — per-pool настройка: `PoolSettings.Override`
(`{Enabled, Rules[]}`), `OverrideRule{On *bool (nil = включено),
Sources []string, Target string}`. Порядок правил значим: первое
подходящее активное правило побеждает. Порт relay — глобальный
`Settings.RelayPort` (по умолчанию 9050).

Веб-API (`internal/web/override.go`):

- `GET /api/v1/pools/{name}/override` — правила + статус relay + IPv6-проба;
- `PUT /api/v1/pools/{name}/override` — сохранить и применить (валидация
  адресов и конфликтов источников между пулами до сохранения; ошибка
  применения возвращается отдельным полем — правила уже сохранены);
- `POST /api/v1/pools/{name}/override/import` — JSON sing-box
  route-options (`ip_cidr` + `override_address`); неподдерживаемые
  параметры и действия отклоняются, не игнорируются;
- `POST /api/v1/pools/{name}/override/probe` — свежая IPv6-проба пула;
- `GET /api/v1/relay/status` — счётчики и состояние.

UI: секция «IP Override» в диалоге настроек пула
(`PoolOverrideSection.vue`, только для нативных пулов): таблица правил с
порядком, шаблон Telegram IPv6 (`overrideLogic.ts`), импорт JSON,
статус relay и IPv6.

## 5. IPv6 в нативных WG/AWG (этап A)

- `warp.BuildConfig` принимает `addressV6`; при наличии v6-адреса
  AllowedIPs включает `::/0` (полный туннель).
- Keenetic: `addressSteps` применяет `interface <slot> ipv6 address
  <cidr>` и peer `allow-ips ::/0` (NDM-команды проверены live на
  5.2 Beta 1, включая идемпотентное `no ipv6 address`).
- OpenWrt: Apply уже перебирает `cfg.Addresses` и `Peer.AllowedIPs` —
  правок не потребовалось.
- Обратная совместимость: IPv4-only конфиги и регистрации не меняют
  поведение.

## 6. Платформенные ограничения

- **Keenetic**: BusyBox iptables (xtables-multi), бинарь `nft`
  отсутствует — перехват только iptables. busybox sleep целочисленный,
  pkill отсутствует.
- **OpenWrt**: fw4/nft; перехват проверен live на OpenWrt 25.12.4
  (mediatek/filogic, ядро 6.12): `redirect` в nft подменяет назначение
  на адрес приёмлемого интерфейса (как и iptables на Keenetic),
  `SO_ORIGINAL_DST` возвращает оригинальный адрес перенаправленного
  соединения. Эмпирика, выявленная live-тестом: цепочка для redirect
  обязана быть `type nat` (`type filter` отклоняет «Not supported»);
  протокол выбирается `meta l4proto tcp` («tcp redirect» - синтаксическая
  ошибка); `nft -f -` дописывает правила в существующую цепочку, а не
  заменяет её (потребовался снос таблицы перед созданием); `nft list`
  не показывает полную маску /32 (diff требует канонической формы
  адресов, иначе housekeeping пересобирает таблицу каждый тик).
- **386 (x86)**: нет прямого `getsockopt` syscall — через socketcall
  (`getsockopt_386.go`).
- **MIPS**: softfloat-сборки в CI; relay рассчитан на слабое железо
  (дифф-синк, один поток применения, предел соединений).
- Проверено live: Keenetic 5.2 Beta 1 (aarch64, ядро 4.9-ndm-5) -
  REDIRECT и маршруты; OpenWrt 25.12.4 (aarch64, ядро 6.12) - полный
  сквозной цикл: перехват nft redirect → relay `0.0.0.0:9050` →
  `SO_ORIGINAL_DST` → резолв → `SO_BINDTODEVICE` через AmneziaWG-пул →
  HTTPS 200 через туннель (клиент в LAN-сегменте br-lan). Включая
  отключение (снятие таблицы/маршрутов/listener) и восстановление
  после перезапуска демона.

## 7. План этапов 2–4 (не реализовано)

### Этап 2 — UDP relay

Прозрачное проксирование UDP (QUIC и прочее) тем же перехватом
(`nat ... -p udp --redirect` / nft redirect), определением адреса
назначения (`SO_ORIGINAL_DST` работает и для UDP-ассоциаций conntrack)
и исходящим `SO_BINDTODEVICE`. Отличия от TCP: сессии вместо
соединений (нужен таймаут простоя и лимит UDP-сессий), lack of
handshake (ошибка dial не видна клиенту — только таймаут).
Механизмы resolver'а и маршрутов переиспользуются без изменений.

### Этап 3 — FakeIP

Выдача виртуальных адресов средствами MagiTrickle; таблица
соответствий FakeIP ↔ домен; определение реального адреса назначения
вrelay по имени домена из DNS-прокси MT. DestinationResolver
расширяется вторым реализатором (FakeIPResolver) рядом со
StaticResolver — интерфейс резолвера уже выделен. Жизненный цикл
виртуальных адресов — зона ответственности MT, relay только
читает таблицу.

### Этап 4 — Выборочный FakeIP

Включение FakeIP для отдельных групп MagiTrickle: правило «группа →
FakeIP-диапазон» в настройках MT, интеграция с существующими правилами,
пулами и наборами интерфейсов. Остальные группы сохраняют обычную
маршрутизацию. Relay не меняется: для него FakeIP — просто ещё один
источник правил резолвера.

## 8. Тесты

`internal/relay/relay_test.go`: парсинг источников/целей, компиляция
правил, резолвер (fail closed), Keenetic-перехватчик (diff,
идемпотентность, `-C`-заглушка), nft-скрипт OpenWrt (точная выдача),
TCP relay (эхо через net.Pipe, отказ без правила), менеджер (жизненный
цикл Sync, снятие маршрутов при отключении, конфликты источников).
Платформенный код — под build-тегами (`linux`/`!linux`,
`linux && !386`/`linux && 386`): механика relay тестируется на любой ОС.
UI: `overrideLogic.test.ts` (шаблон Telegram). Кросс-сборка: вся матрица
CI (mips, mipsle, arm GOARM=5, arm64, 386, amd64, riscv64).