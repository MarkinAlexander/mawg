import { beforeEach, describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import { nextTick } from 'vue'
import DeviceGroupDialog from './DeviceGroupDialog.vue'
import { useConfirm } from '../../stores/confirm'
import { useGroups } from '../../stores/groups'
import { useLan } from '../../stores/lan'
import { useStatus } from '../../stores/status'
import { useToast } from '../../stores/toast'
import type { PoolView, Status } from '../../api/types'

type ReqInit = { method?: string; body?: string };

function stub(routes: Record<string, unknown>) {
  return vi.fn(async (url: string, init?: ReqInit) => {
    const key = Object.keys(routes).find((k) => (url as string).endsWith(k))
    if (key) {
      const v = routes[key]
      const body = typeof v === 'function' ? (v as (init?: ReqInit) => unknown)(init) : v
      return new Response(JSON.stringify(body), { status: 200 })
    }
    return new Response('{}', { status: 200 })
  })
}

const pool = (name: string): PoolView => ({
  name, platform: 'openwrt', device: 'wg_' + name, mode: 'up', activeFile: '', activeEndpoint: '',
  lastResult: '', lastError: '', rotations: 0, disabled: false, consecFails: 0,
  settings: {}, configs: [], premium: { imported: false, countries: [] }, protos: [],
})

const statusFor = (pools: PoolView[]): Status => ({
  version: 'v', platform: 'openwrt', backendName: 'openwrt', authEnabled: false,
  nativeAWG3: false, mtSources: true, pools,
})

async function makeDialog(routes: Record<string, unknown>, pools: PoolView[], poolName?: string) {
  useStatus().state.data = statusFor(pools)
  const f = stub(routes)
  vi.stubGlobal('fetch', f)
  const dlg = mount(DeviceGroupDialog, { props: { open: false, poolName } })
  await dlg.setProps({ open: true })
  await nextTick()
  return { dlg, f }
}

beforeEach(() => {
  vi.unstubAllGlobals()
  useStatus().stop()
  useStatus().state.data = null
  useGroups().state.groups = []
  useGroups().state.bindings = []
  useGroups().state.bindingsLoaded = false
  useLan().state.loaded = false
  useLan().state.segments = []
  useLan().state.routerAddrs = []
  useToast().toasts.list.splice(0)
})

describe('DeviceGroupDialog', () => {
  it('внешний интерфейс в селекте: правило уходит с iface вместо пула', async () => {
    const { dlg, f } = await makeDialog({
      '/mt/groups': { available: true, groups: [] },
      '/ifaces': { interfaces: [{ device: 'tun9', mode: 'external' }] },
    }, [], undefined)
    // туннель чужого софта выбирается целью (слово владельца 11.2026);
    // список ifaces доезжает асинхронно - на медленном раннере пункт
    // появляется позже nextTick (флейк CI 12.11), ждём vi.waitFor
    await dlg.find('.psel-btn').trigger('click')
    const opt = await vi.waitFor(() => {
      const o = dlg.findAll('.psel-item').find((b) => b.text().includes('tun9'))
      expect(o).toBeTruthy()
      return o!
    })
    await opt.trigger('click')
    await dlg.find('textarea').setValue('192.168.1.77')
    const create = dlg.findAll('button').find((b) => b.text() === 'Создать')!
    await create.trigger('click')
    await vi.waitFor(() => {
      const post = f.mock.calls.find((c) => (c[0] as string).endsWith('/mt/device-group'))
      expect(post).toBeTruthy()
      expect(JSON.parse(post![1]!.body as string)).toEqual({
        iface: 'tun9',
        ips: ['192.168.1.77'],
      })
    })
    dlg.unmount()
  })

  it('пул предвыбран из props, кнопка залочена без адресов', async () => {
    const { dlg } = await makeDialog({ '/mt/groups': { available: true, groups: [] } }, [pool('warp'), pool('proton')], 'proton')
    expect(dlg.text()).toContain('Устройство целиком')
    const create = dlg.findAll('button').find((b) => b.text() === 'Создать')!
    expect(create.attributes('disabled')).toBeDefined()
    // предвыбор пула - текущее значение селекта
    expect(dlg.findAll('.psel-btn').some((b) => b.text().includes('proton'))).toBe(true)
    dlg.unmount()
  })

  it('кривой IP подсвечен, правильный уходит в POST /mt/device-group', async () => {
    const { dlg, f } = await makeDialog({ '/mt/groups': { available: true, groups: [] } }, [pool('warp')], 'warp')
    const ta = dlg.find('textarea')
    await ta.setValue('192.168.1.50\nноситель')
    await nextTick()
    expect(dlg.text()).toContain('Не похоже на IP/подсеть')
    const create = dlg.findAll('button').find((b) => b.text() === 'Создать')!
    expect(create.attributes('disabled')).toBeDefined()

    await ta.setValue('192.168.1.50\n192.168.1.51')
    await nextTick()
    expect(dlg.text()).not.toContain('Не похоже на IP/подсеть')
    await create.trigger('click')
    await vi.waitFor(() => {
      const post = f.mock.calls.find((c) => (c[0] as string).endsWith('/mt/device-group'))
      expect(post).toBeTruthy()
      expect(JSON.parse(post![1]!.body as string)).toEqual({
        pool: 'warp',
        ips: ['192.168.1.50', '192.168.1.51'],
      })
    })
    await vi.waitFor(() =>
      expect(useToast().toasts.list.some((t) => t.text.includes('через warp'))).toBe(true))
    dlg.unmount()
  })

  it('имя группы передаётся, когда задано', async () => {
    const { dlg, f } = await makeDialog({ '/mt/groups': { available: true, groups: [] } }, [pool('warp')], 'warp')
    await dlg.find('textarea').setValue('192.168.1.60')
    const nameInput = dlg.findAll('input').find((i) => (i.element as HTMLInputElement).value === '')!
    await nameInput.setValue('Мой телефон')
    const create = dlg.findAll('button').find((b) => b.text() === 'Создать')!
    await create.trigger('click')
    await vi.waitFor(() => {
      const post = f.mock.calls.find((c) => (c[0] as string).endsWith('/mt/device-group'))
      expect(post).toBeTruthy()
      expect(JSON.parse(post![1]!.body as string)).toMatchObject({ name: 'Мой телефон', ips: ['192.168.1.60'] })
    })
    dlg.unmount()
  })

  it('коллизия адресов (97-док): 409 -> подтверждение -> повтор с confirm:true', async () => {
    const f = vi.fn(async (url: string, init?: ReqInit) => {
      if ((url as string).endsWith('/mt/device-group')) {
        const body = JSON.parse((init?.body as string) || '{}')
        if (!body.confirm) {
          return new Response(JSON.stringify({
            error: 'адреса уже заняты: 192.168.1.50 - уже привязан к пулу warp (группа «Устройство: 192.168.1.50»). Применить всё равно?',
            conflicts: ['192.168.1.50 - уже привязан к пулу warp (группа «Устройство: 192.168.1.50»)'],
          }), { status: 409 })
        }
        return new Response('{}', { status: 200 })
      }
      return new Response(JSON.stringify({ available: true, groups: [] }), { status: 200 })
    })
    const posts = () => f.mock.calls.filter((c) => (c[0] as string).endsWith('/mt/device-group'))
    vi.stubGlobal('fetch', f)
    useStatus().state.data = statusFor([pool('warp'), pool('proton')])
    const dlg = mount(DeviceGroupDialog, { props: { open: false, poolName: 'proton' } })
    await dlg.setProps({ open: true })
    await nextTick()
    await dlg.find('textarea').setValue('192.168.1.50')
    await dlg.findAll('button').find((b) => b.text() === 'Создать')!.trigger('click')
    // 409 открывается подтверждением с текстом конфликтов; второй POST
    // без него не уходит
    await vi.waitFor(() => expect(useConfirm().state.open).toBe(true))
    expect(useConfirm().state.text).toContain('уже привязан к пулу warp')
    expect(useConfirm().state.okLabel).toBe('Всё равно привязать')
    expect(posts().length).toBe(1)
    useConfirm().ok()
    await vi.waitFor(() => {
      expect(posts().length).toBe(2)
      expect(JSON.parse(posts()[1]![1]!.body as string).confirm).toBe(true)
    })
    await vi.waitFor(() => expect(dlg.emitted('update:open')?.[0]).toEqual([false]))
    dlg.unmount()
  })
})

// Реестр привязок в диалоге кнопки (слово владельца 02.11: «нажимаю
// кнопку устройство через пул - 0.62 видно не будет»): привязки
// выбранного пула видны чипами со снятием, чужие - подсказкой.
describe('DeviceGroupDialog: существующие привязки', () => {
  it('показывает привязки пула чипами и чужие подсказкой; ✕ удаляет группу', async () => {
    useGroups().state.bindings = [
      { name: 'Устройство: 192.168.0.62', pool: 'trojan-test', ips: ['192.168.0.62/32'] },
      { name: 'Устройство: 10.0.0.5', pool: 'warp', ips: ['10.0.0.5'] },
    ];
    const { dlg, f } = await makeDialog({
      '/mt/groups': { available: true, groups: [] },
    }, [pool('warp'), pool('trojan-test')], 'trojan-test');
    expect(dlg.text()).toContain('Уже привязано к пулу trojan-test');
    expect(dlg.text()).toContain('192.168.0.62/32');
    expect(dlg.text()).toContain('В других пулах: 10.0.0.5 → warp');

    await dlg.find('.exclrm').trigger('click');
    await nextTick();
    expect(useConfirm().state.open).toBe(true);
    expect(useConfirm().state.text).toContain('192.168.0.62/32');
    useConfirm().ok();
    await vi.waitFor(() => {
      const del = f.mock.calls.find((c) => (c[0] as string).includes('/mt/device-group/') && (c[1]?.method === 'DELETE'));
      expect(del).toBeTruthy();
      expect(del![0]).toContain(encodeURIComponent('Устройство: 192.168.0.62'));
    });
    dlg.unmount();
  });

  it('без привязок секций нет, диалог остаётся формой создания', async () => {
    const { dlg } = await makeDialog({ '/mt/groups': { available: true, groups: [] } }, [pool('warp')], 'warp');
    expect(dlg.text()).not.toContain('Уже привязано');
    expect(dlg.text()).not.toContain('В других пулах');
    expect(dlg.text()).toContain('IP-адреса устройств');
    dlg.unmount();
  });
})

describe('DeviceGroupDialog: сегменты локалки', () => {
  it('галочка сегмента добавляет подсеть в textarea и в POST', async () => {
    const { dlg, f } = await makeDialog({
      '/mt/groups': { available: true, groups: [] },
      '/lan/segments': {
        segments: [
          { cidr: '192.168.1.0/24', iface: 'br-lan', title: 'Домашняя сеть' },
          { cidr: '10.1.30.0/24', iface: 'br-guest', title: 'Гостевая сеть' },
        ],
        routerAddrs: ['192.168.1.1', '10.1.30.1'],
      },
    }, [pool('warp')], 'warp')
    // сегменты доезжают асинхронным refresh'ем при открытии
    await vi.waitFor(() => expect(dlg.text()).toContain('Локальные сети роутера'))
    expect(dlg.text()).toContain('Гостевая сеть - 10.1.30.0/24')
    const boxes = dlg.findAll('input[type=checkbox]')
    await boxes[boxes.length - 1].setValue(true) // гостевая (последняя в DOM)
    await nextTick()
    const ta = dlg.find('textarea')
    expect((ta.element as HTMLTextAreaElement).value).toBe('10.1.30.0/24')
    await dlg.findAll('button').find((b) => b.text() === 'Создать')!.trigger('click')
    await vi.waitFor(() => {
      const post = f.mock.calls.find((c) => (c[0] as string).endsWith('/mt/device-group'))
      expect(JSON.parse(post![1]!.body as string).ips).toEqual(['10.1.30.0/24'])
    })
    dlg.unmount()
  })

  it('без сегментов с бэкенда блок не показывается', async () => {
    const { dlg } = await makeDialog({ '/mt/groups': { available: true, groups: [] } }, [pool('warp')], 'warp')
    expect(dlg.text()).not.toContain('Локальные сети роутера')
    dlg.unmount()
  })
})
