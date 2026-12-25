<script setup lang="ts">
import { computed, nextTick, ref, watch } from 'vue'
import { UiBadge, UiBusyOverlay, UiButton, UiDialog, UiHelp, UiHint, UiIcon, UiSwitch } from '../../components/ui'
import { usePoolActions } from '../../stores/pools'
import { useConfirm } from '../../stores/confirm'
import { useToast } from '../../stores/toast'
import { useSecrets } from '../secrets'
import { occupiedV4, nextFreeV4, providerOf, crossPoolCollisionOf } from './poolsLogic'
import { G } from '../glossary'
import type { ConfigView, PoolView } from '../../api/types'
import PoolReaddressDialog from './PoolReaddressDialog.vue'
import { usePools, useStatus } from '../../stores/status'

// Дровер «Конфиги» карточки пула: порядок = приоритет ротации, drag-n-drop
// загрузка, вкл/выкл/перестановка/удаление. У движковых пулов WG/AWG-конфиги
// едут wireguard-эндпоинтами движка (95-док), у нативных - обычная ротация.
const props = defineProps<{ pool: PoolView }>();
const { push } = useToast();
const { confirm } = useConfirm();
const a = usePoolActions();
const secrets = useSecrets();
const isEng = computed(() => props.pool.settings.engineMode === 'singbox');

// Смена адресов (120-док): внутри пула общий адрес - НОРМА (ротация,
// активен один конфиг); тревога только когда адрес пула совпадает с
// адресом ДРУГОГО пула - такие интерфейсы одновременно не поднимутся
const { pools } = usePools();
const { refresh: refreshStatus } = useStatus();
const readdressOpen = ref(false);
const readdressHint = computed(() => {
  if (props.pool.premium?.imported || !(props.pool.configs || []).length) return '';
  const hit = crossPoolCollisionOf(props.pool, pools.value);
  if (!hit) return '';
  const prov = providerOf(props.pool.configs?.find((c) => (c.addresses || []).length)?.addresses);
  const sugg = prov
    ? nextFreeV4(occupiedV4((pools.value || []).filter((p) => p.name !== props.pool.name)), prov.prefix)
    : '';
  return 'адрес ' + hit.addr + ' совпадает с пулом ' + hit.pool + ' - одновременно не поднимутся; свободный: ' + (sugg || 'проверьте подсеть');
});

const busy = ref(''); // «act» - одна busy-кнопка секции за раз
// оверлей «идёт применение» (118): загрузка/активация могут висеть
// секундами - движок или ротатор применяют, надо видеть что живо
const busyText = computed(() =>
  busy.value.endsWith(':upload') ? 'загрузка конфигов…' : 'идёт применение настроек…');
async function run(key: string, fn: () => Promise<void>): Promise<void> {
  if (busy.value) return;
  busy.value = key;
  try {
    await fn();
  } catch (e) {
    push(e instanceof Error ? e.message : String(e), true);
  }
  busy.value = '';
}

const cfgOpen = ref(false); // легаси <details> - открытое состояние держится
const fileInput = ref<HTMLInputElement | null>(null);
const dragOver = ref(false);

function cfgRowClass(c: ConfigView): string {
  return c.file === props.pool.activeFile ? 'active' : (c.enabled ? '' : 'dimmed');
}
function pickFiles(): void {
  fileInput.value?.click();
}
function onDrop(e: DragEvent): void {
  dragOver.value = false;
  void doUpload(e.dataTransfer?.files);
}
function onFiles(e: Event): void {
  const inp = e.target as HTMLInputElement;
  void doUpload(inp.files).finally(() => { inp.value = ''; });
}
async function doUpload(files: FileList | null | undefined): Promise<void> {
  if (!files || !files.length) return;
  await run(`${props.pool.name}:upload`, async () => {
    const r = await a.upload(props.pool.name, files);
    let msg = `Добавлено ${r.added}. Дубликаты: ${(r.duplicates || []).length}. Ошибки: ${(r.errors || []).length}`;
    if (r.warnings?.length) msg += '. Конфликты: ' + r.warnings.length;
    push(msg);
    for (const w of r.warnings || []) push(w, true);
    // смена адресов сразу на этапе загрузки (слово владельца 20.11):
    // свежая куча с адресом, совпадающим с ДРУГИМ пулом, - диалог сам
    // предложит единый свободный адрес всего пула
    await refreshStatus();
    await nextTick();
    if (crossPoolCollisionOf(props.pool, pools.value) || (r.warnings || []).length) {
      readdressOpen.value = true;
    }
  });
}
function cfgAct(key: string, fn: () => Promise<void>): void {
  void run(key, fn);
}
const coolMin = (sec?: number) => Math.ceil((sec || 0) / 60);

// массовое выделение и удаление конфигов (прод 20.12: 131 забаненный
// конфиг одним махом, руками - никак). Выбранные хранятся файлами: после
// обновления списка выбор не расползается
const picked = ref<Set<string>>(new Set());
const configs = computed(() => props.pool.configs || []);
const allPicked = computed(() => configs.value.length > 0 && configs.value.every((c) => picked.value.has(c.file)));
const somePicked = computed(() => picked.value.size > 0 && !allPicked.value);
const allBox = ref<HTMLInputElement | null>(null);
watch([somePicked, allPicked], async () => {
  await nextTick();
  // частичное выделение: чекбокс «все» показывает квадрат (indeterminate)
  if (allBox.value) allBox.value.indeterminate = somePicked.value;
}, { immediate: true });
watch(configs, (list) => {
  const alive = new Set(list.map((c) => c.file));
  const kept = [...picked.value].filter((f) => alive.has(f));
  if (kept.length !== picked.value.size) picked.value = new Set(kept);
});
function togglePick(file: string, on: boolean): void {
  const next = new Set(picked.value);
  if (on) next.add(file); else next.delete(file);
  picked.value = next;
}
function toggleAll(): void {
  picked.value = allPicked.value ? new Set() : new Set(configs.value.map((c) => c.file));
}
async function deletePicked(all: boolean): Promise<void> {
  const files = all ? [] : [...picked.value];
  const n = all ? configs.value.length : files.length;
  if (!n) return;
  const ok = await confirm({
    title: all ? 'Удалить все конфиги?' : 'Удалить выбранные конфиги?',
    text: all
      ? `Будут удалены все ${n} конфигов пула «${props.pool.name}» вместе с активным. Пул тут же применит следующий свободный или уйдёт во фоллбэк. Отменить нельзя.`
      : `Будут удалены конфигов: ${n}. Отменить нельзя.`,
    okLabel: 'Удалить',
  });
  if (!ok) return;
  await run('bulkdel', async () => {
    const deleted = await a.delCfgs(props.pool.name, files);
    picked.value = new Set();
    push(`Удалено конфигов: ${deleted}`);
    await refreshStatus();
  });
}

// просмотр конфига как он сейчас лежит на роутере (слово владельца 20.11):
// raw-файл, приватный режим блюрит через .secret (клик - раскрыть)
const viewOpen = ref(false);
const viewFile = ref('');
const viewText = ref('');
const viewBusy = ref(false);

async function viewConfig(c: ConfigView): Promise<void> {
  viewFile.value = c.file;
  viewText.value = '';
  viewOpen.value = true;
  viewBusy.value = true;
  try {
    viewText.value = await a.configText(props.pool.name, c.file);
  } catch (e) {
    push(e instanceof Error ? e.message : String(e), true);
    viewOpen.value = false;
  }
  viewBusy.value = false;
}

// копировать весь конфиг в буфер (слово владельца 20.11: значок в шапке
// модалки правее «активен»): clipboard API только в secure context -
// панель на http, фолбэк execCommand через скрытую textarea
async function copyConfig(): Promise<void> {
  try {
    if (navigator.clipboard?.writeText) {
      await navigator.clipboard.writeText(viewText.value);
    } else {
      const ta = document.createElement('textarea');
      ta.value = viewText.value;
      ta.style.position = 'fixed';
      ta.style.opacity = '0';
      document.body.appendChild(ta);
      ta.select();
      document.execCommand('copy');
      ta.remove();
    }
    push('Конфиг скопирован в буфер обмена');
  } catch (e) {
    push('Не удалось скопировать: ' + (e instanceof Error ? e.message : String(e)), true);
  }
}
</script>

<template>
  <details
    class="cfg"
    :open="cfgOpen"
    @toggle="cfgOpen = ($event.target as HTMLDetailsElement).open"
  >
    <summary
      :title="isEng
        ? 'конфиги WG/AWG едут wireguard-эндпоинтами движка; порядок = приоритет, включённость учитывается'
        : 'порядок конфигов = приоритет ротации'"
    >
      Конфиги ({{ (pool.configs || []).length }})<UiHelp :text="G.rotation" />
    </summary>
    <UiHint text="порядок списка = приоритет ротации, выше = раньше" />
    <UiBusyOverlay
      :show="!!busy"
      :text="busyText"
    />
    <!-- зона добавления - НАД списком: с десятками конфигов её
         не надо искать в самом низу (слово владельца 30.10) -->
    <div
      v-if="!pool.premium?.imported"
      class="drop"
      :class="{ hover: dragOver }"
      @click="pickFiles"
      @dragover.prevent="dragOver = true"
      @dragleave="dragOver = false"
      @drop.prevent="onDrop"
    >
      перетащите .conf / .zip или нажмите
    </div>
    <input
      ref="fileInput"
      type="file"
      multiple
      accept=".conf,.zip"
      style="display: none"
      @change="onFiles"
    >
    <!-- перенумерация мультипула (120-док): у однотипной кучи адрес один,
         два пула с ним одновременно не поднимутся -->
    <div
      v-if="readdressHint"
      class="readdr"
    >
      <span class="readdr-text">{{ readdressHint }}</span>
      <UiButton
        variant="ghost"
        :disabled="!!busy"
        @click="readdressOpen = true"
      >
        адреса
      </UiButton>
    </div>
    <PoolReaddressDialog
      :pool="pool"
      :open="readdressOpen"
      @update:open="readdressOpen = $event"
    />
    <!-- модалка просмотра: raw-файл как он есть, приватный режим блюрит;
         в шапке - копирование всего конфига (слово владельца 20.11:
         значок правее имени, правее «активен») -->
    <UiDialog
      :open="viewOpen"
      :title="viewFile"
      width="760px"
      @update:open="viewOpen = $event"
    >
      <template #title>
        <span class="vhead">
          <span>{{ viewFile }}</span>
          <span
            v-if="viewFile === pool.activeFile"
            class="vact"
          >· активен</span>
          <UiButton
            variant="icon"
            tooltip="скопировать конфиг целиком в буфер обмена"
            @click="copyConfig"
          >
            <UiIcon name="copy" />
          </UiButton>
        </span>
      </template>
      <UiBusyOverlay
        :show="viewBusy"
        text="загрузка конфига…"
      />
      <pre class="cfgview secret">{{ viewText }}</pre>
    </UiDialog>
    <div
      v-if="configs.length"
      class="cfgbulk"
    >
      <label class="cfgpick">
        <input
          ref="allBox"
          type="checkbox"
          :checked="allPicked"
          :disabled="!!busy"
          @change="toggleAll"
        >
        все
      </label>
      <UiButton
        variant="danger"
        :disabled="!picked.size || !!busy"
        :busy="busy === 'bulkdel'"
        @click="deletePicked(false)"
      >
        удалить выбранные ({{ picked.size }})
      </UiButton>
      <UiButton
        variant="ghost"
        danger-icon
        :disabled="!!busy"
        tooltip="удалить все конфиги пула одним махом: например, когда провайдер забанил их"
        @click="deletePicked(true)"
      >
        удалить все ({{ configs.length }})
      </UiButton>
    </div>
    <div class="cfglist">
      <div
        v-for="(c, i) in pool.configs || []"
        :key="c.file"
        class="cfgrow"
        :class="cfgRowClass(c)"
      >
        <label class="cfgpick">
          <input
            type="checkbox"
            :checked="picked.has(c.file)"
            :disabled="!!busy"
            @change="togglePick(c.file, ($event.target as HTMLInputElement).checked)"
          >
        </label>
        <span class="cfgmain">
          <span class="cfgname">{{ c.original }}</span>
          <!-- версия обфускации чипом: какой клиент нужен этому зоопарку
               полей (wg не чипуем, чистый WireGuard и так очевиден) -->
          <UiBadge
            v-if="c.awgVer && c.awgVer !== 'wg'"
            :text="c.awgVer"
            variant="warn"
            tooltip="минимальная версия AmneziaWG, которая поднимет этот конфиг: 2.0 - Jc/S/H/I-поля, 3.0 - HP-ключ и таймеры handshake, 3.1 - ещё и флаги randomTrailers/disableCookies"
          />
          <UiBadge
            v-if="c.file === pool.activeFile"
            text="активен"
            variant="ok"
          />
          <UiBadge
            v-if="(c.coolForSec || 0) > 0"
            :text="`cooldown ${coolMin(c.coolForSec)}м`"
            variant="muted"
            :tooltip="G.cooldown"
          />
          <UiBadge
            v-if="c.conflict"
            text="!"
            variant="warn"
            :tooltip="`${c.conflict}: исключён из ротации, переключатель его не включит`"
          />
          <span
            class="cfgend"
            :class="{ secret: secrets.endpoint(c.endpoint) }"
          >{{ c.endpoint }}</span>
        </span>
        <span class="cfgctl">
          <!-- просмотр raw-конфига как он лежит на роутере (слово владельца
               20.11: у строки были скачивание/вкл/удаление, а посмотреть
               содержимое было негде) -->
          <UiButton
            variant="icon"
            tooltip="показать конфиг как он сейчас на роутере"
            :busy="viewOpen && viewFile === c.file && viewBusy"
            @click="viewConfig(c)"
          >
            👁
          </UiButton>
          <!-- явный выбор активного конфига (слово владельца): бэкенд-эндпоинт
               /activate был, UI не выставлял; конфликт адресов валидирует сервер -->
          <!-- скачивание для внешнего клиента - по уровню конфига:
               голый WG - только он сам (ничего не накидываем); 2.0 -
               WG = антиобфускация (снять поля, комментарии остаются),
               AWG = как есть со своими полями; 3.x - те же две:
               WG снимает и 3.x-поля (настоящий 3.x голым скорее всего
               не заведётся - пробовать или нет, решает скачивающий),
               AWG = как есть -->
          <a
            v-if="c.awg === 'plain'"
            class="cfgdl"
            :href="`/api/v1/pools/${encodeURIComponent(pool.name)}/configs/${encodeURIComponent(c.file)}`"
            :download="c.file"
            title="голый WireGuard - скачивается как есть"
          >WG</a>
          <template v-if="c.awg === 'awg2'">
            <a
              class="cfgdl"
              :href="`/api/v1/pools/${encodeURIComponent(pool.name)}/configs/${encodeURIComponent(c.file)}?variant=plain`"
              :download="c.file"
              title="антиобфускация: снять поля AmneziaWG (голый WireGuard, комментарии остаются)"
            >WG</a>
            <a
              class="cfgdl"
              :href="`/api/v1/pools/${encodeURIComponent(pool.name)}/configs/${encodeURIComponent(c.file)}`"
              :download="c.file"
              title="скачать как есть (поля обфускации уже в конфиге)"
            >AWG</a>
          </template>
          <template v-else-if="c.awg === 'awg3'">
            <a
              class="cfgdl"
              :href="`/api/v1/pools/${encodeURIComponent(pool.name)}/configs/${encodeURIComponent(c.file)}?variant=plain`"
              :download="c.file"
              title="антиобфускация: снять все поля AmneziaWG, включая 3.x (голый WireGuard; настоящий 3.x без них скорее всего не заведётся)"
            >WG</a>
            <a
              class="cfgdl"
              :href="`/api/v1/pools/${encodeURIComponent(pool.name)}/configs/${encodeURIComponent(c.file)}`"
              :download="c.file"
              title="скачать как есть (поля обфускации 3.x уже в конфиге)"
            >AWG</a>
          </template>
          <UiButton
            variant="icon"
            :tooltip="isEng
              ? 'подкинуть движку этот конфиг: пересборка с ним (один активный, как ротация нативных)'
              : 'сделать активным: переключить интерфейс на этот конфиг'"
            :disabled="c.file === pool.activeFile"
            :busy="busy === `${c.file}:activate`"
            @click="cfgAct(`${c.file}:activate`, async () => {
              await a.activateCfg(pool.name, c.file);
              push(`Конфиг активирован: ${c.original}`);
            })"
          >
            ⚡
          </UiButton>
          <UiButton
            variant="icon"
            tooltip="выше в ротации"
            :disabled="i === 0"
            :busy="busy === `${c.file}:up`"
            @click="cfgAct(`${c.file}:up`, () => a.moveCfg(pool.name, c.file, -1))"
          >
            ↑
          </UiButton>
          <UiButton
            variant="icon"
            tooltip="ниже в ротации"
            :disabled="i === (pool.configs || []).length - 1"
            :busy="busy === `${c.file}:down`"
            @click="cfgAct(`${c.file}:down`, () => a.moveCfg(pool.name, c.file, 1))"
          >
            ↓
          </UiButton>
          <UiSwitch
            :model-value="c.enabled"
            tooltip="участвует в ротации"
            :disabled="!!busy"
            @update:model-value="(v: boolean) => cfgAct(`${c.file}:toggle`, () => a.toggleCfg(pool.name, c.file, v))"
          />
          <UiButton
            variant="icon"
            tooltip="удалить конфиг"
            :busy="busy === `${c.file}:del`"
            @click="cfgAct(`${c.file}:del`, () => a.delCfg(pool.name, c.file))"
          >
            ✕
          </UiButton>
        </span>
      </div>
    </div>
  </details>
</template>

<style scoped>
.cfgbulk {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
  margin: 4px 0 6px;
}
.cfgpick {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  cursor: pointer;
  font-size: 12px;
  color: var(--dim);
}
.cfg {
  margin-top: 10px;
  position: relative; /* якорь оверлея «идёт применение» */
}
.cfg summary {
  cursor: pointer;
  font-size: 13px;
  font-weight: 600;
}
.cfglist {
  display: grid;
  gap: 2px;
  margin-top: 6px;
}
.cfgrow {
  display: flex;
  align-items: center;
  gap: 10px;
  justify-content: space-between;
  padding: 3px 0;
  border-bottom: 1px solid var(--border);
  font-size: 13px;
}
.cfgrow:last-child {
  border-bottom: 0;
}
.cfgrow.active {
  color: var(--ok);
}
.cfgrow.dimmed {
  opacity: 0.45;
}
.cfgmain {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  min-width: 0;
  flex-wrap: wrap;
  /* имя занимает всё место между галочкой и кнопками и стоит вплотную к
     галочке; без растяжения space-between прижимал его к кнопкам */
  flex: 1;
  justify-content: flex-start;
  text-align: left;
}
.cfgname {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.cfgend {
  color: var(--dim);
  font-size: 11px;
}
.cfgctl {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  flex: none;
}
.drop {
  margin-top: 8px;
  border: 1px dashed var(--border);
  border-radius: 8px;
  padding: 14px;
  text-align: center;
  font-size: 12px;
  color: var(--dim);
  cursor: pointer;
}
.drop.hover {
  border-color: var(--accent);
  color: var(--accent);
}
.readdr {
  margin-top: 8px;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  border: 1px solid var(--warn);
  border-radius: 8px;
  padding: 6px 10px;
  font-size: 12px;
  color: var(--warn);
}
.readdr-text {
  min-width: 0;
}
.cfgdl {
  color: var(--accent);
  font: 600 10.5px/1 system-ui, sans-serif;
  border: 1px solid var(--border);
  border-radius: 6px;
  padding: 3px 5px;
  text-decoration: none;
  white-space: nowrap;
}
.cfgview {
  margin: 0;
  font: 12px/1.5 ui-monospace, monospace;
  white-space: pre;
  overflow: auto;
  max-height: 60vh;
  user-select: all;
}
.vhead {
  display: inline-flex;
  align-items: center;
  gap: 8px;
}
.vact {
  color: var(--ok);
  font-size: 12px;
}
</style>
