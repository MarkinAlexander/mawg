import { beforeEach, describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import { nextTick } from 'vue'
import PoolCreateDialog from './PoolCreateDialog.vue'
import { useCaptcha } from '../../stores/captcha'
import { useConfirm } from '../../stores/confirm'
import { useStatus } from '../../stores/status'
import { useToast } from '../../stores/toast'
import type { Status } from '../../api/types'

type ReqInit = { method?: string; body?: string };

function stub(routes: Record<string, unknown>) {
  return vi.fn(async (url: string, init?: ReqInit) => {
    const key = Object.keys(routes).find((k) => (url as string).endsWith(k));
    if (key) {
      const v = routes[key];
      const body = typeof v === 'function' ? (v as (init?: ReqInit) => unknown)(init) : v;
      return new Response(JSON.stringify(body), { status: 200 });
    }
    return new Response('{}', { status: 200 });
  });
}

const statusFor = (over: Partial<Status> = {}): Status => ({
  version: 'v', platform: 'keenetic', backendName: 'keenetic', authEnabled: false,
  nativeAWG3: false, mtSources: true,
  pools: [{ name: 'warp', platform: 'keenetic', device: 'nwg9', slot: 'nwg9', mode: 'up', activeFile: '', activeEndpoint: '', lastResult: '', lastError: '', rotations: 0, disabled: false, consecFails: 0, settings: {}, configs: [], premium: { imported: false, countries: [] }, protos: [] }],
  engine: { available: true, running: true, version: '1.11', mode: 'own', tuns: [{ pool: 'warp', nodes: 3, probePort: 2282 }] },
  ...over,
});

async function makeDialog(routes: Record<string, unknown>, over: Partial<Status> = {}) {
  const status = statusFor(over);
  useStatus().state.data = status;
  // мутации пулового стора дергают refresh('/status') сразу или через
  // setTimeout 700: без маршрута стаб ответит {} и отравит статус тесту,
  // в чьём окне выстрелит чужой таймер от предыдущего создания пула
  // (CI 01.01: две лжепадали с пустыми platform/nativeAWG3)
  const f = stub({ '/status': status, ...routes });
  vi.stubGlobal('fetch', f);
  const dlg = mount(PoolCreateDialog, { props: { open: false } });
  await dlg.setProps({ open: true });
  await nextTick();
  return { dlg, f };
}

const btn = (w: ReturnType<typeof mount>, text: string) =>
  w.findAll('button').filter((b) => b.text() === text);

beforeEach(() => {
  vi.unstubAllGlobals();
  useStatus().stop();
  useStatus().state.data = null;
  useConfirm().cancel();
  useToast().toasts.list.splice(0);
  useCaptcha().cancel();
});

describe('PoolCreateDialog', () => {
  it('режим конфигов: слоты грузятся, занятые пулами спрятаны, Создать -> POST /pools', async () => {
    const { dlg, f } = await makeDialog({
      '/slots': { slots: [
        { id: 'nwg9', device: 'nwg9', description: '', linkUp: false, connected: false, managed: true },
        { id: 'nwg0', device: 'nwg0', description: '', linkUp: false, connected: false, managed: false },
        { id: 'nwg1', device: 'nwg1', description: 'провайдер', linkUp: true, connected: true, managed: false },
      ] },
    });
    await vi.waitFor(() => expect(dlg.text()).toContain('nwg0'));
    expect(dlg.text()).not.toContain('nwg9'); // занят пулом warp - спрятан
    expect(dlg.find('.psel-btn').text()).toContain('свободен'); // по умолчанию свободный

    await dlg.find('input').setValue('newpool');
    await btn(dlg, 'Создать')[0].trigger('click');
    await vi.waitFor(() => {
      const post = f.mock.calls.find((c) => (c[0] as string).endsWith('/pools') && c[1]?.method === 'POST');
      expect(JSON.parse(post![1]!.body as string)).toEqual({ name: 'newpool', fallback: 'direct', keeneticSlot: 'nwg0' });
    });
    dlg.unmount();
  });

  it('режим ссылки: inspect с подсказкой, Создать -> POST /pools/from-source с source', async () => {
    const { dlg, f } = await makeDialog({
      '/slots': { slots: [{ id: 'nwg0', device: 'nwg0', description: '', linkUp: false, connected: false, managed: false }] },
      '/links/inspect': { native: 2, engine: 1, types: ['vless'], intervalHours: 6 },
    });
    await btn(dlg, 'ссылка или подписка')[0].trigger('click');
    await nextTick();
    const ta = dlg.find('textarea');
    await ta.setValue('https://example.com/sub');
    // debounce 500мс
    await vi.waitFor(() => expect(dlg.text()).toContain('WG/AWG узлов: 2'), { timeout: 3000 });
    expect(dlg.text()).toContain('прокси-узлов: 1 (vless)');

    await dlg.find('input').setValue('sub');
    await btn(dlg, 'Создать')[0].trigger('click');
    await vi.waitFor(() => {
      const post = f.mock.calls.find((c) => (c[0] as string).endsWith('/pools/from-source'));
      expect(JSON.parse(post![1]!.body as string)).toEqual({ name: 'sub', fallback: 'direct', keeneticSlot: 'nwg0', source: 'https://example.com/sub' });
    });
    // план показан, кнопка сменилась на «Закрыть»
    await vi.waitFor(() => expect(dlg.text()).toContain('Пул из источника'));
    dlg.unmount();
  });

  it('Amnezia Free: капча через общий хост, решение -> повторный запрос, план', async () => {
    let captchaAsked = 0;
    const { dlg } = await makeDialog({
      '/pools/amnezia-free/captcha': (init?: { method?: string; body?: string }) => {
        if (init?.body && String(init.body).includes('captchaSolution')) {
          return { pool: 'free', tun: 'tun1', applied: 2, probeOk: true, probeMs: 100 };
        }
        captchaAsked++;
        return { captchaRequired: true, captcha: { id: 'cap-' + captchaAsked, image: 'AAAA' } };
      },
      '/pools/amnezia-free': () => ({ captchaRequired: true, captcha: { id: 'cap-0', image: 'AAAA' } }),
    });
    await btn(dlg, 'Amnezia Free без аккаунта')[0].trigger('click');
    await nextTick();
    expect(dlg.text()).toContain('Пул создаётся выключенным');

    await dlg.find('input').setValue('myfree');
    await btn(dlg, 'Создать')[0].trigger('click');
    // капча открылась в хосте
    await vi.waitFor(() => expect(useCaptcha().state.open).toBe(true));
    expect(dlg.find('.capimg').exists()).toBe(false); // капча НЕ внутри диалога создания
    useCaptcha().answer('777');
    await vi.waitFor(() => expect(dlg.text()).toContain('Пул из источника'));
    expect(dlg.text()).toContain('Пул free создан: tun-интерфейс tun1, узлов 2 · проба: ok (100ms).');
    dlg.unmount();
  });

  it('+ слот: ndm отдаёт слот не сразу - ретраи добирают и выбирают', async () => {
    let created = 0;
    let getsAfterCreate = 0;
    const { dlg } = await makeDialog({
      '/slots/create': () => { created++; return { slot: 'Wireguard2', device: 'nwg2' }; },
      '/slots': () => {
        if (!created) return { slots: [{ id: 'nwg1', device: 'nwg1', description: '', linkUp: false, connected: false, managed: false }] };
        getsAfterCreate++;
        const list = [{ id: 'nwg1', device: 'nwg1', description: '', linkUp: false, connected: false, managed: false }];
        // ndm применяет создание асинхронно: первый перезапрос ещё без слота
        if (getsAfterCreate >= 2) list.push({ id: 'Wireguard2', device: 'nwg2', description: '', linkUp: false, connected: false, managed: true });
        return { slots: list };
      },
    });
    await vi.waitFor(() => expect(dlg.find('.psel-btn').text()).toContain('nwg1'));
    await btn(dlg, '+ слот')[0].trigger('click');
    await vi.waitFor(() => expect(dlg.find('.psel-btn').text()).toContain('Wireguard2'), { timeout: 4000 });
    await vi.waitFor(() => expect(useToast().toasts.list.some((t) => t.text.includes('и выбран для нового пула'))).toBe(true));
    dlg.unmount();
  });

  it('+ слот: список так и не обновился - слот показывается сразу (оптимистично)', async () => {
    const { dlg } = await makeDialog({
      '/slots/create': () => ({ slot: 'Wireguard2', device: 'nwg2' }),
      '/slots': { slots: [{ id: 'nwg1', device: 'nwg1', description: '', linkUp: false, connected: false, managed: false }] },
    });
    await vi.waitFor(() => expect(dlg.find('.psel-btn').text()).toContain('nwg1'));
    await btn(dlg, '+ слот')[0].trigger('click');
    await vi.waitFor(() => expect(dlg.find('.psel-btn').text()).toContain('Wireguard2'), { timeout: 4000 });
    await vi.waitFor(() => expect(useToast().toasts.list.some((t) => t.text.includes('и выбран для нового пула'))).toBe(true));
    dlg.unmount();
  });

  it('занятый слот в конфиг-режиме: подтверждение перед созданием', async () => {
    const { dlg } = await makeDialog({
      '/slots': { slots: [{ id: 'nwg1', device: 'nwg1', description: 'провайдер', linkUp: true, connected: true, managed: false }] },
    });
    await vi.waitFor(() => expect(dlg.find('.psel-btn').text()).toContain('занят'));
    await dlg.find('input').setValue('p2');
    await btn(dlg, 'Создать')[0].trigger('click');
    await vi.waitFor(() => expect(useConfirm().state.open).toBe(true));
    expect(useConfirm().state.text).toContain('уже используется');
    useConfirm().ok();
    dlg.unmount();
  });

  it('openwrt + vless-ссылка: вопроса о протоколе нет (движок-путь)', async () => {
    const { dlg, f } = await makeDialog({
      '/links/inspect': { native: 0, engine: 1, types: ['vless'] },
    }, { platform: 'openwrt' });
    await btn(dlg, 'ссылка или подписка')[0].trigger('click');
    await nextTick();
    // до разбора селекта нет и после разбора (только движковые узлы) - нет
    expect(dlg.text()).not.toContain('Протокол (OpenWrt)');
    await dlg.find('textarea').setValue('vless://uuid@1.2.3.4:443?security=tls#node');
    await vi.waitFor(() => expect(dlg.text()).toContain('прокси-узлов: 1 (vless)'), { timeout: 3000 });
    expect(dlg.text()).not.toContain('Протокол (OpenWrt)');

    await dlg.find('input').setValue('vl');
    await btn(dlg, 'Создать')[0].trigger('click');
    await vi.waitFor(() => {
      const post = f.mock.calls.find((c) => (c[0] as string).endsWith('/pools/from-source'));
      expect(JSON.parse(post![1]!.body as string)).toEqual({
        name: 'vl', fallback: 'direct', openwrtProto: 'wireguard', source: 'vless://uuid@1.2.3.4:443?security=tls#node',
      });
    });
    dlg.unmount();
  });

  it('mihomo установлен + vless: селектор ядра виден, mihomo уходит в from-source', async () => {
    const { dlg, f } = await makeDialog({
      '/links/inspect': { native: 0, engine: 1, types: ['vless'] },
    }, { platform: 'openwrt', engines: { singbox: { available: true }, mihomo: { available: true, running: true, version: 'v1.19.33' } } });
    await btn(dlg, 'ссылка или подписка')[0].trigger('click');
    await nextTick();
    await dlg.find('textarea').setValue('vless://uuid@1.2.3.4:443?security=tls#node');
    await vi.waitFor(() => expect(dlg.text()).toContain('прокси-узлов: 1 (vless)'), { timeout: 3000 });
    await vi.waitFor(() => expect(dlg.text()).toContain('Ядро движка'));
    const coreBtn = dlg.findAll('.psel-btn').find((b) => b.text() === 'sing-box');
    expect(coreBtn).toBeDefined();
    await coreBtn!.trigger('click');
    await vi.waitFor(() => expect(dlg.find('.psel-list').exists()).toBe(true));
    const opt = dlg.findAll('.psel-item').find((o) => o.text().includes('mihomo'));
    await opt!.trigger('click');
    await nextTick();
    await dlg.find('input').setValue('mh');
    await btn(dlg, 'Создать')[0].trigger('click');
    await vi.waitFor(() => {
      const post = f.mock.calls.find((c) => (c[0] as string).endsWith('/pools/from-source'));
      expect(post).toBeTruthy();
      expect(JSON.parse(post![1]!.body as string)).toMatchObject({ engineCore: 'mihomo' });
    });
    dlg.unmount();
  });

  it('mihomo не установлен: селектора ядра нет при движковых узлах', async () => {
    const { dlg } = await makeDialog({
      '/links/inspect': { native: 0, engine: 1, types: ['vless'] },
    }, { platform: 'openwrt' });
    await btn(dlg, 'ссылка или подписка')[0].trigger('click');
    await nextTick();
    await dlg.find('textarea').setValue('vless://uuid@1.2.3.4:443?security=tls#node');
    await vi.waitFor(() => expect(dlg.text()).toContain('прокси-узлов: 1 (vless)'), { timeout: 3000 });
    expect(dlg.text()).not.toContain('Ядро движка');
    dlg.unmount();
  });

  it('openwrt + amneziawg-ссылка: селект появился с предвыбором amneziawg', async () => {
    const { dlg } = await makeDialog({
      '/links/inspect': { native: 1, engine: 0, types: ['amneziawg'] },
    }, { platform: 'openwrt' });
    await btn(dlg, 'ссылка или подписка')[0].trigger('click');
    await nextTick();
    expect(dlg.text()).not.toContain('Протокол (OpenWrt)'); // до разбора вопроса нет
    await dlg.find('textarea').setValue('amneziawg://key@1.2.3.4:51820');
    await vi.waitFor(() => expect(dlg.text()).toContain('Протокол (OpenWrt)'), { timeout: 3000 });
    const sel = dlg.findAll('.psel-btn').find((b) => b.text().includes('amneziawg'));
    expect(sel).toBeDefined(); // предвыбор из типов узлов
    dlg.unmount();
  });

  it('движка нет + vless-узлы: предложение установки в потоке -> POST /system/install', async () => {
    const { dlg, f } = await makeDialog({
      '/links/inspect': { native: 0, engine: 1, types: ['vless'] },
      '/system/check': { platform: 'openwrt', items: [
        { id: 'singbox-lx', title: 'ядро sing-box', installed: false, version: '',
          action: 'install', confirm: 'Скачать и установить ядро sing-box-lx?', note: '' },
      ] },
      '/system/install': { ok: true, output: 'установлен: sing-box-lx' },
    }, { platform: 'openwrt', engine: undefined });
    await btn(dlg, 'ссылка или подписка')[0].trigger('click');
    await nextTick();
    await dlg.find('textarea').setValue('vless://uuid@1.2.3.4:443?security=tls#node');
    await vi.waitFor(() => expect(dlg.text()).toContain('нужен движок sing-box'), { timeout: 3000 });

    await btn(dlg, 'Установить ядро sing-box-lx')[0].trigger('click');
    // диалог установки: предмет свежий (перечитан /system/check), дефолт plain
    // (маркер «Профиль сборки» - у внешнего диалога в баннере тоже есть
    // «ядро sing-box-lx», им не matcher'ить)
    const lxdlg = await vi.waitFor(() => {
      const d = dlg.findAll('dialog').find((x) => x.text().includes('Профиль сборки'));
      expect(d).toBeDefined();
      return d!;
    });
    expect(lxdlg.text()).toContain('Скачать и установить ядро sing-box-lx?');
    await btn(dlg, 'Установить').at(-1)!.trigger('click');
    await vi.waitFor(() => {
      const post = f.mock.calls.find((c) => (c[0] as string).endsWith('/system/install'));
      expect(JSON.parse(post![1]!.body as string)).toEqual({ id: 'singbox-lx', source: 'extended', flavor: 'plain', backup: false, workdir: '', progress: expect.any(String) });
    });
    await vi.waitFor(() => expect(dlg.text()).toContain('Установлено'));
    expect(useToast().toasts.list.some((t) => t.text.includes('Ядро sing-box-lx установлено'))).toBe(true);
    dlg.unmount();
  });

  // слово владельца 24.11: ядро на месте, но не отвечает на запрос версии (на
  // роутере без памяти version-зонд убивает OOM) - оно установлено: «на
  // роутере его нет, поставить сейчас» не показывается, в выбор не входит
  it('ядро на месте, но не отвечает: предложения установки нет, в выбор движка не входит', async () => {
    const { dlg, f } = await makeDialog({
      '/links/inspect': { native: 0, engine: 1, types: ['vless'] },
    }, {
      platform: 'openwrt',
      engine: { available: true, ready: false, running: false },
      engines: { singbox: { available: true, ready: false, running: false } },
    });
    await btn(dlg, 'ссылка или подписка')[0].trigger('click');
    await nextTick();
    await dlg.find('textarea').setValue('vless://uuid@1.2.3.4:443?security=tls#node');
    await vi.waitFor(() => expect(dlg.text()).toContain('прокси-узлов: 1 (vless)'), { timeout: 3000 });
    expect(dlg.text()).not.toContain('нужен движок sing-box');
    expect(dlg.text()).not.toContain('Ядро движка');
    expect(f.mock.calls.some((c) => (c[0] as string).endsWith('/system/install'))).toBe(false);
    dlg.unmount();
  });

  // WG-источник при рабочих движках: селектор виден и для нативных
  // конфигов - можно увести пул в движок (старые Кинетики, 95-док)
  it('WG-источник + движки: селектор виден, выбор mihomo уходит в from-source', async () => {
    const { dlg, f } = await makeDialog({
      '/links/inspect': { native: 2, engine: 0, types: ['wireguard'] },
    }, { platform: 'openwrt', engines: { singbox: { available: true }, mihomo: { available: true } } });
    await btn(dlg, 'ссылка или подписка')[0].trigger('click');
    await nextTick();
    await dlg.find('textarea').setValue('wireguard://aaaa@1.2.3.4:51820#wg');
    await vi.waitFor(() => expect(dlg.text()).toContain('Ядро движка'), { timeout: 3000 });
    const coreBtn = dlg.findAll('.psel-btn').find((b) => b.text() === 'sing-box');
    expect(coreBtn).toBeDefined();
    await coreBtn!.trigger('click');
    await vi.waitFor(() => expect(dlg.find('.psel-list').exists()).toBe(true));
    const opt = dlg.findAll('.psel-item').find((o) => o.text().includes('mihomo'));
    await opt!.trigger('click');
    await nextTick();
    await dlg.find('input').setValue('wg-eng');
    await btn(dlg, 'Создать')[0].trigger('click');
    await vi.waitFor(() => {
      const post = f.mock.calls.find((c) => (c[0] as string).endsWith('/pools/from-source'));
      expect(post).toBeTruthy();
      expect(JSON.parse(post![1]!.body as string)).toMatchObject({ engineCore: 'mihomo' });
    });
    dlg.unmount();
  });

  it('free без движка: предложение установки видно сразу', async () => {
    const { dlg } = await makeDialog({}, { engine: undefined });
    await btn(dlg, 'Amnezia Free без аккаунта')[0].trigger('click');
    await nextTick();
    expect(dlg.text()).toContain('нужен движок sing-box');
    expect(btn(dlg, 'Установить ядро sing-box-lx').length).toBeGreaterThan(0);
    dlg.unmount();
  });

  // AWG 3.x в брошенном конфиге: снифф -> ядро движка, create уносит
  // engineMode/engineCore, конфиги заливаются следом (95-док)
  const awg3conf = [
    '[Interface]',
    'PrivateKey = aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa=',
    'Address = 10.9.0.2/32',
    'Jc = 6',
    'H1 = 1',
    'HeaderProtectionKey = YMG9kWQIDtUsXbYMG9kWQIDtUsXbYMG9kWQ=',
    'RekeyAfterTime = 100-120',
    '[Peer]',
    'PublicKey = bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbBBB=',
    'Endpoint = 203.0.113.41:3045',
  ].join('\n');
  it('cfg+AWG3: снифф включает движковое ядро, Создать -> engineMode + upload', async () => {
    const { dlg, f } = await makeDialog({
      '/slots': { slots: [{ id: 'nwg0', device: 'nwg0', description: '', linkUp: false, connected: false, managed: false }] },
      '/configs': { added: 2 },
    }, { engines: { singbox: { available: true }, mihomo: { available: true } } } as Partial<Status>);
    const input = dlg.find('input[type=file]').element as HTMLInputElement;
    const file = new File([awg3conf], 'awg3.conf');
    Object.defineProperty(input, 'files', { value: [file] });
    await input.dispatchEvent(new Event('change'));
    await vi.waitFor(() => expect(dlg.text()).toContain('AmneziaWG 3.x (1)'));
    await dlg.find('input:not([type=file])').setValue('engpool');
    await btn(dlg, 'Создать')[0].trigger('click');
    await vi.waitFor(() => {
      const post = f.mock.calls.find((c) => (c[0] as string).endsWith('/pools') && c[1]?.method === 'POST');
      expect(JSON.parse(post![1]!.body as string)).toEqual({ name: 'engpool', fallback: 'direct', engineMode: 'singbox', engineCore: '' });
    });
    await vi.waitFor(() => {
      expect(f.mock.calls.some((c) => (c[0] as string).endsWith('/pools/engpool/configs'))).toBe(true);
    });
    dlg.unmount();
  });

  it('cfg+AWG3 без движков: блокер с отсылкой в Систему, Создать не уходит', async () => {
    const st = statusFor({ engine: undefined, engines: { singbox: { available: false }, mihomo: { available: false } } });
    const { dlg, f } = await makeDialog({
      '/slots': { slots: [{ id: 'nwg0', device: 'nwg0', description: '', linkUp: false, connected: false, managed: false }] },
    }, st);
    const input = dlg.find('input[type=file]').element as HTMLInputElement;
    const file = new File([awg3conf], 'awg3.conf');
    Object.defineProperty(input, 'files', { value: [file] });
    await input.dispatchEvent(new Event('change'));
    await vi.waitFor(() => {
      useStatus().state.data = st; // чужой refresh от соседнего создания пула
      expect(dlg.text()).toContain('ни sing-box, ни mihomo не установлены');
    });
    expect(dlg.text()).toContain('Открыть «Система -> Зависимости»');
    await dlg.find('input:not([type=file])').setValue('blocked');
    await btn(dlg, 'Создать')[0].trigger('click');
    await nextTick();
    expect(f.mock.calls.some((c) => (c[0] as string).endsWith('/pools') && c[1]?.method === 'POST')).toBe(false);
    expect(useToast().toasts.list.some((t) => t.text.includes('требуют движок'))).toBe(true);
    dlg.unmount();
  });

  // nativeAWG3 (Кинетик 5.2+/OpenWrt awg 3.x): 3.x-конфиг жив и в нативном
  // слоте - снифф не должен сам уводить пул в движок (кейс amnezia_for_awg)
  it('cfg+AWG3 при nativeAWG3: ядро не выбирается само, нативный путь остаётся', async () => {
    const { dlg, f } = await makeDialog({
      '/configs': { added: 1 },
    }, {
      platform: 'openwrt', backendName: 'openwrt', nativeAWG3: true,
      engines: { singbox: { available: true }, mihomo: { available: true } },
    } as Partial<Status>);
    const input = dlg.find('input[type=file]').element as HTMLInputElement;
    const file = new File([awg3conf], 'awg3.conf');
    Object.defineProperty(input, 'files', { value: [file] });
    await input.dispatchEvent(new Event('change'));
    await vi.waitFor(() => expect(dlg.text()).toContain('AmneziaWG 3.x (1)'));
    expect(dlg.text()).toContain('поднимает их и нативным слотом');
    await dlg.find('input:not([type=file])').setValue('nativepool');
    await btn(dlg, 'Создать')[0].trigger('click');
    await vi.waitFor(() => {
      const post = f.mock.calls.find((c) => (c[0] as string).endsWith('/pools') && c[1]?.method === 'POST');
      expect(post).toBeTruthy();
      const body = JSON.parse(post![1]!.body as string);
      expect(body.engineMode).toBeUndefined();
      expect(body.name).toBe('nativepool');
    });
    dlg.unmount();
  });

  // nativeAWG3 без движков (кейс wbr3000 12.2026: роутер с амнезией, конфиг
  // WARP 3.1 с ContentPaddingAddition): блокера быть не должно - нативный
  // слот поднимет, бэкенд-гейт такие конфиги пускает. Конфиг собран без
  // старых снифф-маркеров - матч идет только через новое поле padding
  const awg31conf = [
    '[Interface]',
    'PrivateKey = aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa=',
    'Address = 172.16.0.2/32, fd00::2/128',
    'DNS = 1.1.1.1',
    'MTU = 1280',
    'S1 = 0',
    'S2 = 0',
    'Jc = 6',
    'Jmin = 10',
    'Jmax = 50',
    'ContentPaddingAddition = 14-109',
    '[Peer]',
    'PublicKey = bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbBBB=',
    'AllowedIPs = 0.0.0.0/0, ::/0',
    'Endpoint = 203.0.113.41:908',
  ].join('\n');
  it('cfg+AWG3 при nativeAWG3 без движков: блокера нет, пул создается нативно', async () => {
    // чужой refresh от создания пула в соседнем тесте резолвится в любое
    // окно и пишет в общий стор СВОЙ статус (ответ создан старым стабом) -
    // держим свой статус в решающих точках (CI 01.01: два ложных падения)
    const st = statusFor({
      platform: 'openwrt', backendName: 'openwrt', nativeAWG3: true,
      engines: { singbox: { available: false }, mihomo: { available: false } },
    });
    const { dlg, f } = await makeDialog({
      '/configs': { added: 1 },
    }, st);
    const input = dlg.find('input[type=file]').element as HTMLInputElement;
    const file = new File([awg31conf], 'warp31.conf');
    Object.defineProperty(input, 'files', { value: [file] });
    await input.dispatchEvent(new Event('change'));
    await vi.waitFor(() => {
      useStatus().state.data = st;
      expect(dlg.text()).toContain('поднимает их нативным слотом');
    });
    expect(dlg.text()).not.toContain('ни sing-box, ни mihomo не установлены');
    await dlg.find('input:not([type=file])').setValue('native31');
    useStatus().state.data = st;
    await btn(dlg, 'Создать')[0].trigger('click');
    await vi.waitFor(() => {
      const post = f.mock.calls.find((c) => (c[0] as string).endsWith('/pools') && c[1]?.method === 'POST');
      expect(post).toBeTruthy();
      const body = JSON.parse(post![1]!.body as string);
      expect(body.engineMode).toBeUndefined();
      expect(body.name).toBe('native31');
      // AWG-конфиги предвыбирают честный протокол (бэкенд и так
      // переводит пул при загрузке)
      expect(body.openwrtProto).toBe('amneziawg');
    });
    dlg.unmount();
  });

  // AWG-конфиг предвыбирает proto amneziawg: wireguard поля AWG теряет,
  // бэкенд при загрузке всё равно переводит пул (слово владельца 01.01)
  it('cfg+AWG2 на openwrt: протокол сразу amneziawg, уходит в создание', async () => {
    const awg2conf = [
      '[Interface]',
      'PrivateKey = aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa=',
      'Address = 10.9.0.2/32',
      'Jc = 6',
      'Jmin = 10',
      'Jmax = 50',
      'H1 = 1',
      '[Peer]',
      'PublicKey = bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbBBB=',
      'Endpoint = 203.0.113.41:3045',
    ].join('\n');
    const st = statusFor({
      platform: 'openwrt', backendName: 'openwrt', nativeAWG3: true,
      engines: { singbox: { available: false }, mihomo: { available: false } },
    });
    const { dlg, f } = await makeDialog({
      '/configs': { added: 1 },
    }, st);
    const input = dlg.find('input[type=file]').element as HTMLInputElement;
    const file = new File([awg2conf], 'awg2.conf');
    Object.defineProperty(input, 'files', { value: [file] });
    await input.dispatchEvent(new Event('change'));
    await vi.waitFor(() => {
      useStatus().state.data = st;
      expect(dlg.text()).toContain('оставьте amneziawg');
    });
    await dlg.find('input:not([type=file])').setValue('awg2pool');
    useStatus().state.data = st;
    await btn(dlg, 'Создать')[0].trigger('click');
    await vi.waitFor(() => {
      const post = f.mock.calls.find((c) => (c[0] as string).endsWith('/pools') && c[1]?.method === 'POST');
      expect(post).toBeTruthy();
      expect(JSON.parse(post![1]!.body as string)).toMatchObject({ name: 'awg2pool', openwrtProto: 'amneziawg' });
    });
    dlg.unmount();
  });

  // чистый wireguard-конфиг протокол не меняет
  it('cfg+WG на openwrt: протокол остаётся wireguard', async () => {
    const wgconf = [
      '[Interface]',
      'PrivateKey = aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa=',
      'Address = 10.9.0.2/32',
      '[Peer]',
      'PublicKey = bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbBBB=',
      'Endpoint = 203.0.113.41:51820',
    ].join('\n');
    const st = statusFor({
      platform: 'openwrt', backendName: 'openwrt', nativeAWG3: true,
      engines: { singbox: { available: false }, mihomo: { available: false } },
    });
    const { dlg, f } = await makeDialog({
      '/configs': { added: 1 },
    }, st);
    const input = dlg.find('input[type=file]').element as HTMLInputElement;
    const file = new File([wgconf], 'plain.conf');
    Object.defineProperty(input, 'files', { value: [file] });
    await input.dispatchEvent(new Event('change'));
    await nextTick();
    expect(dlg.text()).not.toContain('оставьте amneziawg');
    await dlg.find('input:not([type=file])').setValue('wgp');
    useStatus().state.data = st;
    await btn(dlg, 'Создать')[0].trigger('click');
    await vi.waitFor(() => {
      const post = f.mock.calls.find((c) => (c[0] as string).endsWith('/pools') && c[1]?.method === 'POST');
      expect(post).toBeTruthy();
      expect(JSON.parse(post![1]!.body as string)).toMatchObject({ name: 'wgp', openwrtProto: 'wireguard' });
    });
    dlg.unmount();
  });
});
