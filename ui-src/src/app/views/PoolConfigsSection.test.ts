import { beforeEach, describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import PoolConfigsSection from './PoolConfigsSection.vue'
import { useStatus } from '../../stores/status'
import { useToast } from '../../stores/toast'
import { useConfirm } from '../../stores/confirm'
import type { PoolView, Status } from '../../api/types'

// Просмотр конфига как он лежит на роутере (слово владельца 20.11):
// кнопка 👁 в строке открывает модалку с raw-текстом; приватный режим
// блюрит через .secret (глобальный клик-раскрытие)
const RAW = '[Interface]\nPrivateKey = QUFBQUFBQUFBQUFBQUFBQUFBQUFBQUFBQUFBQUFBQUE=\nAddress = 10.2.0.3/32\n\n[Peer]\nPublicKey = QkJCQkJCQkJCQkJCQkJCQkJCQkJCQkJCQkJCQkJCQkI=\nEndpoint = 198.51.100.7:51820\nAllowedIPs = 0.0.0.0/0\n';

const pool: PoolView = {
  name: 'protonb', platform: 'openwrt', device: 'protonb', slot: 'protonb',
  mode: 'up', activeFile: 'nl-15.conf', activeEndpoint: '198.51.100.15:51820',
  lastResult: '', lastError: '', rotations: 1, disabled: false, consecFails: 0,
  settings: {},
  configs: [
    { file: 'nl-15.conf', original: 'NL-FREE#15', endpoint: '198.51.100.15:51820', enabled: true, awg: 'awg2' },
    { file: 'nl-29.conf', original: 'NL-FREE#29', endpoint: '198.51.100.29:51820', enabled: false, awg: 'awg2' },
  ],
  premium: { imported: false, countries: [] }, protos: [],
} as unknown as PoolView;

function seed(): void {
  useStatus().state.data = {
    version: 'v', platform: 'openwrt', backendName: 'openwrt', authEnabled: false,
    nativeAWG3: false, mtSources: true, pools: [pool], engine: undefined,
  } as Status;
}

beforeEach(() => {
  vi.unstubAllGlobals();
  useStatus().stop();
  useStatus().state.data = null;
  useToast().toasts.list.splice(0);
});

describe('PoolConfigsSection - просмотр конфига', () => {
  it('кнопка 👁 открывает модалку с raw-текстом как есть, активный помечен', async () => {
    seed();
    const calls: string[] = [];
    vi.stubGlobal('fetch', vi.fn(async (url: unknown) => {
      calls.push(url as string);
      if ((url as string).includes('/configs/nl-15.conf')) {
        return new Response(RAW, { status: 200 });
      }
      return new Response('{}', { status: 200 });
    }));
    const w = mount(PoolConfigsSection, { props: { pool } });
    const eye = w.findAll('button').find((b) => b.text().includes('👁'));
    expect(eye).toBeTruthy();
    await eye!.trigger('click');
    await new Promise((r) => setTimeout(r, 0));
    const dlg = [...w.element.querySelectorAll('dialog')].find((d) => d.open);
    expect(dlg).toBeTruthy();
    expect(dlg!.querySelector('h3')?.textContent).toContain('nl-15.conf');
    expect(dlg!.querySelector('h3')?.textContent).toContain('активен');
    const pre = dlg!.querySelector('.cfgview');
    expect(pre?.classList.contains('secret')).toBe(true);
    expect(pre?.textContent).toContain('PrivateKey = ');
    expect(pre?.textContent).toContain('Address = 10.2.0.3/32');
    expect(calls.some((c) => c.includes('/pools/protonb/configs/nl-15.conf'))).toBe(true);
  });

  it('копирование из шапки: execCommand-фолбэк на http, тост подтверждения', async () => {
    seed();
    const exec = vi.fn(() => true);
    (document as unknown as { execCommand: unknown }).execCommand = exec;
    vi.stubGlobal('fetch', vi.fn(async (url: unknown) => {
      if ((url as string).includes('/configs/nl-15.conf')) return new Response(RAW, { status: 200 });
      return new Response('{}', { status: 200 });
    }));
    const w = mount(PoolConfigsSection, { props: { pool } });
    await w.findAll('button').find((b) => b.text().includes('👁'))!.trigger('click');
    await new Promise((r) => setTimeout(r, 0));
    // значок копирования в шапке - ПОСЛЕ текста «активен»
    const h3 = [...w.element.querySelectorAll('dialog')].find((d) => d.open)!.querySelector('h3')!;
    expect(h3.textContent).toContain('активен');
    const copy = h3.querySelector('button');
    expect(copy).toBeTruthy();
    await copy!.click();
    expect(exec).toHaveBeenCalledWith('copy');
    expect(useToast().toasts.list.map((t) => t.text).join(' ')).toContain('скопирован');
  });

  it('второй конфиг - своя модалка без пометки «активен»', async () => {
    seed();
    vi.stubGlobal('fetch', vi.fn(async (url: unknown) => {
      if ((url as string).includes('/configs/nl-29.conf')) {
        return new Response(RAW.replace('10.2.0.3', '10.2.0.4'), { status: 200 });
      }
      return new Response('{}', { status: 200 });
    }));
    const w = mount(PoolConfigsSection, { props: { pool } });
    const eyes = w.findAll('button').filter((b) => b.text().includes('👁'));
    expect(eyes.length).toBe(2);
    await eyes[1].trigger('click');
    await new Promise((r) => setTimeout(r, 0));
    const dlg = [...w.element.querySelectorAll('dialog')].find((d) => d.open);
    expect(dlg!.querySelector('h3')?.textContent).toContain('nl-29.conf');
    expect(dlg!.querySelector('h3')?.textContent).not.toContain('активен');
    expect(dlg!.querySelector('.cfgview')?.textContent).toContain('10.2.0.4');
  });
});

describe('PoolConfigsSection - скачивание по уровню обфускации', () => {
  it('3.x: WG снимает поля (?variant=plain) с честной подсказкой, AWG как есть; голому - только WG', () => {
    const p3 = { ...pool, configs: [
      { file: 'warpv1.conf', original: 'WARPv1_19', endpoint: '198.51.100.1:1', enabled: true, awg: 'awg3', awgVer: 'awg3.1' },
      { file: 'plain.conf', original: 'plain', endpoint: '198.51.100.2:2', enabled: true, awg: 'plain', awgVer: 'wg' },
    ] } as unknown as PoolView;
    useStatus().state.data = {
      version: 'v', platform: 'openwrt', backendName: 'openwrt', authEnabled: false,
      nativeAWG3: false, mtSources: true, pools: [p3], engine: undefined,
    } as Status;
    const w = mount(PoolConfigsSection, { props: { pool: p3 } });
    const links = w.findAll('a.cfgdl');
    expect(links.map((l) => l.text())).toEqual(['WG', 'AWG', 'WG']);
    const [wg3, awg3, wgPlain] = links;
    expect(wg3.attributes('href')).toContain('?variant=plain');
    expect(wg3.attributes('title')).toContain('включая 3.x');
    expect(awg3.attributes('href')).not.toContain('variant');
    expect(awg3.attributes('title')).toContain('3.x уже в конфиге');
    expect(wgPlain.attributes('href')).not.toContain('variant');
    expect(wgPlain.attributes('title')).toContain('как есть');
    // чип версии у имени: awg3.1 жёлтым, wg не чипуем
    const badges = w.findAll('.cfgmain .uibadge').map((b) => b.text());
    expect(badges).toContain('awg3.1');
    expect(badges).not.toContain('wg');
    w.unmount();
  });
});

describe('PoolConfigsSection - массовое удаление', () => {
  const calls: { url: string; method?: string; body?: string }[] = [];
  function stub(): void {
    calls.length = 0;
    vi.stubGlobal('fetch', vi.fn(async (url: string, init?: { method?: string; body?: string }) => {
      calls.push({ url, method: init?.method, body: init?.body });
      if (url.endsWith('/configs/delete')) return new Response(JSON.stringify({ ok: 'deleted', deleted: 2 }), { status: 200 });
      return new Response('{}', { status: 200 });
    }));
  }

  it('чекбоксы в строках и «все»: выбор считает кнопки, частичный выбор - indeterminate', async () => {
    seed();
    stub();
    const w = mount(PoolConfigsSection, { props: { pool } });
    const rows = w.findAll('.cfgrow .cfgpick input[type=checkbox]');
    expect(rows.length).toBe(2);
    const del = w.findAll('button').find((b) => b.text().startsWith('удалить выбранные'));
    expect(del!.text()).toContain('(0)');
    expect((del!.element as HTMLButtonElement).disabled).toBe(true);
    expect(w.findAll('button').some((b) => b.text().startsWith('удалить все (2)'))).toBe(true);
    await rows[0].setValue(true);
    expect(w.findAll('button').find((b) => b.text().startsWith('удалить выбранные'))!.text()).toContain('(1)');
    const all = w.find('.cfgbulk input[type=checkbox]').element as HTMLInputElement;
    expect(all.indeterminate).toBe(true);
    await w.find('.cfgbulk input[type=checkbox]').setValue(true);
    expect(w.findAll('button').find((b) => b.text().startsWith('удалить выбранные'))!.text()).toContain('(2)');
    w.unmount();
  });

  it('удалить выбранные: подтверждение, один запрос с файлами, сброс выбора', async () => {
    seed();
    stub();
    const w = mount(PoolConfigsSection, { props: { pool } });
    await w.findAll('.cfgrow .cfgpick input[type=checkbox]')[1].setValue(true);
    await w.findAll('button').find((b) => b.text().startsWith('удалить выбранные'))!.trigger('click');
    await new Promise((r) => setTimeout(r, 0));
    expect(useConfirm().state.open).toBe(true);
    expect(useConfirm().state.text).toContain('конфигов: 1');
    useConfirm().ok();
    await new Promise((r) => setTimeout(r, 0));
    const del = calls.find((c) => c.url.endsWith('/configs/delete'));
    expect(del).toBeTruthy();
    expect(JSON.parse(del!.body as string)).toEqual({ files: ['nl-29.conf'] });
    expect(useToast().toasts.list.map((t) => t.text)).toContain('Удалено конфигов: 2');
    w.unmount();
  });

  it('удалить все: подтверждение называет число и пул, запрос с all, отмена ничего не шлёт', async () => {
    seed();
    stub();
    const w = mount(PoolConfigsSection, { props: { pool } });
    await w.findAll('button').find((b) => b.text().startsWith('удалить все'))!.trigger('click');
    await new Promise((r) => setTimeout(r, 0));
    expect(useConfirm().state.open).toBe(true);
    expect(useConfirm().state.text).toContain('все 2 конфигов');
    expect(useConfirm().state.text).toContain('protonb');
    useConfirm().cancel();
    await new Promise((r) => setTimeout(r, 0));
    expect(calls.some((c) => c.url.endsWith('/configs/delete'))).toBe(false);

    await w.findAll('button').find((b) => b.text().startsWith('удалить все'))!.trigger('click');
    await new Promise((r) => setTimeout(r, 0));
    useConfirm().ok();
    await new Promise((r) => setTimeout(r, 0));
    const del = calls.find((c) => c.url.endsWith('/configs/delete'));
    expect(JSON.parse(del!.body as string)).toEqual({ all: true });
    w.unmount();
  });
});
