<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import {
  UiBadge,
  UiBanner,
  UiButton,
  UiCard,
  UiDialog,
  UiHelp,
  UiHint,
  UiIcon,
  UiInput,
  UiSelect,
  type UiSelectOption,
  UiSwitch,
} from '../../components/ui'
import { api } from '../../api/client'
import type { IPAllow, LanClient, ManualUpdateInfo } from '../../api/types'
import { useConfirm } from '../../stores/confirm'
import { useServerSettings } from '../../stores/settings'
import { useStatus } from '../../stores/status'
import { useSystem } from '../../stores/system'
import { useToast } from '../../stores/toast'
import { G } from '../glossary'
import { startRestartWait } from '../restartFlow'
import { startUpdateWait } from '../updateFlow'
import { ipValid, lanSubnet24, panelTargetOrigin, subnet24 } from './settingsLogic'

// Настройки панели - паритет легаси-карточки «Настройки» (panel.js 2475-3064)
const srv = useServerSettings();
const { state: status } = useStatus();
const { checkUpdate, upd, mawgManualInfo, uploadMawgBinary, applyMawgBinary } = useSystem();
const { confirm } = useConfirm();
const { push } = useToast();

const addr = ref('0.0.0.0');
const port = ref('8090');
const authOn = ref(false);
const allow = ref<IPAllow[]>([]);
const newAllowed = ref('');
const pristine = ref<{ listenAddr: string; port: number; authOn: boolean } | null>(null);
const needRestart = ref(false);
const clients = ref<LanClient[]>([]);
const devSel = ref('');

function applyServer(): void {
  const d = srv.state.data;
  if (!d) return;
  addr.value = d.listenAddr || '0.0.0.0';
  port.value = String(d.port || 8090);
  authOn.value = d.authEnabled;
  allow.value = (d.allowedIps || []).map((e) => ({ v: e.v, on: e.on !== false }));
  pristine.value = { listenAddr: d.listenAddr || '0.0.0.0', port: d.port || 8090, authOn: d.authEnabled };
  // рассинхрон: конфиг уже на другом порту/адресе, демон работает на старом
  needRestart.value = !!(
    (d.runningPort && +d.port !== +d.runningPort) ||
    (d.runningAddr && d.listenAddr && d.listenAddr !== d.runningAddr)
  );
}

onMounted(async () => {
  try {
    await srv.load();
  } catch {
    return; // легаси молчит при ошибке загрузки настроек
  }
  applyServer();
  api<{ clients?: LanClient[] }>('GET', '/lan/clients')
    .then((r) => {
      clients.value = r.clients || [];
    })
    .catch(() => {});
  void mawgManualInfo().then((m) => {
    manual.value = m;
  });
  api<{ manual?: string; effective?: string }>('GET', '/settings/sub-hwid')
    .then((r) => {
      subHwidManual.value = r.manual || '';
      subHwidEffective.value = r.effective || '';
    })
    .catch(() => {});
});

const dirty = computed(() => {
  if (!pristine.value) return false;
  return (
    (addr.value.trim() || '0.0.0.0') !== pristine.value.listenAddr ||
    +port.value !== pristine.value.port ||
    authOn.value !== pristine.value.authOn
  );
});

const authHint = computed(() =>
  authOn.value
    ? 'Вход по паролю включён. Панель и API закрыты сессией или токеном.'
    : 'ВНИМАНИЕ: авторизация выключена. Панель и API открыты любому, кто достучится до порта. Это небезопасно, если порт доступен из интернета или большой сети. Разрешённые адреса ниже частично компенсируют риск.',
);

// включение авторизации без сохранённой учётки невозможно (легаси 2675)
function onAuthSwitch(v: boolean): void {
  if (v && srv.state.data && !srv.state.data.hasCreds) {
    authOn.value = false;
    push('Нет сохранённой учётки: сначала задайте пароль', true);
    return;
  }
  authOn.value = v;
}

async function save(): Promise<void> {
  const auth = authOn.value;
  // предупреждение - только при выключении РАНЕЕ ВКЛЮЧЁННОЙ; отмена
  // возвращает галку (легаси 2690)
  if (pristine.value?.authOn && !auth) {
    const ok = await confirm({
      title: 'Отключение авторизации',
      text: 'Панель и API будут открыты ЛЮБОМУ, кто достучится до порта. Если порт доступен из интернета или большой сети - это небезопасно. Продолжить?',
      okLabel: 'Отключить',
    });
    if (!ok) {
      authOn.value = true;
      return;
    }
  }
  try {
    const { needRestart: nr } = await srv.save({
      listenAddr: addr.value.trim() || '0.0.0.0',
      port: +port.value,
      allowedIps: allow.value.map((e) => ({ v: e.v, on: e.on })),
      authDisabled: !auth,
    });
    needRestart.value = nr;
    push(nr ? 'Сохранено. Новый адрес/порт вступят в силу после перезапуска демона' : 'Сохранено');
    applyServer();
  } catch (e) {
    push(e instanceof Error ? e.message : String(e), true);
  }
}

// разрешённые адреса: автосохранение каждого изменения
function addNew(): Promise<void> {
  return allowAdd(newAllowed.value).then(() => {
    newAllowed.value = '';
  });
}

async function allowPersist(): Promise<boolean> {
  try {
    // бэкенд мог дописать наш адрес (новый список его не покрывал) -
    // показываем эффективный список как есть
    allow.value = await srv.saveAllowed(allow.value);
    return true;
  } catch (e) {
    push(e instanceof Error ? e.message : String(e), true);
    return false;
  }
}

async function allowAdd(value: string): Promise<void> {
  const v = value.trim();
  if (!v) return;
  if (!ipValid(v)) {
    push(`"${v}" не похоже на IP или подсеть - проверьте опечатки`, true);
    return;
  }
  if (allow.value.some((e) => e.v === v)) {
    push('Такой адрес уже есть в списке', true);
    return;
  }
  // защита от чужой подсети: сравнение с адресом клиента и записями
  const mine = srv.state.data?.clientIp;
  const known = allow.value.map((e) => subnet24(e.v)).concat(mine ? [subnet24(mine)] : []);
  const sub = subnet24(v);
  if (known.length && !known.includes(sub)) {
    const ok = await confirm({
      title: 'Другая подсеть',
      text: `Адрес ${v} из подсети ${sub}.*, а вы сейчас в ${mine ? subnet24(mine) + '.*' : 'другой подсети'}. Обычно так бывает из-за опечатки. Точно добавить?`,
      okLabel: 'Добавить',
    });
    if (!ok) return;
  }
  allow.value = [...allow.value, { v, on: true }];
  await allowPersist();
}

async function toggleAllow(e: IPAllow, on: boolean): Promise<void> {
  e.on = on;
  await allowPersist();
}
async function removeAllow(e: IPAllow): Promise<void> {
  allow.value = allow.value.filter((x) => x !== e);
  await allowPersist();
}

const lan = computed(() => lanSubnet24(srv.state.data?.clientIp));
const lanOn = computed(() => !!lan.value && allow.value.some((x) => x.v === lan.value && x.on));
const lanLabel = computed(() => (lan.value ? `вся моя подсеть (${lan.value})` : 'вся моя подсеть'));
async function onLanSwitch(v: boolean): Promise<void> {
  if (!lan.value) {
    push('Адрес не определён - подсеть не вычислить', true);
    return;
  }
  if (v) return allowAdd(lan.value);
  allow.value = allow.value.filter((x) => x.v !== lan.value);
  await allowPersist();
}

const devOptions = computed<UiSelectOption[]>(() => [
  { value: '', label: `устройства сети (${clients.value.length})...` },
  ...clients.value.map((c) => ({
    value: c.ip,
    label: `${c.ip}${c.name ? ' - ' + c.name : ''}${c.mac ? ' (' + c.mac + ')' : ''}`,
  })),
]);
async function onDevice(v: string): Promise<void> {
  if (v) await allowAdd(v);
  devSel.value = '';
}
function addMine(): void {
  const ip = srv.state.data?.clientIp;
  if (ip) return void allowAdd(ip);
  push('Адрес не определён', true);
}

// перезапуск панели (легаси ssRestart 2772 + waitForPanel 2746)
const restart = ref<ReturnType<typeof startRestartWait> | null>(null);
const restarting = computed(() => !!restart.value?.state.running);
onBeforeUnmount(() => restart.value?.stop());

async function restartPanel(): Promise<void> {
  if (restarting.value) return;
  const target = panelTargetOrigin(addr.value, +port.value, {
    protocol: window.location.protocol,
    hostname: window.location.hostname,
    origin: window.location.origin,
  });
  const targetText = target ? target.replace(window.location.protocol + '//', '') : '';
  if (target && target.startsWith(window.location.protocol + '//127.0.0.1') && !window.location.hostname.includes('127.0.0.1')) {
    push('Панель переедет на 127.0.0.1 - с этого компьютера она будет недоступна напрямую (нужен доступ с роутера или прокси)', true);
  }
  const ok = await confirm({
    title: 'Перезапуск панели',
    text: 'Демон mawg будет перезапущен: панель на 10-30 секунд пропадёт, туннели и маршруты не трогаются (конфиги остаются применёнными). Страница сама вернётся, когда панель оживёт. Перезапустить?',
    okLabel: 'Перезапустить',
  });
  if (!ok) return;
  try {
    await api('POST', '/system/restart');
  } catch (e) {
    push(e instanceof Error ? e.message : String(e), true);
    return;
  }
  restart.value = startRestartWait(target, {
    onDone: (ok2) => {
      if (ok2) {
        window.location.href = (target || window.location.origin) + window.location.pathname;
        return;
      }
      restart.value = null;
      push('Панель не вернулась за отведённое время - проверьте её вручную' + (target ? ` по адресу ${targetText}` : ''), true);
    },
  });
}

// смена пароля (легаси dlgPass/pwSave 2475-2500)
const pwDlg = ref(false);
const pwBusy = ref(false);
const pwOld = ref('');
const pwNew = ref('');
const pwNew2 = ref('');
const pwErr = ref('');

function openPwDialog(): void {
  pwErr.value = '';
  pwOld.value = '';
  pwNew.value = '';
  pwNew2.value = '';
  pwDlg.value = true;
}
async function pwSave(): Promise<void> {
  if (pwBusy.value) return;
  pwErr.value = '';
  if (pwNew.value.length < 8) {
    pwErr.value = 'минимум 8 символов';
    return;
  }
  if (pwNew.value !== pwNew2.value) {
    pwErr.value = 'пароли не совпадают';
    return;
  }
  pwBusy.value = true;
  try {
    await api('POST', '/auth/password', { old: pwOld.value, password: pwNew.value });
    pwDlg.value = false;
    push('пароль изменён');
  } catch (e) {
    pwErr.value = e instanceof Error ? e.message : String(e);
  } finally {
    pwBusy.value = false;
  }
}

// проверка обновлений (легаси checkUpdates, ручной режим)
const updInfo = ref('');
async function checkUpd(): Promise<void> {
  try {
    const r = await checkUpdate();
    if (r.error) {
      updInfo.value = 'проверка обновления не удалась: ' + r.error;
      push('Проверка обновления: ' + r.error, true);
      return;
    }
    upd.info = r;
    updInfo.value = r.update
      ? `есть обновление: текущая ${r.current}, последняя ${r.latest} (кнопка в шапке или здесь по проверке)`
      : `обновлений нет: текущая ${r.current}, последняя ${r.latest}`;
  } catch (e) {
    push(e instanceof Error ? e.message : String(e), true);
  }
}

// ручная установка бинаря mawg из релиза (повышение и откат): подсказка
// «какой файл качать» строится по архитектуре роутера, файл проверяется
// панелью, применение перезапускает панель (updateFlow ждёт возврата)
const manual = ref<ManualUpdateInfo | null>(null);
const manualBusy = ref(false);
const manualWait = ref<ReturnType<typeof startUpdateWait> | null>(null);
const manualDlgOpen = ref(false);
const manualWaiting = () => manualWait.value?.state.phase === 'wait';
const manualHelp = computed(() => {
  const asset = manual.value?.assetName || 'mawg-linux-<архитектура>';
  return `Ручная установка любой версии с GitHub: откройте страницу релизов mawg на компьютере, скачайте файл под архитектуру ЭТОГО роутера - ${asset} - и залейте его сюда. Панель проверит бинарь (архитектура, тест-запуск) и перезапустится с ним: так можно и обновиться, и откатиться на прошлую версию, если новая не подошла.`;
});

async function onManualUpload(e: Event): Promise<void> {
  const file = (e.target as HTMLInputElement).files?.[0];
  (e.target as HTMLInputElement).value = '';
  if (!file || manualBusy.value) return;
  manualBusy.value = true;
  try {
    const r = await uploadMawgBinary(file);
    if (!r.ok || !r.version) {
      push(r.error || 'бинарь не прошёл проверку', true);
      return;
    }
    const rel = r.relation || 'same';
    const what = rel === 'older' ? `ОТКАТ: текущая ${r.current}, загружена ${r.version}` : rel === 'newer' ? `обновление: ${r.current} -> ${r.version}` : `переустановка той же версии (${r.version})`;
    const ok = await confirm({
      title: 'Установить бинарь вручную?',
      text: `${what}. Бинарь уже проверен (архитектура ${r.arch}, тест-запуск прошёл); прежний сохранится рядом как .pre-manual (страховка отката по SSH). Панель перезапустится и откроется сама.`,
      okLabel: 'Установить',
    });
    if (!ok) return;
    const applied = await applyMawgBinary();
    if (applied.error) {
      push(applied.error, true);
      return;
    }
    // ответ ушёл раньше рестарта: ждём возврата панели с новой версией
    manualWait.value = startUpdateWait(r.current || '', r.version);
    manualDlgOpen.value = true;
  } catch (e2) {
    push(e2 instanceof Error ? e2.message : String(e2), true);
  } finally {
    manualBusy.value = false;
  }
}

async function logout(): Promise<void> {
  try {
    await api('POST', '/auth/logout');
  } catch {
    // выходим в любом случае
  }
  window.location.reload();
}

// RCI-токен (только Keenetic; легаси refreshRCIToken 2978). Сервер при
// GET делает живой ping RCI - бейдж показывает, токен вообще работает
const isKeenetic = computed(() => status.data?.platform === 'keenetic');
const rciConfigured = ref<boolean | null>(null);
const rciCheck = ref<{ ok: boolean; checked: boolean; error?: string } | null>(null);
const rciToken = ref('');
const rciPlaceholder = computed(() =>
  rciConfigured.value ? 'задан (скрыт) - введите новый для замены' : 'X-NDMA-TKN',
);
async function rciLoad(): Promise<void> {
  try {
    const r = await api<{ configured: boolean; ok: boolean; checked: boolean; error?: string }>('GET', '/rcitoken');
    rciConfigured.value = r.configured;
    rciCheck.value = { ok: r.ok, checked: r.checked, error: r.error };
  } catch {
    // строка токена останется с дефолтным плейсхолдером
  }
}
// статус приходит глобальным поллингом позже монтирования - ловим момент
watch(
  isKeenetic,
  (k) => {
    if (k && rciConfigured.value === null) void rciLoad();
  },
  { immediate: true },
);
async function rciSave(): Promise<void> {
  const token = rciToken.value.trim();
  if (!token) return;
  try {
    await api('PUT', '/rcitoken', { token });
    push('Токен сохранен');
    rciToken.value = '';
    rciConfigured.value = true;
    await rciLoad(); // сразу видно, живой ли токен
  } catch (e) {
    push(e instanceof Error ? e.message : String(e), true);
  }
}

// Идентификатор устройства для подписок с лимитом (Remnawave hwid): mawg
// держит свой стабильный; ручной позволяет делить слот уже
// зарегистрированного приложения (Happ/v2rayTUN), не занимая новый
const subHwidManual = ref('');
const subHwidEffective = ref('');
const subHwidInput = ref('');
const subHwidPlaceholder = computed(() =>
  subHwidManual.value
    ? `задан ${subHwidManual.value} - введите новый для замены`
    : `работает от своего: ${subHwidEffective.value}`,
);
async function subHwidSave(): Promise<void> {
  try {
    await api('PUT', '/settings/sub-hwid', { hwid: subHwidInput.value.trim() });
    const r = await api<{ manual?: string; effective?: string }>('GET', '/settings/sub-hwid');
    subHwidManual.value = r.manual || '';
    subHwidEffective.value = r.effective || '';
    subHwidInput.value = '';
    push(r.manual ? 'подписки пойдут от указанного hwid' : 'подписки снова от устройства mawg');
  } catch (e) {
    push(e instanceof Error ? e.message : String(e), true);
  }
}
async function subHwidClear(): Promise<void> {
  subHwidInput.value = '';
  if (!subHwidManual.value) return;
  await subHwidSave();
}
</script>

<template>
  <!-- id - якорь для поиска по настройкам (SearchDialog, search.ts) -->
  <UiCard
    id="card-settings"
    title="Настройки панели"
  >
    <div class="sect">
      Авторизация
    </div>
    <UiSwitch
      :model-value="authOn"
      label="вход по паролю"
      tooltip="включить или выключить вход по паролю"
      @update:model-value="onAuthSwitch"
    />
    <UiHint :text="authHint" />

    <div class="sect">
      Сеть
    </div>
    <div class="netrow">
      <!-- secret: адрес/порт панели - приватный режим (62-док) -->
      <UiInput
        v-model="addr"
        label="адрес"
        placeholder="0.0.0.0"
        tooltip="на каких адресах панель принимает подключения"
        class="secret"
      />
      <UiInput
        v-model="port"
        label="порт"
        type="number"
        class="secret"
      />
    </div>
    <div class="hrow">
      <UiHint text="0.0.0.0 - принимать с любых сетей, 127.0.0.1 - только с самого роутера (например, если доступ через прокси). Авторизация и разрешённые адреса применяются сразу, адрес и порт - после перезапуска службы панели (кнопка появится здесь же)." /><UiHelp text="Служба панели (демон) - фоновая программа на роутере: перезапуск коротко закрывает страницу, она откроется сама." />
    </div>
    <div class="row end">
      <UiButton
        :disabled="!dirty"
        @click="save"
      >
        сохранить
      </UiButton>
    </div>
    <div
      v-if="needRestart"
      class="row"
    >
      <UiBanner
        kind="warn"
        text="адрес или порт изменён - нужен перезапуск демона"
      >
        <UiButton
          variant="primary"
          :busy="restarting"
          :disabled="restarting"
          @click="restartPanel"
        >
          {{ restarting ? 'панель перезапускается...' : 'перезапустить панель' }}
        </UiButton>
      </UiBanner>
    </div>

    <div class="sect">
      Разрешённые адреса
    </div>
    <div class="chips">
      <span
        v-if="!allow.length"
        class="empty"
      >список пуст - доступ с любого адреса</span>
      <span
        v-for="e in allow"
        :key="e.v"
        class="chip"
        :class="{ off: !e.on }"
      >
        <!-- secret: только адрес, тумблер/крестик - кликабельны и без проявления -->
        <span class="secret">{{ e.v }}</span>
        <UiSwitch
          :model-value="e.on"
          :tooltip="e.on ? 'выключить запись' : 'включить запись'"
          @update:model-value="(v) => toggleAllow(e, v)"
        />
        <UiButton
          variant="icon"
          tooltip="удалить запись"
          @click="removeAllow(e)"
        >
          <UiIcon
            name="x"
            title="удалить запись"
          />
        </UiButton>
      </span>
    </div>
    <UiInput
      v-model="newAllowed"
      label="добавить адрес"
      placeholder="192.168.0.82 или 192.168.0.0/24"
      @keydown.enter="addNew"
    >
      <template #action>
        <UiButton @click="addNew">
          добавить
        </UiButton>
      </template>
    </UiInput>
    <UiSwitch
      :model-value="lanOn"
      :label="lanLabel"
      tight
      tooltip="добавить /24 подсети, из которой вы открыли панель (например 192.168.0.0/24); снимите галку - запись уберётся"
      @update:model-value="onLanSwitch"
    />
    <UiSelect
      :model-value="devSel"
      :options="devOptions"
      label="устройство из сети"
      @update:model-value="onDevice"
    >
      <template #action>
        <UiButton
          tooltip="добавить адрес, с которого вы открыли панель"
          @click="addMine"
        >
          мой адрес
        </UiButton>
      </template>
    </UiSelect>
    <div class="hrow">
      <UiHint text="IP или подсеть, с которых открыт доступ к панели. Пусто - доступ всем. Изменения применяются и сохраняются сразу. При ручном добавлении адреса, который не покрывает ваш текущий, ваш адрес допишется в список автоматически - чтобы доступ к панели не потерялся. Роутер всегда может открыть панель сам." /><UiHelp :text="G.cidr" />
    </div>

    <template v-if="isKeenetic">
      <div class="sect">
        Токен локального API Keenetic<UiHelp :text="G.rci" />
        <UiBadge
          v-if="rciCheck && rciCheck.checked"
          :text="rciCheck.ok ? 'токен работает' : 'токен не работает'"
          :variant="rciCheck.ok ? 'ok' : 'err'"
          :tooltip="rciCheck.ok ? 'панель сходила в роутер с этим токеном и получила ответ' : rciCheck.error"
        />
      </div>
      <UiHint text="Токен нужен на прошивках 5.2+ (без него роутер отвечает ошибкой NDM-4515), на 5.1 и старее не требуется. Создаётся в веб-интерфейсе Keenetic: Управление - Пользователи и доступ, вкладка Токены доступа, кнопка Добавить токен. Имя задайте латиницей (например mawg). Токен показывается только один раз - сразу скопируйте и вставьте сюда. После сохранения панель сразу проверит его живым запросом к роутеру." />
      <UiInput
        v-model="rciToken"
        label="RCI-токен"
        :placeholder="rciPlaceholder"
        mono
        class="secret"
      >
        <template #action>
          <UiButton
            :disabled="!rciToken.trim()"
            @click="rciSave"
          >
            сохранить
          </UiButton>
        </template>
      </UiInput>
    </template>

    <div class="sect">
      Подписки с лимитом устройств
    </div>
    <UiHint text="Провайдеры с привязкой по устройствам (Remnawave, заголовок x-hwid) узнают mawg по идентификатору. По умолчанию mawg использует свой - он занимает один слот, как отдельное приложение. Впишите hwid уже подключённого приложения (Happ/v2rayTUN), чтобы mawg делил его слот и не расходовал лимит." />
    <UiInput
      v-model="subHwidInput"
      label="hwid устройства"
      :placeholder="subHwidPlaceholder"
      mono
      class="secret"
    >
      <template #action>
        <UiButton
          :disabled="!subHwidInput.trim()"
          @click="subHwidSave"
        >
          сохранить
        </UiButton>
        <UiButton
          v-if="subHwidManual"
          tooltip="убрать ручной hwid - подписки снова от устройства mawg"
          @click="subHwidClear"
        >
          свой
        </UiButton>
      </template>
    </UiInput>

    <div class="row sep">
      <!-- паритет легаси showNoAuthBadge: при выключенной авторизации
           смена пароля/выход бессмысленны и прячутся -->
      <UiButton
        v-if="srv.state.data?.authEnabled"
        @click="openPwDialog"
      >
        сменить пароль
      </UiButton>
      <UiButton
        tooltip="сравнить версию с последним релизом на GitHub"
        @click="checkUpd"
      >
        проверить обновления
      </UiButton>
      <!-- ручная установка бинаря из релиза (повышение и откат); скрытый
           file-input вместо видимого контрола - как заливка ядер VPN -->
      <label class="manual-upload">
        <input
          type="file"
          hidden
          @change="onManualUpload"
        >
        <UiButton :busy="manualBusy">загрузить бинарь вручную</UiButton>
      </label>
      <span class="manual-help"><UiHelp :text="manualHelp" /></span>
      <UiButton
        v-if="srv.state.data?.authEnabled"
        @click="logout"
      >
        выйти
      </UiButton>
    </div>
    <UiHint
      v-if="updInfo"
      :text="updInfo"
    />
  </UiCard>

  <!-- ожидание возврата панели после ручной установки бинаря (как бейдж
       обновления в шапке: спиннер, счётчик, автоперезагрузка) -->
  <UiDialog
    v-model:open="manualDlgOpen"
    title="Установка бинаря"
    :locked="!!manualWait && manualWaiting()"
  >
    <div class="uwait">
      <span
        v-if="manualWaiting()"
        class="uwait-spin"
      />
      <span class="uwait-text">{{ manualWait?.state.text }}</span>
      <span class="uwait-sec">{{ manualWait?.state.seconds }} с</span>
    </div>
    <template #footer>
      <UiButton
        v-if="manualWait && !manualWaiting()"
        @click="manualDlgOpen = false"
      >
        Закрыть
      </UiButton>
    </template>
  </UiDialog>

  <UiDialog
    v-model:open="pwDlg"
    title="Смена пароля"
    :busy="pwBusy"
  >
    <UiInput
      v-model="pwOld"
      label="старый пароль"
      type="password"
    />
    <UiInput
      v-model="pwNew"
      label="новый пароль"
      type="password"
      hint="минимум 8 символов"
    />
    <UiInput
      v-model="pwNew2"
      label="повторите новый"
      type="password"
    />
    <div
      v-if="pwErr"
      class="perr"
      role="alert"
    >
      {{ pwErr }}
    </div>
    <template #footer>
      <UiButton @click="pwDlg = false">
        Отмена
      </UiButton>
      <UiButton
        variant="primary"
        :busy="pwBusy"
        @click="pwSave"
      >
        Сохранить
      </UiButton>
    </template>
  </UiDialog>
</template>

<style scoped>
.hrow {
  display: flex;
  gap: 6px;
  align-items: flex-start;
  margin-top: 4px;
}
.hrow > :first-child {
  flex: 1;
  min-width: 0;
}
.sect {
  font-weight: 600;
  font-size: 13px;
  margin: 14px 0 6px;
}
.sect:first-child {
  margin-top: 0;
}
.row {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
  margin: 8px 0;
}
.row.end {
  justify-content: flex-end;
}

.row.sep {
  border-top: 1px solid var(--border);
  padding-top: 12px;
  margin-top: 16px;
}
.netrow {
  display: flex;
  gap: 8px;
  flex-wrap: wrap;
  margin: 8px 0;
}
.chips {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
  margin: 6px 0;
}
.chip {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  border: 1px solid var(--ok);
  border-radius: 14px;
  padding: 2px 6px 2px 10px;
  font-size: 12px;
}
.chip.off {
  border-color: var(--border);
  opacity: 0.5;
}
.empty {
  color: var(--dim);
  font-size: 12px;
}
.perr {
  color: var(--err);
  font-size: 12px;
}
</style>
<style scoped>
.manual-upload {
  display: inline-flex;
  cursor: pointer;
}
/* ожидание возврата панели - как у бейджа обновления (UpdateBadge) */
.uwait {
  display: flex;
  align-items: center;
  gap: 10px;
  font-size: 12.5px;
}
.uwait-spin {
  flex: none;
  width: 14px;
  height: 14px;
  border: 2px solid var(--border);
  border-top-color: var(--accent);
  border-radius: 50%;
  animation: manuwait 0.8s linear infinite;
}
.uwait-sec {
  margin-left: auto;
  color: var(--dim);
  font-variant-numeric: tabular-nums;
  white-space: nowrap;
  flex: none;
}
@keyframes manuwait {
  to {
    transform: rotate(360deg);
  }
}
</style>
