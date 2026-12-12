<script setup lang="ts">
import { ref, watch } from 'vue';
import { api } from '../../api/client';
import { UiButton, UiCheckbox, UiHelp, UiHint, UiInput, UiSwitch, UiTextarea } from '../../components/ui';
import { useToast } from '../../stores/toast';
import type { RelayStatusRes } from '../../api/types';
import { splitIps } from './poolSettingsLogic';
import { telegramTemplate } from './overrideLogic';

// Секция «IP Override» в настройках группы (перенос Native Relay в
// MagiTrickle, ТЗ §15): правила подмены адреса назначения живут в модели
// группы MT (Group.ipOverride) и исполняются MagiTrickle (форк rev27+);
// панель только управляет. Статус relay - прокси GET /relay/status
// MagiTrickle. До rev27 секция не показывается (overrideCapable).
const props = defineProps<{ groupId: string; open: boolean }>();
const { push } = useToast();

interface OverrideRuleView {
  on: boolean;
  sourcesText: string;
  targetText: string;
}

const enabled = ref(false);
// черновик правил: текстовые поля редактируются, в payload уходят
// разобранные sources (порядок правил значим - порядок строк = приоритет)
const drafts = ref<OverrideRuleView[]>([]);
const showImport = ref(false);
const importText = ref('');
const busy = ref(false);
const relay = ref<RelayStatusRes | null>(null);
// группа в списке правил найдена - правило реально исполняется MT
const listenerUp = ref(false);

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
      `/mt/groups/${encodeURIComponent(props.groupId)}/override/import`,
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
    const st = await api<{ enabled: boolean; rules?: { on?: boolean; sources?: string[]; target?: string }[] }>(
      'GET',
      `/mt/groups/${encodeURIComponent(props.groupId)}/override`,
    );
    enabled.value = !!st.enabled;
    drafts.value = (st.rules || []).map((r) => ({
      on: r.on !== false,
      sourcesText: (r.sources || []).join(', '),
      targetText: r.target || '',
    }));
    await reloadRelay();
  } catch (e) {
    push(e instanceof Error ? e.message : String(e), true);
  }
}
async function reloadRelay(): Promise<void> {
  try {
    const st = await api<RelayStatusRes>('GET', '/relay/status');
    relay.value = st;
    const mine = (st.listeners || []).find((l) => l.group === props.groupId);
    listenerUp.value = !!mine && st.running;
  } catch {
    // статус справочный: ошибка опроса не мешает редактировать правила
    relay.value = null;
    listenerUp.value = false;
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
    await api<{ saved: boolean }>(
      'PUT',
      `/mt/groups/${encodeURIComponent(props.groupId)}/override`,
      { enabled: enabled.value, rules },
    );
    await reload();
    push(enabled.value ? 'IP Override применён MagiTrickle' : 'IP Override выключен');
  } catch (e) {
    push(e instanceof Error ? e.message : String(e), true);
  } finally {
    busy.value = false;
  }
}
</script>

<template>
  <div class="sect">
    IP Override
    <UiHelp
      text="Подмена адреса назначения: соединения группы к указанным адресам уходят в интерфейс группы вместо обычного маршрута. Для IPv4-адресов дата-центров, которые ходят только по IPv6 (например, Telegram). Исполняется MagiTrickle (форк rev27+): правила сохраняются в настройках группы, трафик перехватывается netfilter-правилами группы."
    />
  </div>
  <div class="hrow">
    <UiSwitch
      v-model="enabled"
      label="Включить подмену для группы"
    />
    <UiHelp
      text="Правила применяются MagiTrickle после «Применить»; при выключении перехват и listener снимаются. Обычная маршрутизация группы не затрагивается."
    />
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
    <UiHint
      text="Порядок правил значим: первое подходящее активное правило побеждает. Шаблон подставляет черновик - до «Применить» ничего не меняется; импорт JSON применяется сразу. Исходные адреса - IPv4 (подмена учитывает победившую группу и её источники)."
    />
  </template>
  <template v-if="relay">
    <div class="sect">
      Статус
      <UiHelp text="Данные Native Relay MagiTrickle: listener группы, активные соединения, успехи/ошибки подмены." />
    </div>
    <div class="status">
      <template v-if="listenerUp">
        listener: работает · активно {{ (relay.listeners || []).find((l) => l.group === groupId)?.active ?? 0 }} ·
        успешно {{ (relay.listeners || []).find((l) => l.group === groupId)?.ok ?? 0 }} ·
        ошибок {{ (relay.listeners || []).find((l) => l.group === groupId)?.failed ?? 0 }}
      </template>
      <template v-else>
        listener не запущен (функция выключена или группа не применена)
      </template>
    </div>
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