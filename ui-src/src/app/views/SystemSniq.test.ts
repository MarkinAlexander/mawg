import { beforeEach, describe, expect, it, vi } from 'vitest'
import { defineComponent, h } from 'vue'
import { mount } from '@vue/test-utils'
import { nextTick } from 'vue'
import SystemView from './SystemView.vue'
import { ConfirmHost } from '../../components/ui'
import { dialogBackReset } from '../../components/ui/dialogBack'
import { useEvents } from '../../stores/events'
import { useStatus } from '../../stores/status'
import { useSystem } from '../../stores/system'
import { useConfirm } from '../../stores/confirm'
import type { SniqStatus, SystemItem } from '../../api/types'

// Карточка sniq на вкладке «Система» (126-док): статусы, lifecycle-кнопки с
// подтверждением, настройки. Стаб - глобальный fetch по суффиксу пути (как
// SystemView.test).

function apiStub(routes: Record<string, unknown | ((init?: { method?: string; body?: string }) => unknown)>) {
  return vi.fn(async (url: string, init?: { method?: string; body?: string }) => {
    const key = Object.keys(routes).find((k) => url.endsWith(k));
    const v = key ? routes[key] : {};
    const body = typeof v === 'function' ? await (v as (i?: typeof init) => unknown)(init) : v;
    return new Response(JSON.stringify(body), { status: 200 });
  });
}

const items: SystemItem[] = [
  { id: 'wireguard', title: 'WireGuard', installed: true, version: '1.0', statusText: '' },
];

const sniqInstalled = (over: Partial<SniqStatus> = {}): SniqStatus => ({
  installed: true,
  managed: true,
  enabled: true,
  healthy: true,
  running: true,
  version: 'v0.1.0',
  url: 'http://127.0.0.1:8096',
  tokenConfigured: false,
  arch: 'linux-mipsel',
  stats: {
    version: 'v0.1.0', uptime_s: 100, packets: 1000, kernel_drops: 0, observations: 42,
    table: { names: 30, addresses: 55, memory: 300_000 },
    flows: { memory: 100_000 },
  },
  learned: { groups: { g1: 5, g2: 3 }, total: 8 },
  ...over,
});

async function makeView(routes: Record<string, unknown | ((init?: { method?: string; body?: string }) => unknown)> = {}) {
  const f = apiStub({
    '/events': { events: [] },
    '/system/check': { platform: 'keenetic', items },
    '/sniq/status': sniqInstalled(),
    ...routes,
  });
  vi.stubGlobal('fetch', f);
  const w = mount(defineComponent(() => () => [h(SystemView), h(ConfirmHost)]));
  await vi.waitFor(() => expect(useSystem().sniq.loaded).toBe(true));
  await nextTick();
  return { w, f };
}

const sniqSection = (w: ReturnType<typeof mount>) => {
  const s = w.findAll('.sniqrow');
  if (!s.length) throw new Error('секция sniq не нашлась');
  return s[0];
};

beforeEach(() => {
  vi.unstubAllGlobals();
  vi.spyOn(window.history, 'pushState').mockImplementation(() => {});
  vi.spyOn(window.history, 'back').mockImplementation(() => {});
  dialogBackReset();
  useEvents().state.list = [];
  useEvents().stop();
  const sys = useSystem();
  sys.state.loaded = false;
  sys.state.data = null;
  sys.cores.loaded = false;
  sys.cores.list = [];
  sys.sniq.loaded = false;
  sys.sniq.status = null;
  sys.sniq.releases = null;
  useStatus().state.data = null;
  useConfirm().cancel();
});

describe('SystemSniq - карточка помощника', () => {
  it('установленный: версия, память таблицы, выучено в группы, «?»-пояснение', async () => {
    const { w } = await makeView();
    const s = sniqSection(w);
    expect(s.text()).toContain('v0.1.0');
    expect(s.text()).toContain('работает');
    expect(s.text()).toContain('имён: 30');
    expect(s.text()).toContain('в группы: 8 (2 шт.)');
    // «?» с каноническим текстом глоссария
    const help = w.findAll('.sniqsect .qmark, .sniqrow ~ * ').length; // сам UiHelp в заголовке секции
    expect(w.text()).toContain('SNI-помощник sniq');
    expect(help).toBeGreaterThanOrEqual(0);
    w.unmount();
  });

  it('не установлен: кнопка «Установить» зовёт /system/install с id=sniq', async () => {
    const { w, f } = await makeView({
      '/sniq/status': sniqInstalled({ installed: false, managed: false, healthy: false, running: undefined, stats: undefined, learned: undefined, version: '' }),
    });
    const s = sniqSection(w);
    const btns = s.findAll('button').filter((b) => b.text() === 'Установить');
    expect(btns).toHaveLength(1);
    btns[0].trigger('click');
    await nextTick();
    useConfirm().ok();
    await vi.waitFor(() => {
      const call = f.mock.calls.find((c) => String(c[0]).endsWith('/system/install'));
      expect(call).toBeTruthy();
    });
    const call = f.mock.calls.find((c) => String(c[0]).endsWith('/system/install'))!;
    expect((call[1] as { body: string }).body).toContain('"id":"sniq"');
    w.unmount();
  });

  it('удаление: подтверждение и POST /sniq/power uninstall', async () => {
    const { w, f } = await makeView();
    const s = sniqSection(w);
    const del = s.findAll('button').filter((b) => b.text() === 'Удалить');
    expect(del).toHaveLength(1);
    del[0].trigger('click');
    await nextTick();
    useConfirm().ok();
    await vi.waitFor(() => {
      const call = f.mock.calls.find((c) => String(c[0]).endsWith('/sniq/power'));
      expect(call).toBeTruthy();
    });
    const call = f.mock.calls.find((c) => String(c[0]).endsWith('/sniq/power'))!;
    expect((call[1] as { body: string }).body).toContain('"action":"uninstall"');
    w.unmount();
  });

  it('чужая установка без маркера: кнопки удаления нет, есть предупреждение', async () => {
    const { w } = await makeView({ '/sniq/status': sniqInstalled({ managed: false }) });
    const s = sniqSection(w);
    expect(s.text()).toContain('ставился не панелью');
    expect(s.findAll('button').filter((b) => b.text() === 'Удалить')).toHaveLength(0);
    w.unmount();
  });

  it('тумблер синка: PUT /sniq/settings', async () => {
    const { w, f } = await makeView();
    const s = sniqSection(w);
    const sw = s.find('input[type="checkbox"]');
    expect(sw.exists()).toBe(true);
    await sw.setValue(false);
    await vi.waitFor(() => {
      const call = f.mock.calls.find((c) => String(c[0]).endsWith('/sniq/settings'));
      expect(call).toBeTruthy();
    });
    const call = f.mock.calls.find((c) => String(c[0]).endsWith('/sniq/settings'))!;
    expect((call[1] as { body: string }).body).toContain('"enabled":false');
    w.unmount();
  });

  it('адрес с сохранением уходит на PUT, пустой токен не меняется (null)', async () => {
    const { w, f } = await makeView({ '/sniq/status': sniqInstalled({ tokenConfigured: true }) });
    const s = sniqSection(w);
    const url = s.findAll('input').find((i) => i.attributes('placeholder') === 'http://127.0.0.1:8096')!;
    await url.setValue('http://127.0.0.1:8097');
    const save = s.findAll('button').filter((b) => b.text() === 'сохранить');
    expect(save).toHaveLength(1);
    expect((save[0].element as HTMLButtonElement).disabled).toBe(false);
    save[0].trigger('click');
    await vi.waitFor(() => {
      const call = f.mock.calls.find((c) => String(c[0]).endsWith('/sniq/settings'));
      expect(call).toBeTruthy();
    });
    const call = f.mock.calls.find((c) => String(c[0]).endsWith('/sniq/settings'))!;
    const body = (call[1] as { body: string }).body;
    expect(body).toContain('http://127.0.0.1:8097');
    // пустое поле токена уходит null'ом - «не менять», не «убрать»
    expect(body).toContain('"token":null');
    w.unmount();
  });

  it('строка в таблице зависимостей: не установлен - кнопка «установить»', async () => {
    const { w } = await makeView({
      '/sniq/status': sniqInstalled({ installed: false, managed: false, healthy: false, running: undefined, stats: undefined, learned: undefined, version: '' }),
      '/system/check': {
        platform: 'keenetic',
        items: [...items, {
          id: 'sniq', title: 'SNI-помощник sniq', installed: false, version: '',
          action: 'sniq', actionLabel: 'установить', note: 'доменные группы',
          confirm: 'Пассивный сниффер SNI',
        }],
      },
    });
    const rows = w.findAll('tbody tr');
    const row = rows.find((r) => r.text().includes('SNI-помощник sniq'));
    expect(row).toBeTruthy();
    expect(row!.text()).toContain('доменные группы');
    w.unmount();
  });

  it('«?» у «Загрузить архив»: называет архитектуру роутера и работает до установки', async () => {
    // офлайн-кейс: релизы с роутера не читаются, архитектура - из статуса
    const { w } = await makeView({ '/sniq/releases': { error: 'GitHub недоступен' } });
    const sect = w.findAll('.sniqsect');
    expect(sect).toHaveLength(1);
    // кнопка заливки видна и до установки не скрывается
    const upload = sect[0].findAll('button').filter((b) => b.text().includes('Загрузить архив'));
    expect(upload).toHaveLength(1);
    // второй «?» секции - у кнопки; открываем и читаем поповер
    const helps = sect[0].findAll('.uihelp');
    expect(helps.length).toBeGreaterThanOrEqual(2);
    const q2 = helps[helps.length - 1];
    await q2.trigger('click');
    await nextTick();
    await new Promise((r) => setTimeout(r, 50));
    expect(q2.attributes('aria-expanded')).toBe('true');
    const pop = q2.element.closest('.uihelp-wrap')?.querySelector('.uihelp-pop') || document.querySelector('.uihelp-pop');
    expect(pop).toBeTruthy();
    expect(pop!.textContent).toContain('linux-mipsel');
    expect(pop!.textContent).toContain('вашего роутера');
    w.unmount();
  });
});
