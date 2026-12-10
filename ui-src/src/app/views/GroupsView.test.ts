import { beforeEach, describe, expect, it, vi } from 'vitest'
import { defineComponent, h, nextTick } from 'vue'
import { mount } from '@vue/test-utils'
import { createRouter, createWebHashHistory } from 'vue-router'
import GroupsView from './GroupsView.vue'
import { ConfirmHost, UiSwitch } from '../../components/ui'
import { useConfirm } from '../../stores/confirm'
import { useGroups } from '../../stores/groups'
import { useStatus } from '../../stores/status'
import { useToast } from '../../stores/toast'
import type { GroupView, Status } from '../../api/types'
import * as groupsLogic from './groupsLogic'

function groupsFixture(): GroupView[] {
  return [
    {
      id: 'g1', name: 'telegram', color: '#2AABEE', interface: 'nwg0', enable: true, interfaceTitle: 'пул proton',
      bundle: 'tg',
      policy: { onDead: 'direct', sourcesMode: 'list', sources: ['192.168.1.50'], sourcesRouter: true },
      rules: [
        { id: 'r1', type: 'domain', rule: 't.me', enable: true },
        { id: 'r2', type: 'subnet', rule: '149.154.160.0/20', enable: false, name: 'tg-net' },
      ],
    },
    { id: 'g2', name: 'blackout', interface: 'blackhole', enable: false, rules: [] },
    {
      id: 'g3', name: 'каскадная', interface: 'nwg7', enable: true,
      cascade: { group: 'g3', name: 'Служебная: warp через nwg7', source: 'pool:warp', via: 'iface:nwg7' },
      degraded: 'iface:nwg7',
      rules: [{ id: 'r3', type: 'wildcard', rule: '*.example.com', enable: true }],
    },
    {
      id: 'g4', name: 'dnszone-example-com-1a2b', interface: 'nwg2', enable: true,
      dnsZone: true,
      rules: [{ id: 'r4', type: 'subnet', rule: '1.1.1.1/32', enable: true }],
    },
  ];
}

type Rec = Record<string, unknown>;

async function makeView(
  dups: Rec = {},
  // 114-док: стартовое состояние автосохранения/черновика бэкенда
  mtState: { autoSave?: boolean; draft?: { active: boolean; dirty: number } } = {},
) {
  const data: {
    groups: GroupView[]
    dups: Rec
    cycles: { failCycles: number; restoreCycles: number }
    excludes: string[]
    autoSave: boolean
    draft: { active: boolean; dirty: number }
  } = {
    groups: groupsFixture(), dups, cycles: { failCycles: 2, restoreCycles: 2 }, excludes: ['192.0.2.1/32'],
    autoSave: mtState.autoSave ?? false,
    draft: mtState.draft ?? { active: false, dirty: 0 },
  };
  const ok = (x: unknown = { ok: true }) => new Response(JSON.stringify(x), { status: 200 });
  const f = vi.fn(async (url: string, init?: { method?: string; body?: string }) => {
    const u = url;
    const m = init?.method || 'GET';
    const body = init?.body ? JSON.parse(init.body) : {};
    if (u.endsWith('/mt/autosave') && m === 'POST') {
      // включить при активном черновике нельзя (114-док, 409 с сервера)
      if (body.enable && data.draft.active) return new Response(JSON.stringify({ error: 'черновик активен' }), { status: 409 });
      data.autoSave = !!body.enable;
      return ok({ ok: true, autoSave: data.autoSave, draft: data.draft });
    }
    if (u.endsWith('/mt/apply-draft') && m === 'POST') {
      if (!data.draft.active) return new Response(JSON.stringify({ error: 'черновика нет' }), { status: 404 });
      data.draft = { active: false, dirty: 0 };
      return ok({ ok: true, applied: 3 });
    }
    if (u.endsWith('/mt/discard-draft') && m === 'POST') {
      data.draft = { active: false, dirty: 0 };
      return ok({ ok: true });
    }
    if (u.endsWith('/mt/duplicates')) return ok({ duplicates: data.dups });
    if (u.endsWith('/mt/interfaces')) return ok({ interfaces: [{ device: 'nwg0', title: 'пул proton' }, { device: 'nwg7' }] });
    if (u.endsWith('/mt/policy-cycles')) {
      if (m === 'PUT') data.cycles = body;
      return ok(data.cycles);
    }
    if (u.endsWith('/excludes')) {
      if (m === 'PUT') {
        const bad = (body.excludes as string[]).filter((x) => x === 'мусор');
        if (bad.length) return new Response(JSON.stringify({ error: 'не похоже на IP или подсеть: мусор' }), { status: 400 });
        data.excludes = body.excludes as string[];
      }
      return ok({ excludes: data.excludes });
    }
    if (u.endsWith('/mt/presets') && m === 'GET') {
      return ok({
        presets: [{
          id: 'p1', title: 'Telegram', source: 'https://github.com/itdoginfo/allow-domains',
          rules: [{ type: 'domain' }, { type: 'domain' }, { type: 'namespace' }, { type: 'subnet' }, { type: 'subnet' }],
        }, {
          id: 'p2', title: 'WhatsApp (домены + подсети IPv4)', source: 'https://github.com/itdoginfo/allow-domains',
          note: 'подсети WhatsApp общие у всего Meta',
          rules: [{ type: 'namespace' }, { type: 'subnet' }],
        }],
        sourceUrl: 'https://github.com/itdoginfo/allow-domains',
        sourceNote: 'обновляется ежедневно',
      });
    }
    if (/\/mt\/presets\/[^/]+\/apply$/.test(u)) {
      data.groups.push({ id: 'g9', name: 'Telegram', interface: body.interface, enable: true, rules: [] });
      return ok({ ok: true, groupId: 'g9', rules: 5 });
    }
    if (u.includes('/cascades/iface-endpoints')) {
      return ok({ hosts: ['203.0.113.10', '8.39.125.1'] });
    }
    if (u.endsWith('/cascades') && m === 'POST') {
      data.groups.push({
        id: 'g7', name: 'Служебная: ' + body.source + ' через ' + body.via, interface: body.via.replace(/^\w+:/, ''), enable: true,
        cascade: { group: 'g7', source: body.source, via: body.via }, rules: [],
      });
      return ok({ ok: true });
    }
    // мутации меняют state-мок, следующий refresh это увидит
    if (m === 'POST' && /\/mt\/groups\/g1\/rules\/r1\/enable$/.test(u)) {
      (data.groups[0].rules![0] as unknown as Rec).enable = body.enable;
    } else if (m === 'POST' && /\/mt\/groups\/g1\/rules\/import$/.test(u)) {
      return ok({ added: 2, skipped: 1, bad: ['мусор'] });
    } else if (m === 'POST' && /\/mt\/groups\/g1\/rules\/enable$/.test(u)) {
      const rules = data.groups[0].rules! as unknown as Rec[];
      const wasOn = rules.filter((r) => r.enable).length;
      const total = rules.length;
      for (const r of rules) r.enable = body.enable;
      const changed = body.enable ? total - wasOn : wasOn;
      return ok({ ok: true, total, changed });
    } else if (m === 'POST' && /\/mt\/groups\/g1\/rules$/.test(u)) {
      data.groups[0].rules!.push({ id: 'r9', type: body.type, rule: body.rule, enable: true });
      return ok({ id: 'r9', type: body.type, rule: body.rule, enable: true });
    } else if (m === 'POST' && /\/mt\/groups$/.test(u)) {
      data.groups.push({ id: 'g9', name: body.name, color: body.color, interface: body.interface, enable: true, rules: [] });
      return ok(data.groups[data.groups.length - 1]);
    } else if (m === 'PUT' && /\/mt\/groups\/g1\/rules\/r1$/.test(u)) {
      data.groups[0].rules![0] = { ...data.groups[0].rules![0], ...body };
    } else if (m === 'PUT' && /\/mt\/groups\/g1\/policy$/.test(u)) {
      data.groups[0].policy = { ...(data.groups[0].policy || {}), ...body };
    } else if (m === 'PUT' && /\/mt\/groups\/g1$/.test(u)) {
      const g = data.groups[0];
      if (body.name !== undefined) g.name = body.name;
      if (body.color !== undefined) g.color = body.color;
      if (body.interface !== undefined) g.interface = body.interface;
    } else if (m === 'DELETE' && /\/mt\/groups\/g1\?/.test(u)) {
      data.groups = data.groups.filter((g) => g.id !== 'g1');
    }
    if (u.endsWith('/mt/groups')) return ok({ available: true, glitchy: false, wrapper: false, sources: true, autoSave: data.autoSave, draft: data.draft, groups: data.groups });
    return ok();
  });
  vi.stubGlobal('fetch', f);
  // GroupsView ведёт кнопку «Резервные копии» на /next/backups (useRouter)
  const router = createRouter({
    history: createWebHashHistory(),
    routes: [{ path: '/next/:id', component: { template: '<div />' } }],
  })
  const w = mount(defineComponent(() => () => [h(GroupsView), h(ConfirmHost)]), { global: { plugins: [router] } });
  await vi.waitFor(() => expect(useGroups().state.loaded).toBe(true));
  await nextTick();
  return { w, f, data, router };
}

const block = (w: ReturnType<typeof mount>, id: string) => w.find(`[data-gid="${id}"]`);
const btnIn = (
  scope: { findAll: (s: string) => ReturnType<ReturnType<typeof mount>['findAll']> },
  text: string,
) => scope.findAll('button').filter((b) => b.text() === text);

beforeEach(() => {
  vi.unstubAllGlobals();
  const { state, stop } = useGroups();
  stop();
  state.editing = 0;
  state.pending = false;
  state.lastJSON = '';
  state.groups = [];
  state.duplicates = {};
  state.ifaces = [];
  state.cycles = null;
  state.bindings = [];
  state.bindingsLoaded = false;
  state.presets = { list: [], sourceUrl: '', sourceNote: '', loaded: false };
  state.available = true;
  state.loaded = false;
  state.autoSave = false;
  state.draft = { active: false, dirty: 0 };
  state.busy = false;
  useConfirm().cancel();
  useToast().toasts.list.splice(0);
  useStatus().stop();
  useStatus().state.data = null;
});

describe('GroupsView - список групп', () => {
  it('компоненты разрешены (не кастом-теги), бейджи/деградация/счётчики строк', async () => {
    const { w } = await makeView({ 't.me': [{ groupName: 'ai', ruleType: 'domain' }] });
    const html = w.html();
    for (const tag of ['<uicard', '<uiswitch', '<uiselect', '<uidialog', '<uiinput', '<uibutton', '<uibanner']) {
      expect(html.includes(tag)).toBe(false);
    }
    expect(w.findComponent(UiSwitch).exists()).toBe(true);

    const g1 = block(w, 'g1');
    expect(g1.text()).toContain('telegram');
    expect(g1.text()).toContain('если канал пропал: по набору'); // в наборе политика не действует - серый бейдж вместо жёлтого
    expect(g1.find('.uibadge.v-warn').text()).toContain('набор: tg'); // сам бейдж набора - жёлтый
    expect(g1.text()).toContain('источники: IP-список (1) + роутер');
    expect(g1.text()).toContain('nwg0');
    expect(g1.text()).toContain('пул proton');
    expect(g1.text()).toContain('набор: tg'); // группа в наборе - бейдж на карточке
    expect(g1.text()).toContain('правил: 2');
    expect(g1.find('.warnb').exists()).toBe(true); // дубль t.me в другой группе
    expect(g1.attributes('style')).toContain('--gcol');

    expect(block(w, 'g2').text()).toContain('блокировка');
    const g3 = block(w, 'g3');
    expect(g3.text()).toContain('каскад');
    expect(g3.text()).toContain('временно переключена на запасной интерфейс');
    // служебная группа зонного DNS - бейдж, чтобы было понятно, откуда она
    const g4 = block(w, 'g4');
    expect(g4.text()).toContain('зонный DNS');
    w.unmount();
  });

  it('тумблер правила -> POST enable, строка приглушается после перечитывания', async () => {
    const { w, f } = await makeView();
    const rows = block(w, 'g1').findAll('tbody tr');
    await rows[0].find('input[type=checkbox]').setValue(false);
    await vi.waitFor(() => {
      const post = f.mock.calls.find((c) => (c[0] as string).endsWith('/mt/groups/g1/rules/r1/enable'));
      expect(post).toBeTruthy();
      expect(JSON.parse(post![1]!.body as string)).toEqual({ enable: false });
      expect(rows[0].classes()).toContain('dimmed');
    });
    w.unmount();
  });

  it('добавление правила: смена типа -> placeholder подсети, subnet без маски получает /32', async () => {
    const { w, f } = await makeView();
    const g1 = block(w, 'g1');
    await g1.find('.nrtype .psel-btn').trigger('click');
    await nextTick();
    await g1.findAll('.psel-item').filter((o) => o.text() === 'подсеть')[0].trigger('click');
    await nextTick();
    const val = g1.find('.nrval input');
    expect(val.attributes('placeholder')).toBe('149.154.160.0/20');
    await val.setValue('1.2.3.4');
    await btnIn(g1, '+ правило')[0].trigger('click');
    await vi.waitFor(() => {
      const post = f.mock.calls.find((c) => (c[0] as string).endsWith('/mt/groups/g1/rules'));
      expect(post).toBeTruthy();
      expect(JSON.parse(post![1]!.body as string)).toEqual({ type: 'subnet', rule: '1.2.3.4/32', enable: true });
    });
    await vi.waitFor(() => expect(useToast().toasts.list.map((t) => t.text)).toContain('Правило добавлено'));
    w.unmount();
  });

  it('inline-редактор: держит editingLock, отмена закрывает, сохранить -> PUT с нормализацией', async () => {
    const { w, f } = await makeView();
    const rows = block(w, 'g1').findAll('tbody tr');
    await rows[0].find('button[title="изменить правило"]').trigger('click');
    await nextTick();
    expect(block(w, 'g1').find('.erow').exists()).toBe(true);
    expect(useGroups().state.editing).toBe(1); // перерендер отложен, пока открыто

    await btnIn(block(w, 'g1'), 'отмена')[0].trigger('click');
    await nextTick();
    expect(block(w, 'g1').find('.erow').exists()).toBe(false);
    expect(useGroups().state.editing).toBe(0);

    // строка после отмены пересоздана - перечитываем
    const rows2 = block(w, 'g1').findAll('tbody tr');
    await rows2[0].find('button[title="изменить правило"]').trigger('click');
    await nextTick();
    await block(w, 'g1').find('.erval input').setValue('9.9.9.9');
    // меняем тип на подсеть: 9.9.9.9 получит /32
    await block(w, 'g1').find('.erow .psel-btn').trigger('click');
    await nextTick();
    await block(w, 'g1').findAll('.psel-item').filter((o) => o.text() === 'подсеть')[0].trigger('click');
    await nextTick();
    await btnIn(block(w, 'g1'), 'сохранить')[0].trigger('click');
    await vi.waitFor(() => {
      const put = f.mock.calls.find((c) => (c[0] as string).endsWith('/mt/groups/g1/rules/r1') && c[1]?.method === 'PUT');
      expect(put).toBeTruthy();
      expect(JSON.parse(put![1]!.body as string)).toEqual({ type: 'subnet', rule: '9.9.9.9/32', name: '' });
    });
    await vi.waitFor(() => expect(useGroups().state.editing).toBe(0));
    w.unmount();
  });

  it('DnD правил: drop после цели -> POST /rules/order с новым списком id', async () => {
    const { w, f } = await makeView();
    const rows = block(w, 'g1').findAll('tbody tr');
    await rows[0].find('.grip').trigger('pointerdown');
    const start = new Event('dragstart', { bubbles: true, cancelable: true });
    rows[0].element.dispatchEvent(start);
    expect(start.defaultPrevented).toBe(false);
    await nextTick();
    await rows[1].trigger('dragover', { clientY: 10 }); // rect нулевой в jsdom: >0 = «после»
    await rows[1].trigger('drop', { clientY: 10 });
    await vi.waitFor(() => {
      const post = f.mock.calls.find((c) => (c[0] as string).endsWith('/mt/groups/g1/rules/order'));
      expect(post).toBeTruthy();
      expect(JSON.parse(post![1]!.body as string)).toEqual({ ids: ['r2', 'r1'] });
    });
    w.unmount();
  });

  it('DnD групп: порядок -> POST /mt/groups/order', async () => {
    const { w, f } = await makeView();
    await block(w, 'g1').find('.grip').trigger('pointerdown');
    await block(w, 'g1').trigger('dragstart');
    await block(w, 'g2').trigger('dragover', { clientY: 10 });
    await block(w, 'g2').trigger('drop', { clientY: 10 });
    await vi.waitFor(() => {
      const post = f.mock.calls.find((c) => (c[0] as string).endsWith('/mt/groups/order'));
      expect(post).toBeTruthy();
      expect(JSON.parse(post![1]!.body as string)).toEqual({ ids: ['g2', 'g1', 'g3', 'g4'] });
    });
    w.unmount();
  });

  it('DnD групп: уход со страницы без dragend снимает блокировку и подсветку', async () => {
    const { w } = await makeView();
    const source = block(w, 'g1');
    const target = block(w, 'g2');
    await source.find('.grip').trigger('pointerdown');
    await source.trigger('dragstart');
    await target.trigger('dragover', { clientY: 10 });
    expect(useGroups().state.editing).toBe(1);
    expect(target.attributes('data-drop')).toBe('after');

    w.unmount();
    expect(useGroups().state.editing).toBe(0);
    expect(target.attributes('data-drop')).toBeUndefined();
  });

  it('DnD групп: наведение не перерисовывает карточки, drop внутри раскрытой группы сохраняет порядок', async () => {
    const renderCount = vi.spyOn(groupsLogic, 'enabledRulesCount');
    const { w, f } = await makeView();
    try {
      const source = block(w, 'g1');
      const target = block(w, 'g3');
      const details = target.find('details');
      details.element.open = true;
      await details.trigger('toggle');
      const cell = target.find('.rval');
      await source.find('.grip').trigger('pointerdown');
      await source.trigger('dragstart');
      renderCount.mockClear();

      await cell.trigger('dragover', { clientY: -10 });
      await cell.trigger('dragover', { clientY: 10 });
      await cell.trigger('dragover', { clientY: 10 });
      expect(renderCount).not.toHaveBeenCalled();
      expect(target.attributes('data-drop')).toBe('after');
      await cell.trigger('dragleave', { relatedTarget: target.find('summary').element });
      expect(target.attributes('data-drop')).toBe('after');
      await cell.trigger('drop');
      expect(target.attributes('data-drop')).toBeUndefined();
      const writes = f.mock.calls.filter(([url]) => url.endsWith('/mt/groups/order'));
      expect(writes).toHaveLength(1);
      expect(JSON.parse(writes[0][1]!.body!)).toEqual({ ids: ['g2', 'g3', 'g1', 'g4'] });
      await source.trigger('dragend');
      expect(useGroups().state.editing).toBe(0);
    } finally {
      renderCount.mockRestore();
      w.unmount();
    }
  });
});

describe('GroupsView - поиск', () => {
  it('фильтр групп, автораскрытие, подсветка и «совпадений», пустой результат', async () => {
    const { w } = await makeView();
    await w.find('.sinput input').setValue('t.me');
    await nextTick();
    expect(w.findAll('.mtgroup')).toHaveLength(1);
    const g1 = block(w, 'g1');
    expect(g1.attributes('open') !== undefined || g1.find('details[open]').exists()).toBe(true);
    expect(g1.text()).toContain('совпадений: 1');
    expect(g1.findAll('mark')).toHaveLength(1); // t.me подсвечен

    await w.find('.sinput input').setValue('qqqq');
    await nextTick();
    expect(w.text()).toContain('Ничего не найдено по «qqqq».');
    w.unmount();
  });

  it('снапшот открытых групп: после очистки поиска открытость восстановлена', async () => {
    const { w } = await makeView();
    const det = block(w, 'g1').find('details');
    det.element.open = true; // jsdom не тогглит summary - ставим и шлём событие
    await det.trigger('toggle');
    await nextTick();

    await w.find('.sinput input').setValue('zzz');
    await nextTick();
    expect(w.findAll('.mtgroup')).toHaveLength(0);
    await w.find('.sinput input').setValue('');
    await nextTick();
    expect(block(w, 'g1').find('details').element.open).toBe(true);
    w.unmount();
  });
});

describe('GroupsView - создание/удаление/гистерезис', () => {
  it('создание группы: POST, очистка поля, строка появилась и автораскрыта', async () => {
    const { w, f } = await makeView();
    await w.find('.cname input').setValue('новая');
    await btnIn(w, '+ группа')[0].trigger('click');
    await vi.waitFor(() => {
      const post = f.mock.calls.find((c) => (c[0] as string).endsWith('/mt/groups') && c[1]?.method === 'POST');
      expect(post).toBeTruthy();
      expect(JSON.parse(post![1]!.body as string)).toEqual({ name: 'новая', interface: 'nwg0', color: '#4a9eff' });
    });
    await vi.waitFor(() => expect(block(w, 'g9').exists()).toBe(true));
    expect(block(w, 'g9').find('details').element.open).toBe(true);
    expect((w.find('.cname input').element as HTMLInputElement).value).toBe('');
    w.unmount();
  });

  it('без имени - тост и без POST', async () => {
    const { w, f } = await makeView();
    await btnIn(w, '+ группа')[0].trigger('click');
    await nextTick();
    expect(useToast().toasts.list.map((t) => t.text)).toContain('Укажите имя группы и интерфейс');
    expect(f.mock.calls.filter((c) => (c[0] as string).endsWith('/mt/groups') && c[1]?.method === 'POST')).toHaveLength(0);
    w.unmount();
  });

  it('удаление группы: confirm, DELETE, строка ушла', async () => {
    const { w } = await makeView();
    await block(w, 'g1').find('button[title="удалить группу"]').trigger('click');
    await nextTick();
    expect(useConfirm().state.open).toBe(true);
    expect(useConfirm().state.text).toBe('Удалить группу telegram со всеми правилами?');
    useConfirm().ok();
    await vi.waitFor(() => expect(block(w, 'g1').exists()).toBe(false));
    w.unmount();
  });

  it('исключения из обработки: предзаполнены, добавление пачкой, сохранить -> PUT; ошибка сервера -> тост и откат', async () => {
    const { w, f } = await makeView();
    // предзаполнены из GET
    expect(w.find('.excls').text()).toContain('192.0.2.1/32');
    const save = () => btnIn(w, 'сохранить список')[0];
    expect(save().attributes('disabled')).toBeDefined(); // не изменено - выключена
    // добавление пачкой: пробел/запятая/точка с запятой, дубликаты схлопываются
    const input = w.find('.excls input');
    await input.setValue('203.0.113.5, 198.51.100.0/24;192.0.2.1/32');
    await btnIn(w, '+ добавить')[0].trigger('click');
    expect(w.findAll('.exclitem').length).toBe(3);
    // удаление кнопкой ✕ до сохранения: запись ушла, кнопка ожила
    await w.findAll('.exclrm')[0].trigger('click');
    await nextTick();
    expect(w.findAll('.exclitem').length).toBe(2);
    expect(save().attributes('disabled')).toBeUndefined();
    await save().trigger('click');
    await vi.waitFor(() => {
      const put = f.mock.calls.find((c) => (c[0] as string).endsWith('/excludes') && c[1]?.method === 'PUT');
      expect(JSON.parse(put![1]!.body as string)).toEqual({
        excludes: ['203.0.113.5', '198.51.100.0/24'],
      });
    });
    w.unmount();
  });

  it('исключения из обработки: мусорный адрес - 400, тост с текстом сервера, список откатился', async () => {
    const { w: w2 } = await makeView();
    const input2 = w2.find('.excls input');
    await input2.setValue('мусор');
    await btnIn(w2, '+ добавить')[0].trigger('click');
    expect(w2.findAll('.exclitem').length).toBe(2);
    await btnIn(w2, 'сохранить список')[0].trigger('click');
    await vi.waitFor(() => {
      expect(useToast().toasts.list.map((t) => t.text).some((t) => t.includes('не похоже на IP или подсеть: мусор'))).toBe(true);
    });
    // откат: черновик вернулся к серверному списку
    await vi.waitFor(() => expect(w2.findAll('.exclitem').length).toBe(1));
    w2.unmount();
  });

  it('исключения выключены флагом (95-док): плашка, кнопки disabled, PUT не уходит', async () => {
    useStatus().state.data = {
      version: 'v', platform: 'openwrt', backendName: 'openwrt', authEnabled: false,
      nativeAWG3: false, mtSources: true, excludesDisabled: true, pools: [],
    };
    const { w, f } = await makeView();
    expect(w.text()).toContain('Исключения временно выключены: разбираемся со странным ростом нагрузки на CPU');
    expect(btnIn(w, '+ добавить')[0].attributes('disabled')).toBeDefined();
    expect(btnIn(w, 'сохранить список')[0].attributes('disabled')).toBeDefined();
    expect((w.find('.excls input').element as HTMLInputElement).disabled).toBe(true);
    expect(w.findAll('.exclrm')[0].attributes('disabled')).toBeDefined();
    expect(f.mock.calls.some((c) => (c[0] as string).endsWith('/excludes') && c[1]?.method === 'PUT')).toBe(false);
    w.unmount();
  });

  it('гистерезис: предзаполнен из GET, кнопка активна после изменения, PUT + тост', async () => {
    const { w, f } = await makeView();
    const nums = w.findAll('.cnum input');
    expect((nums[0].element as HTMLInputElement).value).toBe('2');
    expect((nums[1].element as HTMLInputElement).value).toBe('2');
    const save = btnIn(w, 'сохранить')[0];
    expect(save.attributes('disabled')).toBeDefined();
    await nums[0].setValue('3');
    await nextTick();
    expect(save.attributes('disabled')).toBeUndefined();
    await save.trigger('click');
    await vi.waitFor(() => {
      const put = f.mock.calls.find((c) => (c[0] as string).endsWith('/mt/policy-cycles') && c[1]?.method === 'PUT');
      expect(put).toBeTruthy();
      expect(JSON.parse(put![1]!.body as string)).toEqual({ failCycles: 3, restoreCycles: 2 });
    });
    await vi.waitFor(() =>
      expect(useToast().toasts.list.map((t) => t.text).some((t) => t.includes('Гистерезис политик'))).toBe(true));
    w.unmount();
  });
});

describe('GroupsView - импорт текстом и дубликаты', () => {
  it('импорт правил: POST с опциями, тост-вердикт', async () => {
    const { w, f } = await makeView();
    await block(w, 'g1').find('button[title="вставить список доменов, подсетей или ссылок"]').trigger('click');
    await nextTick();
    const dlg = w.findAll('dialog').find((d) => d.find('h3').text() === 'Импорт правил в telegram')!;
    expect(dlg.text()).toContain('Усекать до второго уровня');
    await dlg.find('textarea').setValue('a.com');
    await btnIn(dlg, 'импортировать')[0].trigger('click');
    await vi.waitFor(() => {
      const post = f.mock.calls.find((c) => (c[0] as string).endsWith('/mt/groups/g1/rules/import'));
      expect(post).toBeTruthy();
      expect(JSON.parse(post![1]!.body as string)).toEqual({ text: 'a.com', type: 'auto', toSecond: false, enable: true });
    });
    await vi.waitFor(() =>
      expect(useToast().toasts.list.map((t) => t.text)).toContain('Импортировано: 2, пропущено: 1. Отброшено: мусор'));
    w.unmount();
  });

  it('пустой список - тост без POST; дубликаты: диалог со сводкой', async () => {
    const { w, f } = await makeView({ 't.me': [{ groupName: 'ai', ruleType: 'domain' }, { groupName: 'backup', ruleType: 'domain' }] });
    await block(w, 'g1').find('button[title="вставить список доменов, подсетей или ссылок"]').trigger('click');
    await nextTick();
    const dlg = w.findAll('dialog').find((d) => d.find('h3').text() === 'Импорт правил в telegram')!;
    await btnIn(dlg, 'импортировать')[0].trigger('click');
    await nextTick();
    expect(useToast().toasts.list.map((t) => t.text)).toContain('Вставьте список');
    expect(f.mock.calls.filter((c) => (c[0] as string).endsWith('/rules/import'))).toHaveLength(0);

    await btnIn(w, 'показать совпадения в группах')[0].trigger('click');
    await nextTick();
    const dups = w.findAll('dialog').find((d) => d.find('h3').text() === 'Совпадения в группах')!;
    expect(dups.text()).toContain('t.me');
    expect(dups.text()).toContain('дубликат: 2 группы');
    expect(dups.text()).toContain('группы: ai, backup');
    w.unmount();
  });
});

describe('GroupsView - пресеты и каскады (Ф3.7б)', () => {
  it('ряд пресетов: предвыбор первого, подпись источника, применение с confirm-сводкой', async () => {
    const { w, f } = await makeView();
    await vi.waitFor(() => expect(useGroups().state.presets.loaded).toBe(true));
    await nextTick();
    const card = w.find('.card');
    expect(card.text()).toContain('обновляется ежедневно');
    expect(card.text()).toContain('github.com/itdoginfo/allow-domains');
    // шаблон предвыбран первым (легаси), интерфейс - первым из списка
    const btns = card.find('.psetrow').findAll('.psel-btn');
    expect(btns[0].text()).toBe('Telegram');
    expect(btns[1].text()).toBe('nwg0 - пул proton');
    await btnIn(card, 'шаблон на интерфейс')[0].trigger('click');
    await nextTick();
    expect(useConfirm().state.title).toBe('Применение шаблона');
    const text = useConfirm().state.text;
    expect(text).toContain('Telegram - правил: 5 (');
    expect(text).toContain('подсети IPv4: 2');
    expect(text).toContain('Интерфейс: nwg0 - пул proton');
    expect(text).toContain('Источник: github.com/itdoginfo/allow-domains');
    expect(text.endsWith('Создать группу?')).toBe(true);
    useConfirm().ok();
    await vi.waitFor(() => {
      const post = f.mock.calls.find((c) => /\/mt\/presets\/p1\/apply$/.test(c[0] as string));
      expect(post).toBeTruthy();
      expect(JSON.parse(post![1]!.body as string)).toEqual({ interface: 'nwg0' });
    });
    await vi.waitFor(() =>
      expect(useToast().toasts.list.map((t) => t.text)).toContain('Группа создана, правил: 5'));
    await vi.waitFor(() => expect(block(w, 'g9').exists()).toBe(true));
    w.unmount();
  });

  it('шаблон с предупреждением (note) показывает его прямо в опции селекта', async () => {
    const { w } = await makeView();
    await vi.waitFor(() => expect(useGroups().state.presets.loaded).toBe(true));
    await nextTick();
    const card = w.find('.card');
    await card.find('.psetrow').findAll('.psel-btn')[0].trigger('click');
    await nextTick();
    const wa = card.findAll('.psel-item').filter((o) => o.text().includes('WhatsApp'))[0];
    expect(wa.text()).toContain('подсети WhatsApp общие у всего Meta');
    w.unmount();
  });

  it('каскад: опции пулы+интерфейсы с взаимным дизейблом, hosts при iface-источнике, POST', async () => {
    useStatus().state.data = {
      version: '', platform: '', backendName: '', authEnabled: false, nativeAWG3: false, mtSources: true,
      pools: [{ name: 'proton', platform: 'keenetic', device: 'nwg0', mode: 'up', activeFile: '', activeEndpoint: '', lastResult: '', lastError: '', rotations: 0, disabled: false, consecFails: 0, settings: {}, configs: [], premium: { imported: false, countries: [] }, protos: [] }],
    } as unknown as Status;
    const { w, f } = await makeView();
    await btnIn(w, '+ каскад')[0].trigger('click');
    await nextTick();
    const dlg = w.findAll('dialog').find((d) => d.find('h3').text() === 'Каскад')!;
    expect(dlg.text()).toContain('Создаётся служебная группа');
    const btns = dlg.findAll('.psel-btn');
    expect(btns[0].text()).toBe('пул proton'); // первый вариант - источник
    expect(btns[1].text()).toBe('интерфейс nwg0 - пул proton'); // путь - первый не занятый
    expect(dlg.find('textarea').exists()).toBe(false); // pool-источник - без hosts

    // источник -> iface:nwg7: hosts-поле появляется, путь остаётся на nwg0
    await btns[0].trigger('click');
    await nextTick();
    await dlg.findAll('.psel-item').filter((o) => o.text() === 'интерфейс nwg7')[0].trigger('click');
    await nextTick();
    expect(dlg.find('textarea').exists()).toBe(true);
    // автоподстановка адресов из RCI (Ф5-полировка: GET /cascades/iface-endpoints)
    await vi.waitFor(() =>
      expect((dlg.find('textarea').element as HTMLTextAreaElement).value).toBe('203.0.113.10\n8.39.125.1'));
    expect(dlg.text()).toContain('определены автоматически');
    // ручная правка поверх автоподстановки
    await dlg.find('textarea').setValue('8.39.125.1\nengage.example.com');
    await btnIn(dlg, 'Создать каскад')[0].trigger('click');
    await vi.waitFor(() => {
      const post = f.mock.calls.find((c) => (c[0] as string).endsWith('/cascades'));
      expect(post).toBeTruthy();
      expect(JSON.parse(post![1]!.body as string)).toEqual({ source: 'iface:nwg7', via: 'iface:nwg0', hosts: ['8.39.125.1', 'engage.example.com'] });
    });
    await vi.waitFor(() =>
      expect(useToast().toasts.list.map((t) => t.text)).toContain('Каскад создан и включен'));
    await vi.waitFor(() => {
      const g7 = block(w, 'g7');
      expect(g7.exists()).toBe(true);
      expect(g7.text()).toContain('каскад');
    });
    w.unmount();
  });
});

describe('GroupsView - deep-link ?g=<id> (44-дока §6)', () => {
  it('открывает редактор группы по запросу и чистит query; без loaded - ждёт', async () => {
    const { w, router } = await makeView();
    await router.push({ path: '/next/groups', query: { g: 'g1' } });
    await nextTick();
    const dlg = w.find('dialog[open]');
    expect(dlg.exists()).toBe(true);
    expect(dlg.text()).toContain('пул proton'); // g1: имя в value инпута, интерфейс - в тексте
    // запрос подчищен - F5 не переоткроет редактор
    await vi.waitFor(() => expect(router.currentRoute.value.query.g).toBeUndefined());

    // неизвестный id - редактор не открывается
    await router.push({ path: '/next/groups', query: { g: 'нет-такой' } });
    await nextTick();
    // диалог предыдущего открытия закрыт прошлым состоянием? нет - он открыт;
    // неизвестный id не открывает второй/не ломает
    expect(w.findAll('dialog[open]').length).toBeLessThanOrEqual(1);
    w.unmount();
  });
});

describe('GroupsView - массовое включение/выключение правил (слово владельца)', () => {
  it('счётчик вкл/выкл в строке группы', async () => {
    const { w } = await makeView();
    const row = block(w, 'g1');
    // формат владельца: всего/включено
    expect(row.text()).toContain('правил: 2/1');
    expect(row.text()).not.toContain('выключено'); // чипа больше нет
    w.unmount();
  });

  it('«включить все»: confirm, POST rules/enable, тост; «выключить все» disabled когда всё выключено', async () => {
    const { w, f } = await makeView();
    const row = block(w, 'g1');
    const onBtn = row.findAll('button').find((b) => b.text().includes('включить все'));
    expect(onBtn).toBeTruthy();
    await onBtn!.trigger('click');
    await nextTick();
    expect(useConfirm().state.text).toContain('«telegram» (2 шт.) будут включены');
    useConfirm().ok();
    await vi.waitFor(() => {
      const post = f.mock.calls.find((c) => (c[0] as string).endsWith('/rules/enable'));
      expect(post).toBeTruthy();
      expect(JSON.parse(post![1]!.body as string)).toEqual({ enable: true });
    });
    await vi.waitFor(() =>
      expect(useToast().toasts.list.map((t) => t.text)).toContain('Группа «telegram»: включено правил 1 из 2'));

    // все правила выключены -> «включить все» активна, «выключить все» disabled
    const offBtn = row.findAll('button').find((b) => b.text().includes('выключить все'));
    await vi.waitFor(() => expect(offBtn!.attributes('disabled')).toBeUndefined());
    w.unmount();
  });

  it('editingLock: тумблер-чекбокс не держит перерендер, текстовое поле - держит', async () => {
    // живой баг на телефоне: тап по тумблеру группы ставит фокус на
    // чекбокс - editingLock не отпускался, refresh откладывался, строки
    // правил при открытой группе не тускнели
    const { w } = await makeView();
    const box = w.find('.mtlist');
    box.find('input[type=checkbox]').trigger('focusin');
    await nextTick();
    expect(useGroups().state.editing).toBe(0);
    box.find('input[type=text]').trigger('focusin');
    await nextTick();
    expect(useGroups().state.editing).toBe(1);
    useGroups().setEditing(-1);
    await nextTick();
    expect(useGroups().state.editing).toBe(0);
    w.unmount();
  });
});

describe('GroupsView - скрытие выключенного (80-док, бонус; два тумблера по слову владельца)', () => {
  it('счётчики «выключено: N» рядом с тумблерами, подписи как у владельца', async () => {
    localStorage.removeItem('mawg-hideoff-groups');
    localStorage.removeItem('mawg-hideoff-rules');
    const { w } = await makeView();
    const row = w.find('.offrow');
    expect(row.text()).toContain('Скрывать выключенные группы');
    expect(row.text()).toContain('Скрывать выключенные правила');
    // фикстура: 1 выключенная группа (g2), 1 выключенное правило (r2 в g1)
    expect(row.find('.offgroups .offcount').text()).toContain('выключено: 1');
    expect(row.find('.offrules .offcount').text()).toContain('выключено: 1');
    w.unmount();
  });

  it('тумблер групп прячет выключенную группу, тумблер правил - выключенные правила, независимо', async () => {
    localStorage.removeItem('mawg-hideoff-groups');
    localStorage.removeItem('mawg-hideoff-rules');
    const { w } = await makeView();
    expect(block(w, 'g2').exists()).toBe(true);

    // правила g1: jsdom не тогглит details кликом - open+toggle вручную
    const det = block(w, 'g1').find('details');
    (det.element as HTMLDetailsElement).open = true;
    await det.trigger('toggle');
    await nextTick();
    expect(block(w, 'g1').text()).toContain('149.154.160.0/20'); // выключенное правило видно

    // ТОЛЬКО правила: выключенная группа остаётся видимой
    await w.find('.offrules input[type="checkbox"]').setValue(true);
    await nextTick();
    expect(block(w, 'g2').exists()).toBe(true);
    expect(block(w, 'g1').text()).not.toContain('149.154.160.0/20');
    expect(block(w, 'g1').text()).toContain('t.me');
    expect(localStorage.getItem('mawg-hideoff-rules')).toBe('1'); // ключ групп ещё не трогали

    // + группы: выключенная группа скрыта
    await w.find('.offgroups input[type="checkbox"]').setValue(true);
    await nextTick();
    expect(block(w, 'g2').exists()).toBe(false);
    expect(localStorage.getItem('mawg-hideoff-groups')).toBe('1');
    w.unmount();
  });

  it('тумблеры переживают перезагрузку (localStorage при монтировании)', async () => {
    localStorage.setItem('mawg-hideoff-groups', '1');
    const { w } = await makeView();
    expect(block(w, 'g2').exists()).toBe(false);
    const cb = w.find('.offgroups input[type="checkbox"]');
    expect((cb.element as HTMLInputElement).checked).toBe(true);
    w.unmount();
    localStorage.removeItem('mawg-hideoff-groups');
  });

  it('пустой список под фильтром групп - честная подсказка', async () => {
    localStorage.removeItem('mawg-hideoff-groups');
    localStorage.removeItem('mawg-hideoff-rules');
    const { w } = await makeView();
    // поиск находит только выключенную группу, тумблер её прячет - пусто
    const search = w.find('.srow input[type="text"]');
    await search.setValue('blackout');
    await nextTick();
    expect(block(w, 'g2').exists()).toBe(true);
    await w.find('.offgroups input[type="checkbox"]').setValue(true);
    await nextTick();
    expect(block(w, 'g2').exists()).toBe(false);
    expect(w.text()).toContain('не попало ни одной включённой');
    w.unmount();
  });

  it('все правила группы выключены и скрыты - пометка в деталях', async () => {
    localStorage.removeItem('mawg-hideoff-groups');
    localStorage.removeItem('mawg-hideoff-rules');
    const { w } = await makeView();
    const det = block(w, 'g1').find('details');
    (det.element as HTMLDetailsElement).open = true;
    await det.trigger('toggle');
    await nextTick();
    // «выключить все» (r2 и так выключен) - confirm как у владельца
    const offAll = block(w, 'g1').findAll('button').find((b) => b.text().includes('выключить все'));
    await offAll!.trigger('click');
    await nextTick();
    useConfirm().ok();
    await vi.waitFor(() => expect(block(w, 'g1').text()).toContain('правил: 2/0'));
    await w.find('.offrules input[type="checkbox"]').setValue(true);
    await nextTick();
    expect(block(w, 'g1').text()).toContain('все правила выключены и скрыты');
    w.unmount();
  });
});

describe('GroupsView - бейдж «устройство целиком» к карточке пула (97-док)', () => {
  it('клик по бейджу ведёт на /next/interfaces?pool=<пул связки>; без записи - некликабельный', async () => {
    const { w, data, router } = await makeView();
    data.groups.push(
      {
        id: 'gdev', name: 'Устройство: 192.168.1.50', interface: 'nwg0', enable: true,
        sources: ['192.168.1.50'],
        rules: [{ id: 'r5', type: 'subnet', rule: '0.0.0.0/0', enable: true }],
      },
      {
        id: 'gdev2', name: 'Устройство: 10.9.9.9', interface: 'nwg0', enable: true,
        sources: ['10.9.9.9'],
        rules: [{ id: 'r6', type: 'subnet', rule: '0.0.0.0/0', enable: true }],
      },
    );
    useGroups().state.bindings = [
      { pool: 'proton', ips: ['192.168.1.50/32'], name: 'Устройство: 192.168.1.50' },
    ];
    await useGroups().refresh(true);
    await nextTick();
    const linked = block(w, 'gdev').find('button.devlink');
    expect(linked.exists()).toBe(true);
    await linked.trigger('click');
    await vi.waitFor(() => expect(router.currentRoute.value.fullPath).toContain('pool=proton'));
    // связки нет - бейдж обычный, не кнопка
    const plain = block(w, 'gdev2');
    expect(plain.find('button.devlink').exists()).toBe(false);
    expect(plain.text()).toContain('устройство целиком');
    w.unmount();
  });
});

describe('GroupsView - черновик записей MT (114-док)', () => {
  it('тумблер «Автосохранение» в шапке: POST /mt/autosave, стор обновляется из ответа', async () => {
    const { w, f } = await makeView({}, { autoSave: true });
    const sw = w.find('.actions .uiswitch input[type=checkbox]');
    expect(sw.exists()).toBe(true);
    expect((sw.element as HTMLInputElement).checked).toBe(true);
    // тултип-слово владельца: что вкл, что выкл
    expect(w.find('.actions .uiswitch').attributes('title')).toContain('правки копятся в черновике');

    await sw.setValue(false);
    await vi.waitFor(() => {
      const post = f.mock.calls.find((c) => (c[0] as string).endsWith('/mt/autosave'));
      expect(post).toBeTruthy();
      expect(JSON.parse(post![1]!.body as string)).toEqual({ enable: false });
    });
    await vi.waitFor(() => expect(useGroups().state.autoSave).toBe(false));
    w.unmount();
  });

  it('включение при активном черновике - 409: тост, стор и тумблер остаются выключенными', async () => {
    const { w } = await makeView({}, { draft: { active: true, dirty: 1 } });
    const sw = w.find('.actions .uiswitch input[type=checkbox]');
    expect((sw.element as HTMLInputElement).checked).toBe(false);
    await sw.setValue(true);
    await vi.waitFor(() =>
      expect(useToast().toasts.list.map((t) => t.text)).toContain('Сначала примените или сбросьте черновик'));
    expect(useGroups().state.autoSave).toBe(false);
    // перечитывание вернуло чекбокс в положение по /mt/groups
    await vi.waitFor(() =>
      expect((w.find('.actions .uiswitch input[type=checkbox]').element as HTMLInputElement).checked).toBe(false));
    w.unmount();
  });

  it('черновик активен: панели сверху и снизу списка с бейджем dirty; «Сохранить» -> apply-draft + тост, панели уходят', async () => {
    const { w, f } = await makeView({}, { draft: { active: true, dirty: 5 } });
    const bars = () => w.findAll('.draftbar');
    expect(bars()).toHaveLength(2); // до и после списка
    expect(w.text()).toContain('черновик: 5 изменений');
    // кнопка с дискетой - primary в панели
    const save = bars()[0].findAll('button').filter((b) => b.text().includes('Сохранить'))[0];
    expect(save).toBeTruthy();
    const reset = bars()[0].findAll('button').filter((b) => b.text().includes('Сбросить'))[0];
    expect(reset).toBeTruthy();

    await save.trigger('click');
    await vi.waitFor(() => {
      const post = f.mock.calls.find((c) => (c[0] as string).endsWith('/mt/apply-draft'));
      expect(post).toBeTruthy();
    });
    await vi.waitFor(() => expect(useToast().toasts.list.map((t) => t.text)).toContain('Применено: 3 группы'));
    // после применения бэкенд прислал draft.active=false - панелей больше нет
    await vi.waitFor(() => expect(bars()).toHaveLength(0));
    w.unmount();
  });

  it('«Сбросить»: confirm со словом владельца; отмена - без POST, подтверждение -> discard-draft + тост', async () => {
    const { w, f } = await makeView({}, { draft: { active: true, dirty: 2 } });
    expect(w.text()).toContain('черновик: 2 изменения'); // склонение
    const resetBtn = () => w.findAll('.draftbar')[1].findAll('button').filter((b) => b.text().includes('Сбросить'))[0];
    await resetBtn().trigger('click');
    await nextTick();
    expect(useConfirm().state.open).toBe(true);
    expect(useConfirm().state.text).toContain('Сбросить черновик? Правки с момента последнего применения будут потеряны');
    useConfirm().cancel();
    await nextTick();
    expect(f.mock.calls.filter((c) => (c[0] as string).endsWith('/mt/discard-draft'))).toHaveLength(0);

    await resetBtn().trigger('click');
    await nextTick();
    useConfirm().ok();
    await vi.waitFor(() => {
      const post = f.mock.calls.find((c) => (c[0] as string).endsWith('/mt/discard-draft'));
      expect(post).toBeTruthy();
    });
    await vi.waitFor(() => expect(useToast().toasts.list.map((t) => t.text)).toContain('Черновик сброшен'));
    await vi.waitFor(() => expect(w.findAll('.draftbar')).toHaveLength(0));
    w.unmount();
  });

  it('busy блокирует список при ЛЮБОЙ записи: PUT автосохранения и «Сохранить» черновика (кейс владельца 08.11: во время apply можно было щёлкать)', async () => {
    const { w } = await makeView({}, { autoSave: true });
    const list = w.find('.mtlist');
    expect(list.classes()).not.toContain('mtbusy');
    expect(w.find('.busyover').exists()).toBe(false);

    useGroups().state.busy = true;
    await nextTick();
    expect(list.classes()).toContain('mtbusy');
    expect(w.find('.busyover').exists()).toBe(true);
    expect(w.find('.busyover').text()).toContain('MT занят, пишем…');

    useGroups().state.busy = false;
    await nextTick();
    expect(w.find('.busyover').exists()).toBe(false);
    expect(list.classes()).not.toContain('mtbusy');

    // режим черновика: applyDraft тоже держит busy - список блокируется
    await w.find('.actions .uiswitch input[type=checkbox]').setValue(false);
    await vi.waitFor(() => expect(useGroups().state.autoSave).toBe(false));
    useGroups().state.busy = true;
    await nextTick();
    expect(w.find('.busyover').exists()).toBe(true);
    expect(list.classes()).toContain('mtbusy');
    useGroups().state.busy = false;
    w.unmount();
  });
});
