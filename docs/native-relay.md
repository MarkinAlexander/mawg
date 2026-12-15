# MAWG Native Relay и IP Override (Control Plane)

Исполнительная часть перенесена в MagiTrickle (Data Plane, ревизия 27+,
ветка `feat/ip-override`). MAWG больше не содержит Native Relay: управление
правилами идёт исключительно через REST API MagiTrickle. Этапы UDP и
FakeIP - архитектурный ориентир, намеренно не реализованы.

## 1. Что делает механизм

Прозрачное проксирование TCP-соединений через существующие нативные
WireGuard/AmneziaWG-интерфейсы с подменой адреса назначения (IP Override).
Целевой сценарий - IPv4-соединения Telegram на IPv6-адреса его дата-центров
через нативный WARP-интерфейс группы.

Ограничения из ТЗ соблюдаются: без sing-box/mihomo для этой
функциональности, без отдельного процесса и TUN-интерфейсов, без
userspace WG/AWG, без тяжёлых зависимостей. Через userspace проходит только
трафик, которому нужна подмена; остальная маршрутизация остаётся нативной.

## 2. Разделение ответственности

```text
        MAWG (Control Plane)                MagiTrickle (Data Plane)
  ┌──────────────────────────────┐      ┌──────────────────────────────┐
  │ настройки групп и правил     │      │ исполнение IP Override:      │
  │ Web UI, импорт JSON,        │ REST │ listener + резолв + dial     │
  │ шаблон Telegram IPv6,       │─────►│ Netfilter-перехват групп,    │
  │ гейт версии MT (rev27+),    │      │ SO_MARK в policy-таблицу     │
  │ ротация/фоллбек, IPv6       │◄─────│ группы, статус и статистика  │
  └──────────────────────────────┘ API └──────────────────────────────┘
```

В MAWG осталось: модель API (`internal/magitrickle/client.go`:
`Group.IpOverride`, `RelayStatusRes`), веб-эндпоинты и валидация
(`internal/web/override.go`), парсер импорта sing-box, шаблон Telegram
(`overrideLogic.ts`), UI-секция (`GroupOverrideSection.vue`), гейт версии
(`IpOverrideSupported`, rev27+), вся IPv6-поддержка WG/AWG, ротация и
фоллбек.

Удалено из MAWG: пакет `internal/relay` (relay, interceptor, RouteSync,
manager), поле `PoolSettings.Override` и `RelayPort`, пуловые эндпоинты
override, `PoolOverrideSection.vue`. Единственный источник истины
конфигурации - модель группы MagiTrickle.

## 3. API

MagiTrickle (Data Plane, rev27+):

- поле `ipOverride` в `PUT /api/v1/groups/{id}`: `{Enabled, Rules[]}`,
  `OverrideRule{On *bool (nil = включено), Sources []string, Target string}`;
  отсутствие поля в запросе старого клиента сохраняет существующую
  конфигурацию (nil-семантика), пустой список правил выключает функцию;
- `GET /api/v1/relay/status` - `{Running, Active, OK, Failed, Groups[{GroupId, Port, Active, OK, Failed, ApplyError}]}`
  (формат `relay.ServerStatus`; суммарные счётчики + по группам, включая
  причину неуспешного применения IP Override);
- порт listener'а стабилен для группы (`relay.DefaultPort = 9050`);
- статус поддержки: `GET /api/v1/version` (`0.8.2-rev27-mawg-dev` и выше).

MAWG (прокси и валидация):

- `GET  /api/v1/mt/groups/{id}/override` - конфигурация группы;
- `PUT  /api/v1/mt/groups/{id}/override` - полная замена (валидация адресов,
  порядка и конфликтов CIDR между группами выполняется до отправки в MT);
  при выключенном autosave запись попадает в общий черновик групп;
- `POST /api/v1/mt/groups/{id}/override/import` - JSON sing-box
  route-options (`ip_cidr` + `override_address`); импорт проходит тот же
  autosave/draft/apply/discard lifecycle; неподдерживаемые параметры и
  некорректные типы действий отклоняются, не игнорируются. `?preview=true`
  проверяет существование группы в текущем черновике/снапшоте и возвращает
  разбор без сохранения;
- `GET  /api/v1/relay/status` - прокси MT;
- `/api/v1/mt/groups` отдаёт `overrideCapable` - UI скрывает функцию на
  старых ревизиях MT (rev26 и ниже отвечают 409 с пояснением, старому API
  поле `ipOverride` не отправляется).

Секция «IP Override» в диалоге настроек группы (`GroupOverrideSection.vue`):
таблица правил с порядком, шаблон Telegram IPv6, импорт JSON, вкл/выкл,
статус relay по группе и причина ошибки применения, если MT её сообщает.
Выключенное состояние сохраняется с таблицей правил; автосохранение и ручной
draft/apply/discard используют общий механизм групп.
Каскадные и блокирующие группы секцию не показывают.

## 4. IPv6 в нативных WG/AWG (остаётся в MAWG)

- `warp.BuildConfig` принимает `addressV6`; `::/0` добавляется только для
  полного туннеля (пустой AllowedIPs или только `0.0.0.0/0`). Выборочные
  AllowedIPs не расширяются автоматически.
- Keenetic: переход dual-stack → IPv4-only очищает прежний IPv6-адрес;
  при Apply существующие WG peers удаляются и заново создаются из актуального
  конфига, что очищает устаревшие IPv6 AllowedIPs. Парсер перебирает все
  валидные IPv6 CIDR, а не только первый `::...` элемент. Множественные
  AllowedIPs на актуальном firmware требуют live-проверки.
- OpenWrt: Apply уже перебирает `cfg.Addresses` и `Peer.AllowedIPs`.
- IPv6-проба переиспользует существующий interface-probe cache/status
  rotator и запускает `ping -6 -I <device>` для IPv6 literal; её статус
  отображается в существующей вкладке интерфейсов. Она не зависит от
  Native Relay или global per-target routes.
- Обратная совместимость: выборочный IPv4-only AllowedIPs и IPv4-only
  регистрации не расширяются до полного туннеля.

## 5. Платформенная эмпирика (унаследовано от прежней реализации MAWG)

Проверки выполнены на прежней (локальной) реализации MAWG; новая
интеграция MagiTrickle переиспользует те же примитивы Netfilter, но
подлежит повторной live-проверке (см. §7).

- **Перехват в начале nat PREROUTING.** Live-проверка KeeneticOS 5.2 Beta 1:
  правило REDIRECT в конце nat-цепочки не матчится (0 пакетов - verdict
  цепочки NDM/MagiTrickle), в позиции 1 срабатывает. В MagiTrickle jump в
  `nat PREROUTING` исполняется позицией 1.
- **REDIRECT доставляет на адрес принимающего интерфейса**, не обязательно
  на loopback - listener relay слушает `0.0.0.0`, не только loopback.
- **Fail closed.** Адрес вне таблицы подмены не перехватывается и
  маршрутизируется обычной политикой победившей группы; relay отклоняет
  прямые подключения без корректного `SO_ORIGINAL_DST`.
- **Исходящие сокеты relay** маркируются `SO_MARK` маркой победившей
  группы и попадают в её policy-таблицу (fwmark netlink-правило);
  повторная классификация исключается RETURN-правилом relay-марки в
  mangle-цепочках групп. Глобальных per-target маршрутов нет.
- **Дифф вместо пересоздания.** Применения идемпотентны; без изменений
  не выполняется ни одной команды (нагрузка на маломощных роутерах).
- **Keenetic**: BusyBox iptables, бинарь `nft` отсутствует; housekeeping
  Netfilter выполняет MagiTrickle (события netfilterd), отдельного
  housekeeping у функции нет.
- **OpenWrt**: fw4/nft; перехват проверен live на OpenWrt 25.12.4
  (mediatek/filogic, ядро 6.12): `redirect` в nft подменяет назначение на
  адрес приёмлемого интерфейса, `SO_ORIGINAL_DST` возвращает оригинальный
  адрес. Цепочка для redirect обязана быть `type nat`; протокол выбирается
  `meta l4proto tcp`; `nft -f -` дописывает правила, а не заменяет
  цепочку.
- **386 (x86)**: нет прямого `getsockopt` syscall - через socketcall
  (`getsockopt_386.go`, перенесён в MagiTrickle).
- **MIPS**: softfloat-сборки; relay рассчитан на слабое железо (лимит
  соединений, отсутствие shell-команд на соединение).

## 6. Миграция

Реализация `feat/ip-override` в пользовательские сборки не попадавала
(ветка не выпускалась), миграция настроек не требуется. Старые ресурсы
(`MAWG_OVERRIDE`, таблица `mawg_override`, per-target маршруты) в
пользовательских системах отсутствуют. Если бы функциональность
использовалась, перенос выполнялся бы вручную: правила из
`PoolSettings.Override` выбирались бы в целевую группу MagiTrickle
(автоматический перенос во все группы запрещён - область действия правил
меняется с глобальной на групповую).

## 7. Проверки

- Юнит-тесты MagiTrickle: парсинг источников/целей, компиляция правил,
  резолвер (fail closed), TCP relay (эхо через net.Pipe, отказ без
  правила), netfilter-интеграция (порядок правил, идемпотентность),
  API-модель группы.
- Юнит-тесты MAWG: парсинг и валидация правил, конфликт CIDR между
  группами, гейт ревизии MT, round-trip PUT/GET, импорт sing-box.
- UI: `overrideLogic.test.ts`, `GroupOverrideSection.test.ts` (coverage
  обычных подсетей, CIDR, конфликтующий broad override, draft/save и toggle).
- Проверено в текущей итерации: `overrideLogic.test.ts` и
  `GroupOverrideSection.test.ts` — 14/14; focused Go override/draft/preview
  tests в `internal/web` — PASS. Добавлена проверка 404 для preview
  неизвестной группы; preview по-прежнему не мутирует группу.
- Ранее выполнялись production build, полный UI suite и кросс-сборка MT для
  mips, mipsle, mips64, 386, arm, arm64, riscv64 и amd64; эти прогоны после
  текущих правок не повторялись.
- **Не выполнено (нужно оборудование/совместимый MT)**: live-проверка новой интеграции
  на Keenetic и OpenWrt (перехват, маршрутизация, перезагрузка, ротация,
  фоллбек, отсутствие утечек в WAN) - до этого функция считается beta.
- Read-only SSH обнаружил Keenetic/NDM на `192.168.1.1`, но там установлен
  MagiTrickle `0.8.2-rev26-mawg-dev`; IP Override требует rev27+. Доступный
  по SSH-ключу OpenWrt не найден (`192.168.10.1` отверг ключ/порт). Бинарники
  не заменялись, настройки и firewall на роутере не менялись.
- Производительность (CPU/RAM/fd/goroutines/throughput/Netfilter count)
  до/после не измерялась; unit-тесты и кросс-сборки не являются hardware benchmark.

## 8. План этапов 2-3 (не реализовано)

### Этап 2 - UDP relay

Прозрачное проксирование UDP (QUIC и прочее) в MagiTrickle: определение
назначения UDP-сессий (не TCP `SO_ORIGINAL_DST`), таймаут простоя, лимит
UDP-сессий, корректная обратная доставка датаграмм. Механизмы резолвера,
маркировки и policy routing переиспользуются; задел - интерфейс
DestinationResolver и контекст соединения с группой.

### Этап 3 - FakeIP

Выдача виртуальных адресов средствами MagiTrickle поверх существующего
DNS-прокси (`dnsRequestHook`/`dnsResponseHook`); таблица соответствий
FakeIP - домен; выборочное включение по группам; relay получает реальный
адрес из DNS-прокси по имени домена. DestinationResolver расширяется
вторым реализатором (FakeIPResolver) - интерфейс уже выделен.