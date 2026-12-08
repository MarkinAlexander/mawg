<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { UiBadge, UiButton, UiHelp, UiHint, UiInput, UiSwitch } from '../../components/ui'
import { useSystem } from '../../stores/system'
import { useConfirm } from '../../stores/confirm'
import { useToast } from '../../stores/toast'
import { G } from '../glossary'
import { sniqMemOf, sniqStateBadge } from './systemLogic'

// Секция «SNI-помощник sniq» карточки «Система» (126-док): жизненный цикл
// демона (установить/обновить/загрузить архив, старт/стоп, полное удаление)
// и настройки интеграции (адрес, токен, синк адресов в группы). Установка
// из GitHub делит busy-поток с таблицей зависимостей: busyId/runInstall -
// пропсы из SystemView.
const props = defineProps<{
  busyId: string;
  runInstall: (payload: { id: string }) => Promise<void>;
}>();

const sys = useSystem();
const { confirm } = useConfirm();
const { push } = useToast();

const st = computed(() => sys.sniq.status);
const installed = computed(() => !!st.value?.installed);
const badge = computed(() => sniqStateBadge(st.value || { installed: false, healthy: false }));
const learnedGroups = computed(() => {
  const l = st.value?.learned?.groups || {};
  return Object.entries(l).filter(([, n]) => n > 0).length;
});

// релиз подтягиваем, когда демон установлен (строка «доступно обновление»)
onMounted(() => {
  if (installed.value) void sys.sniqReleases();
});
watch(installed, (v) => {
  if (v) void sys.sniqReleases();
});

const powerBusy = ref('');
async function power(action: 'start' | 'stop' | 'restart' | 'uninstall'): Promise<void> {
  if (powerBusy.value) return;
  if (action === 'stop') {
    const ok = await confirm({
      title: 'Остановить sniq?',
      text: 'Демон выключается: доменные группы перестают получать новые адреса мимо DNS (уже выданные адреса живут в группах до своих суток). Автозапуск при загрузке роутера остаётся.',
      okLabel: 'Остановить',
    });
    if (!ok) return;
  }
  if (action === 'uninstall') {
    const ok = await confirm({
      title: 'Удалить sniq полностью?',
      text: 'Удаляется бинарь, служба с автозапуском, конфиг и токен; выученные адреса снимаются из всех групп. Таблицу имён придётся набирать заново после повторной установки.',
      okLabel: 'Удалить',
    });
    if (!ok) return;
  }
  powerBusy.value = action;
  try {
    await sys.sniqPower(action);
    push(action === 'uninstall' ? 'sniq удалён полностью' : action === 'stop' ? 'sniq остановлен' : 'готово', false);
    void sys.refresh(); // строка в таблице зависимостей
  } catch (e) {
    push(e instanceof Error ? e.message : String(e), true);
  } finally {
    powerBusy.value = '';
  }
}

async function install(): Promise<void> {
  if (props.busyId) return;
  const ok = await confirm({
    title: 'Установить SNI-помощник sniq?',
    text: 'Пассивный сниффер (один небольшой бинарь) скачивается из релиза на GitHub, проверяется тест-запуском и ставится сервисом с автозапуском. Таблица имён живёт только в оперативной памяти с жёстким потолком, на флешку ничего не пишется.',
    okLabel: 'Установить',
  });
  if (!ok) return;
  await props.runInstall({ id: 'sniq' });
  void sys.refreshSniq();
}

async function update(): Promise<void> {
  if (props.busyId) return;
  const ok = await confirm({
    title: 'Обновить sniq?',
    text: 'Скачивается последний релиз и заменяется бинарь; конфиг и токен не трогаются, демон коротко перезапустится.',
    okLabel: 'Обновить',
  });
  if (!ok) return;
  await props.runInstall({ id: 'sniq' });
  void sys.refreshSniq();
  void sys.sniqReleases();
}

// подсказка кнопки «Загрузить архив»: какой файл нужен ЭТОМУ роутеру.
// Архитектуру берём из статуса (локальный детект, GitHub не нужен - как раз
// для офлайн-роутера); точное имя последнего релиза - если релизы читаются
const uploadHelp = computed(() => {
  const arch = st.value?.arch;
  const exact = sys.sniq.releases?.asset?.name;
  const which = exact
    ? `нужен файл ${exact}`
    : arch
      ? `нужен файл вида sniq-v…-${arch}.tar.gz`
      : 'имя файла вида sniq-v…-linux-<архитектура>.tar.gz подскажет страница релизов';
  return `Ручная установка из файла - когда с роутера GitHub недоступен: скачайте релизный архив sniq на компьютере (страница релизов на GitHub) и залейте сюда, панель распакует его, проверит тест-запуском и установит или обновит демона. Для вашего роутера ${which}.`;
});

// загрузка архива вручную (офлайн-роутер, как заливка бинарей движков)
const uploadBusy = ref(false);
async function onUpload(e: Event): Promise<void> {
  const file = (e.target as HTMLInputElement).files?.[0];
  (e.target as HTMLInputElement).value = '';
  if (!file) return;
  const ok = await confirm({
    title: 'Установить sniq из архива?',
    text: `Файл ${file.name} распаковывается, бинарь проверяется тест-запуском и ставится сервисом с автозапуском. Конфиг при обновлении не трогается.`,
    okLabel: 'Установить',
  });
  if (!ok) return;
  uploadBusy.value = true;
  try {
    const r = await sys.sniqUpload(file);
    if (r.ok) {
      push('sniq установлен из архива', false);
      void sys.refreshSniq();
      void sys.refresh();
    } else {
      push(r.error || 'не удалось установить архив', true);
    }
  } catch (e2) {
    push(e2 instanceof Error ? e2.message : String(e2), true);
  } finally {
    uploadBusy.value = false;
  }
}

// настройки: тумблер синка + адрес/токен с сохранением по кнопке
const enabledBusy = ref(false);
async function toggleEnabled(v: boolean): Promise<void> {
  enabledBusy.value = true;
  try {
    await sys.setSniqSettings({ enabled: v });
    push(v ? 'Синк адресов в группы включён' : 'Синк адресов в группы выключен (адреса снимутся)', false);
    void sys.refreshSniq();
  } catch (e) {
    push(e instanceof Error ? e.message : String(e), true);
  } finally {
    enabledBusy.value = false;
  }
}

const url = ref('');
const token = ref('');
const dirty = computed(() => !!st.value && (url.value !== st.value.url || (token.value !== '' && token.value !== undefined)));
const saving = ref(false);
watch(st, (s) => {
  if (s && !url.value) url.value = s.url;
}, { immediate: true });
async function saveAccess(): Promise<void> {
  saving.value = true;
  try {
    await sys.setSniqSettings({ enabled: st.value?.enabled ?? false, url: url.value, token: token.value || null });
    token.value = '';
    push('Настройки доступа сохранены', false);
    void sys.refreshSniq();
  } catch (e) {
    push(e instanceof Error ? e.message : String(e), true);
  } finally {
    saving.value = false;
  }
}
</script>

<template>
  <div class="sect sniqsect">
    <span>SNI-помощник sniq<UiHelp :text="G.sniq" /></span>
    <!-- офлайн-роутер: архив качают где есть доступ и заливают сюда,
         как бинари ядер VPN (слово владельца 04.11 - те же две кнопки);
         доступна и до установки - первичная установка тоже бывает офлайн -->
    <span class="coresect-btns">
      <label class="upload-label">
        <input
          type="file"
          accept=".tar.gz,.gz"
          hidden
          @change="onUpload"
        >
        <UiButton :busy="uploadBusy">
          {{ uploadBusy ? 'ставлю…' : 'Загрузить архив' }}
        </UiButton>
      </label>
      <UiHelp :text="uploadHelp" />
    </span>
  </div>

  <div class="sniqrow">
    <div class="coreline">
      <b>sniq</b>
      <template v-if="installed">
        <UiBadge
          :text="st?.version || '?'"
          variant="info"
        />
        <UiBadge
          v-if="!st?.managed"
          text="ставился не панелью"
          variant="warn"
          tooltip="бинарь стоит без маркера mawg: панель не будет обновлять и удалять его"
        />
        <UiBadge
          :text="badge.text"
          :variant="badge.variant"
        />
        <UiBadge
          v-if="st?.stats"
          :text="`имён: ${st.stats.table.names} · адресов: ${st.stats.table.addresses} · память: ${sniqMemOf(st)}`"
          variant="muted"
          tooltip="таблица демона: сколько имён и адресов выучено и сколько оперативной памяти она занимает (потолок жёсткий, на флешку не пишется)"
        />
        <UiBadge
          v-if="st?.learned?.total"
          :text="`в группы: ${st.learned.total} (${learnedGroups} шт.)`"
          variant="ok"
          tooltip="адресов, добавленных синком в доменные группы, и скольких групп это коснулось"
        />
      </template>
      <UiBadge
        v-else
        text="не установлен"
        variant="muted"
      />
    </div>
    <div
      v-if="st?.lastError"
      class="coreerr"
    >
      {{ st.lastError }}
    </div>

    <div
      v-if="installed"
      class="coreact"
    >
      <UiButton
        v-if="st?.healthy === false"
        variant="primary"
        :busy="powerBusy === 'start' || powerBusy === 'restart'"
        @click="power(st?.running ? 'restart' : 'start')"
      >
        {{ st?.running ? 'Перезапустить' : 'Запустить' }}
      </UiButton>
      <UiButton
        v-if="st?.healthy"
        :busy="powerBusy === 'stop'"
        @click="power('stop')"
      >
        Остановить
      </UiButton>
      <UiButton
        v-if="sys.sniq.releases?.updateAvailable"
        :busy="busyId === 'sniq'"
        @click="update"
      >
        Обновить
      </UiButton>
      <UiButton
        v-if="st?.managed"
        variant="danger"
        :busy="powerBusy === 'uninstall'"
        @click="power('uninstall')"
      >
        Удалить
      </UiButton>
    </div>
    <div
      v-else
      class="coreact"
    >
      <UiButton
        variant="primary"
        :busy="busyId === 'sniq'"
        @click="install"
      >
        Установить
      </UiButton>
      <UiHint text="или строкой в таблице зависимостей выше" />
    </div>

    <template v-if="installed">
      <UiSwitch
        :model-value="st?.enabled ?? false"
        :busy="enabledBusy"
        label="добавлять адреса в группы"
        tooltip="sniq наблюдает за именами сайтов; совпавшие с доменными правилами групп адреса попадают в группы как подсети (до 256 на группу, сутки после последнего замечания)"
        @update:model-value="toggleEnabled"
      />
      <div class="access">
        <UiInput
          v-model="url"
          label="адрес API демона"
          mono
          placeholder="http://127.0.0.1:8096"
          class="access-url"
        />
        <UiInput
          v-model="token"
          type="password"
          label="токен"
          :help="st?.tokenConfigured ? 'Токен задан; пустое поле при сохранении не меняет его, а введённый новый - вписывается в конфиг демона и перезапускает его.' : 'Необязательный пароль API демона: с ним mawg и панель обращаются к sniq по bearer-токену, без него демон слушает только локальный трафик роутера.'"
          placeholder="не менять"
          class="access-token"
        />
        <UiButton
          variant="primary"
          class="access-save"
          :busy="saving"
          :disabled="!dirty"
          @click="saveAccess"
        >
          сохранить
        </UiButton>
      </div>
    </template>
  </div>
</template>

<style scoped>
.sect {
  font-weight: 600;
  font-size: 13px;
  margin: 16px 0 6px;
}
.sniqsect {
  display: flex;
  justify-content: space-between;
  align-items: center;
  gap: 10px;
  flex-wrap: wrap;
}
.coresect-btns {
  display: flex;
  gap: 8px;
}
.upload-label {
  display: inline-flex;
  cursor: pointer;
}
.sniqrow {
  padding: 8px 0 4px;
  border-bottom: 1px dashed var(--border);
}
.coreline {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
  align-items: center;
}
.coreline > b {
  margin-right: 4px;
}
.coreact {
  display: flex;
  flex-wrap: wrap;
  gap: 10px;
  align-items: center;
  margin-top: 6px;
}
.coreerr {
  color: var(--warn, #b8860b);
  font-size: 12px;
  margin-top: 4px;
  word-break: break-word;
}
.access {
  display: flex;
  flex-wrap: wrap;
  gap: 10px;
  align-items: flex-end;
  margin-top: 8px;
}
/* UiField несёт свои 8px отступов сверху/снизу - кнопка без них опускалась
   ниже инпутов; те же отступы ставят её низ вровень с полями */
.access .access-save {
  margin: 8px 0;
}
.access-url {
  flex: 1 1 220px;
}
.access-token {
  flex: 1 1 180px;
}
</style>
