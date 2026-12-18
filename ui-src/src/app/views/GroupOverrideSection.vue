<script setup lang="ts">
import { computed, ref, watch } from 'vue';
import { api } from '../../api/client';
import { UiBadge, UiButton, UiHelp, UiHint, UiIcon, UiInput, UiSwitch, UiTextarea } from '../../components/ui';
import { useToast } from '../../stores/toast';
import { useConfirm } from '../../stores/confirm';
import { useGroups } from '../../stores/groups';
import type { RelayStatusRes } from '../../api/types';
import { splitIps } from './poolSettingsLogic';
import { mergeTelegramRules, sameOverrideRules, telegramCoverageGaps, telegramOverrideConflicts, telegramTemplate } from './overrideLogic';
import { BINDING_BROKEN_HINT, BINDING_BROKEN_TEXT, IPV6_BROKEN } from './groupsLogic';
import { ipv6BadgeOf } from './ifacesLogic';

// Секция «IP Override» в настройках группы (перенос Native Relay в
// MagiTrickle, ТЗ §15): правила подмены адреса назначения живут в модели
// группы MT (Group.ipOverride) и исполняются MagiTrickle (форк rev27+);
// панель только управляет. Статус relay - прокси GET /relay/status
// MagiTrickle. До rev27 секция не показывается (overrideCapable).
const props = defineProps<{ groupId: string; open: boolean }>();
const { push } = useToast();
const { confirm } = useConfirm();
const { state: groupsState, refresh: refreshGroups } = useGroups();

interface OverrideRuleView {
  on: boolean;
  sourcesText: string;
  targetText: string;
}

const enabled = ref(false);
// черновик правил: текстовые поля редактируются, в payload уходят
// разобранные sources (порядок правил значим - порядок строк = приоритет)
const drafts = ref<OverrideRuleView[]>([]);
// при открытии окна список правил свёрнут (слово владельца 17.12.2026):
// состояние видно счётчиками в заголовке, разворачивание - по клику
const collapsed = ref(true);
const showImport = ref(false);
const importText = ref('');
const busy = ref(false);
const pendingCoverage = ref<string[]>([]);
const relay = ref<RelayStatusRes | null>(null);
// группа в списке правил найдена - правило реально исполняется MT
const listenerUp = ref(false);
const relayApplyError = ref('');
const activeConnections = computed(() =>
  relay.value?.groups?.find((g) => g.groupId === props.groupId)?.connections || [],
);

const groupInterface = computed(() => groupsState.groups.find((g) => g.id === props.groupId)?.interface || '');
// автопилот приостановил привязку на интерфейсе без v6 (слово владельца
// 19.12.2026): в окне тумблер показывается включённым - привязка
// «вооружена», ждёт v6
const suspended = computed(() => groupsState.groups.find((g) => g.id === props.groupId)?.bindingSuspended === true);
const ipv6Status = ref('unknown');
const ipv6StatusTargets = ref('');
function ipv6TargetsSignature(enabled: boolean, rules: { on?: boolean; target?: string }[]): string {
  if (!enabled) return '';
  return [...new Set(rules
    .filter((r) => r.on !== false && r.target?.includes(':'))
    .map((r) => r.target!.trim()))].sort().join('\n');
}
const draftIPv6Targets = computed(() => ipv6TargetsSignature(
  enabled.value,
  drafts.value.map((r) => ({ on: r.on, target: r.targetText })),
));
const displayedIPv6Status = computed(() => draftIPv6Targets.value === ipv6StatusTargets.value ? ipv6Status.value : 'unknown');
const ipv6Badge = computed(() => ipv6BadgeOf(displayedIPv6Status.value));
const hasIPv6Targets = computed(() => enabled.value && drafts.value.some((r) => r.on && r.targetText.includes(':')));
// бейдж «привязка деактивирована» (слово владельца 17.12.2026): тот же
// признак, что на карточке группы, но с учётом несохранённых правок
const bindingDead = computed(() => hasIPv6Targets.value && IPV6_BROKEN.includes(displayedIPv6Status.value));
const ipv6Warning = computed(() => {
  if (!hasIPv6Targets.value) return '';
  switch (displayedIPv6Status.value) {
    case 'not_configured': return 'В таблице есть IPv6-цели, но на выбранном интерфейсе IPv6-маршруты не настроены.';
    case 'probe_not_configured': return 'IPv6-маршруты есть, но IPv6-проба не настроена; задайте цель, чтобы проверять доступность.';
    case 'no_route': return 'IPv6-цель или адрес IPv6-пробы не входит в маршруты выбранного интерфейса (AllowedIPs).';
    case 'unreachable': return 'IPv6-проба настроена и маршрут найден, но цель не отвечает через выбранный интерфейс.';
    case 'unknown': return 'IPv6-доступность выбранного интерфейса не удалось определить; причина не подтверждена.';
    default: return '';
  }
});

// грязь-гейт «Применить» (слово владельца 17.12.2026): база - полезная
// нагрузка PUT, снятая с сервера при открытии; пустая база = конфиг ещё
// не загружен, кнопку не зажигать. Подсети покрытия зажигают тоже - их
// применяет тот же «Применить»
const baseline = ref('');
function overridePayload(): { enabled: boolean; rules: { on: boolean; sources: string[]; target: string }[] } {
  return {
    enabled: enabled.value,
    rules: drafts.value
      .filter((d) => d.sourcesText.trim() || d.targetText.trim())
      .map((d) => ({
        on: d.on,
        sources: splitIps(d.sourcesText),
        target: d.targetText.trim(),
      })),
  };
}
const dirty = computed(() =>
  baseline.value !== '' && (pendingCoverage.value.length > 0 || JSON.stringify(overridePayload()) !== baseline.value));
const rulesOnCnt = computed(() => drafts.value.filter((d) => d.on).length);
const rulesSummary = computed(() => {
  const total = drafts.value.length;
  if (!total) return 'правил нет';
  return `${total} всего · включено ${rulesOnCnt.value} · выключено ${total - rulesOnCnt.value}`;
});

watch(
  () => props.open,
  async (v) => {
    if (!v) return;
    showImport.value = false;
    importText.value = '';
    await reload();
    // пустой список разворачиваем сразу - нечего сворачивать, сразу видны кнопки
    collapsed.value = drafts.value.length > 0;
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
async function applyTemplate(): Promise<void> {
  const template = telegramTemplate();
  const group = groupsState.groups.find((g) => g.id === props.groupId);
  const gaps = telegramCoverageGaps(template, group?.rules || []);
  const existing = drafts.value.map((r) => ({
    on: r.on,
    sources: splitIps(r.sourcesText),
    target: r.targetText.trim(),
  }));
  const merged = mergeTelegramRules(template, existing);
  if (sameOverrideRules(merged, existing)) {
    if (gaps.length) await offerCoverageRules(gaps);
    push('Шаблон Telegram уже полностью добавлен - дублей нет');
    return;
  }
  const conflicts = telegramOverrideConflicts(template, existing);
  const preview = template.map((r) => `${r.sources.join(', ')} → ${r.target}`).join('\n');
  const conflictText = conflicts.length
    ? `\n\nШаблон получит приоритет над этими активными правилами:\n${conflicts.map((r) => `${r.sources.join(', ')} → ${r.target}`).join('\n')}`
    : '';
  const coverage = gaps.length
    ? `\n\nНе покрыты обычными правилами этой группы:\n${gaps.join(', ')}\nПредложим добавить эти подсети отдельным подтверждением.`
    : '\n\nВсе источники шаблона покрыты обычными правилами этой группы.';
  const ok = await confirm({
    title: 'Применить Telegram IPv6 шаблон?',
    text: `Полный шаблон из 11 правил будет помещён в начало в исходном порядке. Остальные пользовательские правила сохранятся после шаблона в прежнем порядке:\n${preview}${conflictText}${coverage}`,
    okLabel: 'Применить шаблон',
  });
  if (!ok) return;
  if (gaps.length) await offerCoverageRules(gaps);
  drafts.value = merged.map((r) => ({
    on: r.on !== false,
    sourcesText: r.sources.join(', '),
    targetText: r.target,
  }));
  push('Telegram IPv6 шаблон подготовлен; нажмите «Применить» для сохранения');
}

async function offerCoverageRules(gaps: string[]): Promise<void> {
  const ok = await confirm({
    title: 'Добавить недостающие подсети в эту группу?',
    text: `Без обычных правил группы IP Override не получит её классификацию. Будут добавлены только отсутствующие IPv4-подсети:\n${gaps.join('\n')}`,
    okLabel: 'Добавить подсети',
  });
  if (!ok) return;
  pendingCoverage.value = [...new Set([...pendingCoverage.value, ...gaps])];
  push('Подсети подготовлены; нажмите «Применить», чтобы сохранить всё вместе');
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
    const r = await api<{ imported: number; rules: { on?: boolean; sources?: string[]; target?: string }[] }>(
      'POST',
      `/mt/groups/${encodeURIComponent(props.groupId)}/override/import?preview=true`,
      parsed,
    );
    drafts.value = r.rules.map((rule) => ({
      on: rule.on !== false,
      sourcesText: (rule.sources || []).join(', '),
      targetText: rule.target || '',
    }));
    enabled.value = true;
    pendingCoverage.value = [];
    push(`Импорт подготовлен в редакторе: ${r.imported} правил; нажмите «Применить» для сохранения`);
    showImport.value = false;
    importText.value = '';
  } catch (e) {
    push(e instanceof Error ? e.message : String(e), true);
  }
}
// черновик не владеет привязкой: окно пишет в MT напрямую
// привязка пишется в MT напрямую (setGroupOverride), мимо черновика:
// Применить в этом окне применяет немедленно при любом режиме автосохранения
async function reload(): Promise<void> {
  try {
    const st = await api<{ enabled: boolean; rules?: { on?: boolean; sources?: string[]; target?: string }[]; ipv6Status?: string }>(
      'GET',
      `/mt/groups/${encodeURIComponent(props.groupId)}/override`,
    );
    enabled.value = !!st.enabled;
    // автопилот держит привязку выключенной в MT до возврата v6 - для
    // владельца это «вооружена, приостановлена», тумблер показывает вкл
    if (!enabled.value && suspended.value) {
      enabled.value = true;
    }
    ipv6Status.value = st.ipv6Status || 'unknown';
    const rules = st.rules || [];
    ipv6StatusTargets.value = ipv6TargetsSignature(!!st.enabled, rules);
    pendingCoverage.value = [];
    drafts.value = rules.map((r) => ({
      on: r.on !== false,
      sourcesText: (r.sources || []).join(', '),
      targetText: r.target || '',
    }));
    baseline.value = JSON.stringify({
      enabled: enabled.value,
      rules: rules.map((r) => ({ on: r.on !== false, sources: r.sources || [], target: r.target || '' })),
    });
    await reloadRelay();
  } catch (e) {
    push(e instanceof Error ? e.message : String(e), true);
  }
}
async function reloadRelay(): Promise<void> {
  try {
    const st = await api<RelayStatusRes>('GET', '/relay/status');
    relay.value = st;
    const mine = (st.groups || []).find((g) => g.groupId === props.groupId);
    listenerUp.value = !!mine && st.running;
    relayApplyError.value = mine?.applyError || '';
  } catch {
    // статус справочный: ошибка опроса не мешает редактировать правила
    relay.value = null;
    listenerUp.value = false;
    relayApplyError.value = '';
  }
}
async function save(): Promise<void> {
  if (busy.value || !dirty.value) return;
  busy.value = true;
  try {
    const payload = overridePayload();
    const r = await api<{ saved: boolean; addedGroupSubnets?: number }>(
      'PUT',
      `/mt/groups/${encodeURIComponent(props.groupId)}/override`,
      {
        ...payload,
        ...(payload.enabled && pendingCoverage.value.length ? { addGroupSubnets: pendingCoverage.value } : {}),
      },
    );
    const addedCoverage = r.addedGroupSubnets || 0;
    const skippedCoverage = !enabled.value && pendingCoverage.value.length > 0;
    pendingCoverage.value = [];
    await reload();
    await refreshGroups(true);
    push(`${enabled.value ? 'IP Override применён MagiTrickle' : 'IP Override выключен'}${addedCoverage ? `; добавлено подсетей: ${addedCoverage}` : ''}${skippedCoverage ? '; подсети не добавлены, так как функция выключена' : ''}`);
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
    <UiBadge
      v-if="suspended"
      variant="warn"
      text="приостановлена · нет IPv6"
      tooltip="Привязка включена, но приостановлена автопилотом: у текущего интерфейса нет рабочего IPv6. При появлении v6 включится автоматически"
    />
    <UiHelp
      v-if="suspended"
      text="Сейчас перехват снят: трафик к целям идёт обычным маршрутом туннеля. Тумблер показывает вооружённое состояние - не выключайте его, чтобы привязка заработала при появлении v6."
    />
    <UiHelp
      text="Правила применяются MagiTrickle после «Применить»; при выключении перехват и listener снимаются. Обычная маршрутизация группы не затрагивается."
    />
  </div>
  <template v-if="enabled">
    <details
      class="rulesbox"
      :open="!collapsed"
    >
      <summary @click.prevent="collapsed = !collapsed">
        правила: {{ rulesSummary }}
      </summary>
      <div
        v-for="(d, i) in drafts"
        :key="i"
        class="rule"
        :class="{ dimmed: !d.on }"
      >
        <div class="rhead">
          <span class="rnum">{{ i + 1 }}</span>
          <UiBadge
            :text="d.on ? 'активно' : 'выключено'"
            :variant="d.on ? 'ok' : 'muted'"
          />
          <span class="ract">
            <UiButton
              variant="icon"
              :disabled="i === 0"
              tooltip="выше (выше приоритет)"
              @click="moveDraft(i, -1)"
            >
              <UiIcon name="chevron-up" />
            </UiButton>
            <UiButton
              variant="icon"
              :disabled="i === drafts.length - 1"
              tooltip="ниже"
              @click="moveDraft(i, 1)"
            >
              <UiIcon name="chevron-down" />
            </UiButton>
            <UiSwitch
              v-model="d.on"
              :tooltip="d.on ? 'выключить правило' : 'включить правило'"
            />
            <UiButton
              variant="icon"
              danger-icon
              tooltip="удалить правило"
              @click="removeDraft(i)"
            >
              <UiIcon name="trash" />
            </UiButton>
          </span>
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
      </div>
      <template v-if="showImport">
        <UiTextarea
          v-model="importText"
          :rows="5"
          mono
          label="Правила sing-box (route-outbound/route-options): будут загружены в редактор; сохранение — по кнопке «Применить»"
        />
        <div class="hrow">
          <UiButton
            :busy="busy"
            @click="doImport"
          >
            Загрузить в редактор
          </UiButton>
        </div>
      </template>
      <UiHint
        text="Порядок правил значим: первое подходящее активное правило побеждает. Шаблон загружает полный набор из 11 правил в начало в исходном порядке; остальные пользовательские правила сохраняются после него. Шаблон и JSON-импорт меняют только редактор и применяются по кнопке «Применить». Исходные адреса — IPv4 (подмена учитывает победившую группу и её источники)."
      />
      <UiHint
        text="Для пользовательской таблицы IP Override каждый исходный адрес также должен входить в обычные включённые правила этой группы; иначе override не сработает. Источники других групп и их приоритеты не изменяются."
      />
    </details>
    <div
      v-if="groupInterface"
      class="hrow"
    >
      <span>IPv6 интерфейса {{ groupInterface }}:</span>
      <UiBadge
        :text="ipv6Badge.short"
        :variant="ipv6Badge.variant"
      />
      <UiBadge
        v-if="bindingDead"
        :text="BINDING_BROKEN_TEXT"
        variant="warn"
        :tooltip="BINDING_BROKEN_HINT"
      />
    </div>
    <UiHint
      v-if="ipv6Warning"
      :text="ipv6Warning"
    />
    <UiHint
      v-else-if="hasIPv6Targets && displayedIPv6Status === 'not_checked'"
      text="В таблице есть IPv6-цели, но IPv6-проба интерфейса ещё не проверена."
    />
    <UiHint
      v-else-if="hasIPv6Targets && displayedIPv6Status === 'checking'"
      text="В таблице есть IPv6-цели; IPv6-проба интерфейса выполняется."
    />
  </template>
  <div class="hrow">
    <UiButton
      variant="primary"
      :busy="busy"
      :disabled="!dirty"
      :tooltip="dirty ? undefined : 'нет изменений'"
      @click="save"
    >
      Применить
    </UiButton>
  </div>
  <template v-if="relay">
    <div class="sect">
      Статус
      <UiHelp text="Данные Native Relay MagiTrickle: listener, счётчики и активные соединения. Для каждого соединения показаны исходная цель, адрес подмены, IPv4/IPv6 и интерфейс." />
      <UiButton
        variant="icon"
        title="Обновить статус"
        @click="reloadRelay"
      >
        ↻
      </UiButton>
    </div>
    <div class="status">
      <template v-if="listenerUp">
        listener: работает · активно {{ (relay.groups || []).find((g) => g.groupId === groupId)?.active ?? 0 }} ·
        успешно {{ (relay.groups || []).find((g) => g.groupId === groupId)?.ok ?? 0 }} ·
        ошибок {{ (relay.groups || []).find((g) => g.groupId === groupId)?.failed ?? 0 }}
      </template>
      <template v-else>
        listener не запущен
        <span v-if="relayApplyError">: {{ relayApplyError }}</span>
        <span v-else> (функция выключена или группа не применена)</span>
      </template>
    </div>
    <div
      v-for="(conn, i) in activeConnections"
      :key="`${conn.original}-${conn.target}-${i}`"
      class="status"
    >
      <span>{{ conn.family === 'ipv6' ? 'IPv6' : 'IPv4' }}</span>
      <span>{{ conn.original }} → {{ conn.target }}</span>
      <span>через {{ conn.device }}</span>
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
/* выключенное правило чуть серым (паритет строк правил групп) */
.rule.dimmed {
  opacity: 0.45;
}
.rhead {
  display: flex;
  gap: 6px;
  align-items: center;
}
.rnum {
  font-size: 12px;
  color: var(--dim);
}
.ract {
  display: flex;
  gap: 2px;
  align-items: center;
  margin-left: auto;
}
.rulesbox summary {
  cursor: pointer;
  color: var(--dim);
  font-size: 12px;
  user-select: none;
  margin: 8px 0 2px;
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