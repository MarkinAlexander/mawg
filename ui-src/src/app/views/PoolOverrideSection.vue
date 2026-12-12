<script setup lang="ts">
import { ref, watch } from 'vue';
import { api } from '../../api/client';
import { UiBanner, UiButton, UiCheckbox, UiHelp, UiHint, UiInput, UiSwitch, UiTextarea } from '../../components/ui';
import { useToast } from '../../stores/toast';
import { splitIps } from './poolSettingsLogic';
import { telegramTemplate, type OverrideState } from './overrideLogic';

// Секция «IP Override» (этап 1 Native Relay): правила подмены адреса
// назначения для пула. Правила живут в пуле (store), применяются
// сервером сразу после сохранения; статус relay и IPv6-доступность
// пула - справочно (GET /pools/{name}/override).
const props = defineProps<{ poolName: string; open: boolean }>();
const { push } = useToast();

const state = ref<OverrideState | null>(null);
const enabled = ref(false);
// черновик правил: текстовые поля редактируются, в payload уходят
// разобранные sources (порядок правил значим - порядок строк = приоритет)
const drafts = ref<{ on: boolean; sourcesText: string; targetText: string }[]>([]);
const showImport = ref(false);
const importText = ref('');
const busy = ref(false);

watch(
  () => props.open,
  async (v) => {
    if (!v) return;
    showImport.value = false;
    importText.value = '';
    await reload();
  },
);

function addDraft(): void {
  drafts.value.push({ on: true, sourcesText: '', targetText: '' });
}
function removeDraft(i: number): void {
  drafts.value.splice(i, 1);
}
function moveDraft(i: number, delta: number): void {
  const j = i + delta;
  if (j < 0 || j >= drafts.value.length) return;
  const [d] = drafts.value.splice(i, 1);
  drafts.value.splice(j, 0, d);
}
function applyTemplate(): void {
  drafts.value = telegramTemplate().map((r) => ({
    on: true,
    sourcesText: r.sources.join(', '),
    targetText: r.target,
  }));
  push('Шаблон Telegram IPv6 подставлен - проверьте и нажмите «Применить»');
}
async function doImport(): Promise<void> {
  let parsed: unknown;
  try {
    parsed = JSON.parse(importText.value);
  } catch {
    push('некорректный JSON', true);
    return;
  }
  try {
    const r = await api<{ imported: number }>(
      'POST',
      `/pools/${encodeURIComponent(props.poolName)}/override/import`,
      parsed,
    );
    push(`Импортировано правил: ${r.imported} - IP Override включён`);
    showImport.value = false;
    importText.value = '';
    await reload();
  } catch (e) {
    push(e instanceof Error ? e.message : String(e), true);
  }
}
async function reload(): Promise<void> {
  try {
    const st = await api<OverrideState>('GET', `/pools/${encodeURIComponent(props.poolName)}/override`);
    state.value = st;
    enabled.value = !!st.enabled;
    drafts.value = (st.rules || []).map((r) => ({
      on: r.on !== false,
      sourcesText: (r.sources || []).join(', '),
      targetText: r.target || '',
    }));
  } catch (e) {
    push(e instanceof Error ? e.message : String(e), true);
  }
}
async function save(): Promise<void> {
  if (busy.value) return;
  busy.value = true;
  try {
    const rules = drafts.value
      .filter((d) => d.sourcesText.trim() || d.targetText.trim())
      .map((d) => ({
        on: d.on,
        sources: splitIps(d.sourcesText),
        target: d.targetText.trim(),
      }));
    const r = await api<{ saved: boolean; error?: string }>(
      'PUT',
      `/pools/${encodeURIComponent(props.poolName)}/override`,
      { enabled: enabled.value, rules },
    );
    await reload();
    if (r.error) push('Правила сохранены, но не применены: ' + r.error, true);
    else push(enabled.value ? 'IP Override применён' : 'IP Override выключен');
  } catch (e) {
    push(e instanceof Error ? e.message : String(e), true);
  } finally {
    busy.value = false;
  }
}
async function probeV6(): Promise<void> {
  try {
    const r = await api<{ ok: boolean; detail?: string }>(
      'POST',
      `/pools/${encodeURIComponent(props.poolName)}/override/probe`,
      {},
    );
    if (state.value) state.value.ipv6 = { ok: r.ok, detail: r.detail };
    push(r.ok ? 'IPv6 пула доступен' : 'IPv6 пула недоступен' + (r.detail ? ': ' + r.detail : ''), !r.ok);
  } catch (e) {
    push(e instanceof Error ? e.message : String(e), true);
  }
}
</script>

<template>
  <div class="sect">
    IP Override<UiHelp text="Подмена адреса назначения: соединения с локальных устройств к указанным адресам уходят в туннель пула вместо обычного маршрута. Для IPv4-адресов дата-центров, которые ходят только по IPv6 (например, Telegram)." />
  </div>
  <div class="hrow">
    <UiSwitch
      v-model="enabled"
      label="Включить подмену для пула"
    />
    <UiHelp text="Правила применяются сервером сразу после «Применить»; при выключении созданные netfilter-правила снимаются." />
  </div>
  <template v-if="enabled">
    <div
      v-for="(d, i) in drafts"
      :key="i"
      class="rule"
    >
      <div class="rhead">
        <UiCheckbox
          v-model="d.on"
          label="активно"
        />
        <span class="rnum">{{ i + 1 }}</span>
        <UiButton
          variant="icon"
          :disabled="i === 0"
          title="выше (выше приоритет)"
          @click="moveDraft(i, -1)"
        >
          ↑
        </UiButton>
        <UiButton
          variant="icon"
          :disabled="i === drafts.length - 1"
          title="ниже"
          @click="moveDraft(i, 1)"
        >
          ↓
        </UiButton>
        <UiButton
          variant="icon"
          title="удалить правило"
          @click="removeDraft(i)"
        >
          ✕
        </UiButton>
      </div>
      <UiInput
        v-model="d.sourcesText"
        bare
        placeholder="источники: IP или подсеть через запятую, например 149.154.167.0/24"
      />
      <UiInput
        v-model="d.targetText"
        bare
        placeholder="цель: IPv4 или IPv6 адрес назначения, например 2001:67c:4e8:f004::a"
      />
    </div>
    <div class="hrow">
      <UiButton @click="addDraft">
        + правило
      </UiButton>
      <UiButton @click="applyTemplate">
        шаблон Telegram IPv6
      </UiButton>
      <UiButton @click="showImport = !showImport">
        импорт JSON
      </UiButton>
      <UiButton
        variant="primary"
        :busy="busy"
        @click="save"
      >
        Применить
      </UiButton>
    </div>
    <template v-if="showImport">
      <UiTextarea
        v-model="importText"
        :rows="5"
        mono
        label="Правила sing-box (route-outbound/route-options): ip_cidr + override_address"
      />
      <div class="hrow">
        <UiButton
          :busy="busy"
          @click="doImport"
        >
          Импортировать
        </UiButton>
      </div>
    </template>
    <UiHint text="Порядок правил значим: первое подходящее активное правило побеждает. Шаблон подставляет черновик - до «Применить» ничего не меняется; импорт JSON применяется сразу." />
  </template>
  <template v-if="state">
    <div class="sect">
      Статус<UiHelp text="Данные relay-сервера mawg: активные соединения, успехи/ошибки подмены. IPv6-доступность проверяется пробой через пул." />
    </div>
    <div class="status">
      relay: {{ state.relay?.running ? 'работает' : 'остановлен' }} · порт {{ state.relay?.port ?? '?' }} ·
      активно {{ state.relay?.active ?? 0 }} · успешно {{ state.relay?.ok ?? 0 }} · ошибок {{ state.relay?.failed ?? 0 }}
      <UiButton
        variant="ghost"
        title="проверить IPv6-доступность пула пробой через туннель"
        @click="probeV6"
      >
        проверить IPv6
      </UiButton>
    </div>
    <UiBanner
      v-if="state.ipv6 && !state.ipv6.ok"
      kind="warn"
      :text="'IPv6 пула недоступен: ' + (state.ipv6.detail || 'проба не прошла') + ' - подмена может не работать, проверьте, что пул включён и WAN dual-stack.'"
    />
    <UiBanner
      v-if="state.relay?.lastError"
      kind="err"
      :text="'Последняя ошибка: ' + state.relay.lastError"
    />
  </template>
</template>

<style scoped>
.hrow {
  display: flex;
  gap: 6px;
  align-items: center;
  flex-wrap: wrap;
  margin-top: 4px;
}
.sect {
  font-weight: 600;
  font-size: 13px;
  margin: 12px 0 4px;
}
.rule {
  border: 1px solid var(--border);
  border-radius: 8px;
  padding: 6px;
  margin-top: 6px;
}
.rhead {
  display: flex;
  gap: 4px;
  align-items: center;
}
.rnum {
  font-size: 12px;
  color: var(--dim);
  margin-right: auto;
}
.status {
  display: flex;
  gap: 8px;
  align-items: center;
  flex-wrap: wrap;
  font-size: 12px;
  color: var(--dim);
}
</style>