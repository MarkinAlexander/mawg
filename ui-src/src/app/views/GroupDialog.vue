<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useRouter } from 'vue-router'
import { UiButton, UiCheckbox, UiColor, UiDialog, UiHelp, UiHint, UiIcon, UiInput, UiSelect, type UiSelectOption, UiSwitch } from '../../components/ui'
import { dialogBackWaitClean } from '../../components/ui/dialogBack'
import { useGroups } from '../../stores/groups'
import { useLan } from '../../stores/lan'
import { useToast } from '../../stores/toast'
import type { GroupPolicy, GroupView } from '../../api/types'
import { G } from '../glossary'
import {
  parseSources, POLICY_HINTS, POLICY_OPTIONS, setSegmentSource, sourceCoversRouter,
  srcListInitial, srcModeHints, SRC_MODE_OPTIONS, srcModeInitial,
} from './groupsLogic'

// Диалог группы (легаси editGroupDlg 1364 + egSave 2127): база (имя/цвет/
// интерфейс, у каскадной залочен), источники (режимы all/all+router/list -
// Ф3.7б; у каскадов задаются при создании, старый MT без sources - блок
// скрыт и режим принудительно all) и политика отвала (у blackhole скрыта,
// шлётся onDead:''). mtSetPolicy заменяет политику ЦЕЛИКОМ (server.go) -
// шлются все пять полей.
const props = defineProps<{ group: GroupView | null }>();
const open = defineModel<boolean>('open', { default: false });

const { state, updateGroup, setPolicy } = useGroups();
const { push } = useToast();
const lan = useLan();
const router = useRouter();

// якорь «к наборам» из предупреждения: диалог закрывается, «Интерфейсы»
// скроллятся к карточке наборов (?bundles=1, глубокая ссылка как к пулу).
// dialogBackWaitClean - как SearchDialog.go: закрывающийся диалог снимает
// свою запись истории back()-ом, без ожидания он откатил бы router.push
async function goBundles(): Promise<void> {
  open.value = false;
  await dialogBackWaitClean();
  if (router) await router.push({ path: '/next/interfaces', query: { bundles: '1' } });
}

const name = ref('');
const color = ref('#4a9eff');
const iface = ref('');
const onDead = ref<'' | 'direct' | 'iface'>('');
const policyIface = ref('');
const srcMode = ref<'' | 'all' | 'all+router' | 'list'>('all');
const srcList = ref('');
const srcRouter = ref(false);
// галка стоит = чекер включён (по умолчанию); в политике хранится обратное:
// tgCheck "off" только когда выключен
const tgCheck = ref(true);
const busy = ref(false);

const isCascade = computed(() => !!props.group?.cascade);
// группа в наборе: набор владеет интерфейсом (и смыслом запасного канала) -
// правки маршрута здесь он перезапишет в течение минуты
const inBundle = computed(() => !!props.group?.bundle);
const isBlock = computed(() => iface.value === 'blackhole');
// IP Override убран из настроек группы (слово владельца 16.12.2026):
// «Привязка IP» - отдельное окно с кнопки в строке группы
const srcSupported = computed(() => state.sourcesCapable);
const srcHints = computed(() => srcModeHints(state.localOnlyCapable));
const srcVisible = computed(() => !isCascade.value && srcSupported.value);
const srcListVisible = computed(() => srcMode.value === 'list');

// сегменты локалки (домашняя + гостевые): галочки вместо ручного ввода
const segments = computed(() => lan.state.segments);
// подсеть, накрывшая адрес роутера (гостевой сегмент): легальна, но
// галка «Включая роутер» с ней бэкенд отвергает - гасим её сами
const srcCoversRouter = computed(() =>
  parseSources(srcList.value).some((s) => sourceCoversRouter(s, lan.state.routerAddrs)),
);
watch(srcCoversRouter, (v) => {
  if (v) srcRouter.value = false;
});

function segChecked(cidr: string): boolean {
  return parseSources(srcList.value).includes(cidr);
}
function segToggle(cidr: string, on: boolean): void {
  srcList.value = setSegmentSource(srcList.value, cidr, on);
}

// интерфейсы группы (легаси 1370-1376)
const ifaceOptions = computed<UiSelectOption[]>(() => {
  const list = state.ifaces.map((i) => ({
    value: i.device,
    label: i.device + (i.title && i.title !== i.device ? ' - ' + i.title : ''),
  }));
  const out = list.filter((o) => o.value !== 'blackhole');
  out.push({ value: 'blackhole', label: 'blackhole - (блокировать трафик)' });
  const cur = iface.value;
  if (cur && !out.some((o) => o.value === cur)) out.push({ value: cur, label: cur });
  return out;
});

// запасной интерфейс (легаси 1392-1394)
const policyIfaceOptions = computed<UiSelectOption[]>(() => {
  const list = state.ifaces.filter((i) => i.device !== 'blackhole');
  const out = list.map((i) => ({
    value: i.device,
    label: i.device + (i.title && i.title !== i.device ? ' - ' + i.title : ''),
  }));
  const cur = policyIface.value;
  if (cur && !out.some((o) => o.value === cur)) out.push({ value: cur, label: cur });
  return out;
});

watch(open, (v) => {
  if (!v) return;
  const g = props.group;
  if (!g) return;
  name.value = g.name;
  color.value = /^#[0-9a-fA-F]{6}$/.test(g.color || '') ? g.color! : '#4a9eff';
  iface.value = g.interface;
  const pol: GroupPolicy = g.policy || {};
  onDead.value = pol.onDead || '';
  policyIface.value = pol.iface || '';
  // кто ходит в группу (легаси 1379-1389)
  srcMode.value = srcModeInitial(g);
  srcList.value = srcListInitial(g);
  srcRouter.value = !!pol.sourcesRouter;
  tgCheck.value = pol.tgCheck !== 'off';
  if (!srcSupported.value && !isCascade.value) srcMode.value = 'all';
  if (srcVisible.value) void lan.refresh();
});

async function save(): Promise<void> {
  const g = props.group;
  const nm = name.value.trim();
  if (!g || !nm) return;
  // источники: у каскадов задаются при создании - глушим (легаси 2141-2142);
  // старый MT без sources - режим принудительно all (легаси 1386-1389)
  const mode: GroupPolicy['sourcesMode'] = isCascade.value ? '' : (srcSupported.value ? srcMode.value : 'all');
  const sources = isCascade.value || !srcSupported.value ? [] : parseSources(srcList.value);
  // подсеть с адресом роутера в списке: галка бэкендом отвергается - не шлём
  const router = mode === 'list' && srcRouter.value && !srcCoversRouter.value;
  if (!isCascade.value && srcSupported.value && srcMode.value === 'list' && !sources.length && !srcRouter.value) {
    push('Пустой список: добавьте IP или включите роутер', true);
    return;
  }
  busy.value = true;
  try {
    const policy: GroupPolicy = {
      onDead: isBlock.value ? '' : onDead.value,
      iface: isBlock.value ? '' : policyIface.value,
      sourcesMode: mode,
      sources,
      sourcesRouter: router,
      ...(!tgCheck.value ? { tgCheck: 'off' as const } : {}),
    };
    await updateGroup(g.id, { name: nm, color: color.value, interface: iface.value });
    await setPolicy(g.id, policy);
    open.value = false;
  } catch (e) {
    push(e instanceof Error ? e.message : String(e), true);
  }
  busy.value = false;
}
</script>

<template>
  <UiDialog
    v-model:open="open"
    title="Изменить группу"
    :busy="busy"
    width="440px"
  >
    <UiInput
      v-model="name"
      label="Имя"
    />
    <UiColor
      v-model="color"
      label="Цвет"
      tooltip="цвет группы"
    />
    <div
      v-if="inBundle"
      class="bundlenote"
    >
      <span class="bicon"><UiIcon name="warn" /></span>
      <span class="btext">
        Маршрут группы управляется набором «{{ props.group?.bundle }}»{{ tgCheck ? ' и чекером Telegram' : '' }}: {{ tgCheck ? 'чекер держит группу на участнике, через который отвечают дата-центры Telegram, и раз в минуту перезапишет выбор, сделанный здесь' : 'набор держит группу на первом здоровом участнике и раз в минуту перезапишет выбор, сделанный здесь' }}. Чтобы настроить маршрут в этом диалоге - уберите группу из набора.
        <a
          role="button"
          tabindex="0"
          class="blink"
          @click="goBundles"
          @keydown.enter="goBundles"
        >Открыть наборы →</a>
      </span>
    </div>
    <UiSelect
      v-model="iface"
      :options="ifaceOptions"
      label="Интерфейс"
      :disabled="isCascade || inBundle"
      :tooltip="isCascade ? 'интерфейс каскадной группы задается при создании каскада' : ''"
    />

    <template v-if="srcVisible">
      <UiSelect
        v-model="srcMode"
        :options="SRC_MODE_OPTIONS"
        label="Кто ходит в группу"
        :hint="srcHints[srcMode] || ''"
      />
      <template v-if="srcListVisible">
        <div class="hrow">
          <UiInput
            v-model="srcList"
            label="IP или подсети, через запятую"
            placeholder="192.168.1.50, 192.168.2.0/24"
            mono
            class="secret"
          />
          <UiHelp :text="G.cidr" />
        </div>
        <template v-if="segments.length">
          <div class="seglabel">
            Локальные сети роутера
            <UiHelp text="подсети интерфейсов роутера, включая гостевые сегменты; галочка добавляет подсеть в список" />
          </div>
          <UiCheckbox
            v-for="s in segments"
            :key="s.cidr"
            :model-value="segChecked(s.cidr)"
            :label="s.title ? s.title + ' - ' + s.cidr : s.cidr"
            @update:model-value="(v: boolean) => segToggle(s.cidr, v)"
          />
        </template>
        <UiSwitch
          v-model="srcRouter"
          label="Включая роутер"
          :hint="srcCoversRouter ? 'в списке подсеть с адресом роутера (гостевой сегмент): сам роутер останется напрямую' : 'его адреса добавятся в источники сами'"
          :disabled="srcCoversRouter"
        />
      </template>
    </template>
    <UiHint
      v-else-if="!isCascade && !srcSupported"
      text="Подключённый MagiTrickle не поддерживает источники (нужен форк 0.8.2-rev3+). Обновите его - режимы появятся здесь."
    />

    <UiSwitch
      v-if="props.group?.tgOffered"
      v-model="tgCheck"
      label="Чекер Telegram"
      :hint="tgCheck ? 'Дата-центры Telegram проверяются прикладным запросом через туннель: при отказе группа уходит на запасной и возвращается сама' : 'Выключен: дата-центры Telegram не проверяются, туннель выбирают набор или политика группы'"
    />

    <template v-if="!isBlock">
      <UiSelect
        v-model="onDead"
        :options="POLICY_OPTIONS"
        label="Если основной интерфейс недоступен"
        :hint="POLICY_HINTS[onDead] || ''"
        :disabled="inBundle"
      />
      <template v-if="onDead === 'iface'">
        <UiSelect
          v-model="policyIface"
          :options="policyIfaceOptions"
          label="Запасной интерфейс"
          :disabled="inBundle"
        />
      </template>
      <UiHint
        v-if="inBundle"
        text="Отказ канала здесь тоже идёт по набору (следующий участник и возврат). Настройка заработает, только если убрать группу из набора."
      />
    </template>
    <UiHint
      v-else
      text="Блокировка (blackhole): трафик группы отбрасывается - ни в туннель, ни напрямую. Политика на случай пропажи канала не применяется."
    />

    <template #footer>
      <UiButton @click="open = false">
        Отмена
      </UiButton>
      <UiButton
        variant="primary"
        :busy="busy"
        @click="save"
      >
        Сохранить
      </UiButton>
    </template>
  </UiDialog>
</template>


<style scoped>
/* предупреждение о наборе - над полем «Интерфейс», с треугольником:
   владелец правит маршрут «в шестерёнке» не замечая, что группа в наборе */
.bundlenote {
  display: flex;
  gap: 6px;
  align-items: flex-start;
  margin-top: 8px;
  padding: 6px 8px;
  border: 1px solid var(--warn);
  border-radius: 6px;
  color: var(--warn);
  font-size: 12px;
  line-height: 1.45;
}
.bicon {
  display: inline-flex;
  flex: none;
  margin-top: 1px;
}
.blink {
  color: inherit;
  text-decoration: underline;
  cursor: pointer;
  white-space: nowrap;
}
.seglabel {
  display: flex;
  align-items: center;
  gap: 4px;
  margin-top: 10px;
  font-size: 12px;
  color: var(--dim);
}
</style>
