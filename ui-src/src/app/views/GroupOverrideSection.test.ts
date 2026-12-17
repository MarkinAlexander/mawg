import { beforeEach, describe, expect, it, vi } from 'vitest'
import { nextTick } from 'vue'
import { mount } from '@vue/test-utils'
import GroupOverrideSection from './GroupOverrideSection.vue'
import { useGroups } from '../../stores/groups'
import { cidrCovers } from './overrideLogic'

const { confirmMock } = vi.hoisted(() => ({ confirmMock: vi.fn() }))
vi.mock('../../stores/confirm', () => ({ useConfirm: () => ({ confirm: confirmMock }) }))

beforeEach(() => {
  vi.unstubAllGlobals()
  const { state } = useGroups()
  state.autoSave = true
  state.draft = { active: false, dirty: 0 }
  state.groups = []
  confirmMock.mockReset().mockResolvedValue(true)
})

describe('GroupOverrideSection', () => {
  it('сохраняет выключенное состояние вместе с правилами', async () => {
    const fetchMock = vi.fn(async (url: string, init?: { method?: string; body?: string }) => {
      if (url.endsWith('/override') && init?.method === 'PUT') {
        expect(JSON.parse(init.body || '{}')).toEqual({
          enabled: false,
          rules: [{ on: true, sources: ['1.2.3.4/32'], target: '::1' }],
        })
        return new Response(JSON.stringify({ saved: true }), { status: 200 })
      }
      if (url.endsWith('/override')) {
        return new Response(JSON.stringify({
          enabled: true,
          rules: [{ on: true, sources: ['1.2.3.4/32'], target: '::1' }],
        }), { status: 200 })
      }
      if (url.endsWith('/relay/status')) {
        return new Response(JSON.stringify({ running: false, groups: [] }), { status: 200 })
      }
      if (url.endsWith('/mt/groups')) {
        return new Response(JSON.stringify({ available: true, groups: [], autoSave: true, draft: { active: false, dirty: 0 } }), { status: 200 })
      }
      return new Response(JSON.stringify({}), { status: 200 })
    })
    vi.stubGlobal('fetch', fetchMock)

    const w = mount(GroupOverrideSection, { props: { groupId: 'g1', open: false } })
    await w.setProps({ open: true })
    await vi.waitFor(() => expect(w.findAll('input').some((i) => (i.element as HTMLInputElement).value === '1.2.3.4/32')).toBe(true))
    expect(w.text()).toContain('каждый исходный адрес также должен входить')

    await w.find('input[type="checkbox"]').setValue(false)
    expect(w.findAll('button').some((b) => b.text() === 'Применить')).toBe(true)
    await w.findAll('button').find((b) => b.text() === 'Применить')!.trigger('click')
    await nextTick()
    expect(fetchMock.mock.calls.some((c) => (c[0] as string).endsWith('/override') && c[1]?.method === 'PUT')).toBe(true)
    w.unmount()
  })

  it('предлагает добавить непокрытые подсети классификации только по подтверждению', async () => {
    let saved: { rules: unknown[]; addGroupSubnets?: string[] } | undefined
    const fetchMock = vi.fn(async (url: string, init?: { method?: string; body?: string }) => {
      if (url.endsWith('/override') && init?.method === 'PUT') {
        saved = JSON.parse(init.body || '{}')
        return new Response(JSON.stringify({ saved: true }), { status: 200 })
      }
      if (url.endsWith('/override')) {
        return new Response(JSON.stringify({ enabled: true, rules: [] }), { status: 200 })
      }
      if (url.endsWith('/relay/status')) {
        return new Response(JSON.stringify({ running: false, groups: [] }), { status: 200 })
      }
      return new Response(JSON.stringify({}), { status: 200 })
    })
    vi.stubGlobal('fetch', fetchMock)
    useGroups().state.groups = [{ id: 'g1', rules: [] }] as never

    const w = mount(GroupOverrideSection, { props: { groupId: 'g1', open: false } })
    await w.setProps({ open: true })
    await vi.waitFor(() => expect(w.findAll('button').some((b) => b.text().includes('Telegram'))).toBe(true))
    await w.findAll('button').find((b) => b.text().includes('Telegram'))!.trigger('click')
    expect(confirmMock).toHaveBeenCalledTimes(2)
    expect(confirmMock.mock.calls[0][0].text).toContain('Не покрыты обычными правилами')
    expect(confirmMock.mock.calls[1][0].text).toContain('149.154.175.100/32')
    expect(fetchMock.mock.calls.some((c) => (c[0] as string).includes('/rules/import') || c[1]?.method === 'PUT')).toBe(false)
    await w.findAll('button').find((b) => b.text() === 'Применить')!.trigger('click')
    await vi.waitFor(() => expect(saved).toBeDefined())
    expect(saved!.rules).toHaveLength(11)
    expect(saved!.addGroupSubnets).toContain('149.154.175.100/32')
    expect(fetchMock.mock.calls.filter((c) => c[1]?.method === 'PUT')).toHaveLength(1)
    w.unmount()
  })

  it('импортирует JSON только в локальный редактор до общего применения', async () => {
    let saved: { rules: { sources: string[]; target: string }[] } | undefined
    const imported = [{ on: true, sources: ['149.154.175.100/32'], target: '2001:b28:f23d:f003::a' }]
    const fetchMock = vi.fn(async (url: string, init?: { method?: string; body?: string }) => {
      if (url.endsWith('/override') && init?.method === 'PUT') {
        saved = JSON.parse(init.body || '{}')
        return new Response(JSON.stringify({ saved: true }), { status: 200 })
      }
      if (url.endsWith('/override/import?preview=true')) {
        return new Response(JSON.stringify({ imported: 1, rules: imported }), { status: 200 })
      }
      if (url.endsWith('/override')) {
        return new Response(JSON.stringify({ enabled: true, rules: [] }), { status: 200 })
      }
      if (url.endsWith('/relay/status')) {
        return new Response(JSON.stringify({ running: false, groups: [] }), { status: 200 })
      }
      return new Response(JSON.stringify({}), { status: 200 })
    })
    vi.stubGlobal('fetch', fetchMock)

    const w = mount(GroupOverrideSection, { props: { groupId: 'g1', open: false } })
    await w.setProps({ open: true })
    await vi.waitFor(() => expect(w.findAll('button').some((b) => b.text() === 'импорт JSON')).toBe(true))
    await w.findAll('button').find((b) => b.text() === 'импорт JSON')!.trigger('click')
    await w.find('textarea').setValue(JSON.stringify([{
      ip_cidr: ['149.154.175.100/32'],
      action: 'route-options',
      override_address: '2001:b28:f23d:f003::a',
    }]))
    await w.findAll('button').find((b) => b.text() === 'Загрузить в редактор')!.trigger('click')
    await vi.waitFor(() => expect(fetchMock.mock.calls.some((c) => (c[0] as string).endsWith('/override/import?preview=true'))).toBe(true))
    expect(fetchMock.mock.calls.some((c) => (c[0] as string).includes('/override/import') && !(c[0] as string).endsWith('?preview=true'))).toBe(false)
    expect(fetchMock.mock.calls.some((c) => c[1]?.method === 'PUT')).toBe(false)
    await vi.waitFor(() => expect(w.findAll('input').some((input) =>
      (input.element as HTMLInputElement).value === imported[0].target,
    )).toBe(true))
    await w.findAll('button').find((b) => b.text() === 'Применить')!.trigger('click')
    await vi.waitFor(() => expect(saved).toBeDefined())
    expect(saved!.rules).toEqual(imported)
    w.unmount()
  })

  it('ставит Telegram-подмену выше конфликтующего широкого правила', async () => {
    let saved: { rules: { sources: string[]; target: string }[] } | undefined
    const fetchMock = vi.fn(async (url: string, init?: { method?: string; body?: string }) => {
      if (url.endsWith('/override') && init?.method === 'PUT') {
        saved = JSON.parse(init.body || '{}')
        return new Response(JSON.stringify({ saved: true }), { status: 200 })
      }
      if (url.endsWith('/override')) {
        return new Response(JSON.stringify({
          enabled: true,
          rules: [{ on: true, sources: ['0.0.0.0/0'], target: '2001:db8::1' }],
        }), { status: 200 })
      }
      if (url.endsWith('/relay/status')) {
        return new Response(JSON.stringify({ running: false, groups: [] }), { status: 200 })
      }
      if (url.endsWith('/mt/groups')) {
        return new Response(JSON.stringify({ available: true, groups: [], autoSave: true, draft: { active: false, dirty: 0 } }), { status: 200 })
      }
      return new Response(JSON.stringify({}), { status: 200 })
    })
    vi.stubGlobal('fetch', fetchMock)
    useGroups().state.groups = [{ id: 'g1', rules: [{ type: 'subnet', rule: '0.0.0.0/0', enable: true }] }] as never

    const w = mount(GroupOverrideSection, { props: { groupId: 'g1', open: false } })
    await w.setProps({ open: true })
    await vi.waitFor(() => expect(w.findAll('button').some((b) => b.text().includes('Telegram'))).toBe(true))
    await w.findAll('button').find((b) => b.text().includes('Telegram'))!.trigger('click')
    expect(confirmMock).toHaveBeenCalledTimes(1)
    expect(confirmMock.mock.calls[0][0].text).toContain('в начало')
    await w.findAll('button').find((b) => b.text() === 'Применить')!.trigger('click')
    await vi.waitFor(() => expect(saved).toBeDefined())
    expect(saved!.rules[0]).toEqual({
      on: true,
      sources: ['149.154.175.100/32'],
      target: '2001:b28:f23d:f003::a',
    })
    w.unmount()
  })

  it('сохраняет точное Telegram-соответствие выше широкой подсети шаблона', async () => {
    let saved: { rules: { on: boolean; sources: string[]; target: string }[] } | undefined
    const fetchMock = vi.fn(async (url: string, init?: { method?: string; body?: string }) => {
      if (url.endsWith('/override') && init?.method === 'PUT') {
        saved = JSON.parse(init.body || '{}')
        return new Response(JSON.stringify({ saved: true }), { status: 200 })
      }
      if (url.endsWith('/override')) {
        return new Response(JSON.stringify({
          enabled: true,
          rules: [{ on: true, sources: ['149.154.175.100/32'], target: '2001:b28:f23d:f003::a' }],
        }), { status: 200 })
      }
      if (url.endsWith('/relay/status')) {
        return new Response(JSON.stringify({ running: false, groups: [] }), { status: 200 })
      }
      if (url.endsWith('/mt/groups')) {
        return new Response(JSON.stringify({ available: true, groups: [], autoSave: true, draft: { active: false, dirty: 0 } }), { status: 200 })
      }
      return new Response(JSON.stringify({}), { status: 200 })
    })
    vi.stubGlobal('fetch', fetchMock)
    useGroups().state.groups = [{ id: 'g1', rules: [{ type: 'subnet', rule: '0.0.0.0/0', enable: true }] }] as never

    const w = mount(GroupOverrideSection, { props: { groupId: 'g1', open: false } })
    await w.setProps({ open: true })
    await vi.waitFor(() => expect(w.findAll('button').some((b) => b.text().includes('Telegram'))).toBe(true))
    await w.findAll('button').find((b) => b.text().includes('Telegram'))!.trigger('click')
    await w.findAll('button').find((b) => b.text() === 'Применить')!.trigger('click')
    await vi.waitFor(() => expect(saved).toBeDefined())
    const firstMatch = saved!.rules.find((rule) =>
      rule.on && rule.sources.some((source) => cidrCovers(source, '149.154.175.100/32')))
    expect(firstMatch?.target).toBe('2001:b28:f23d:f003::a')
    w.unmount()
  })

  it('показывает причину неуспешного применения relay-группы', async () => {
    const fetchMock = vi.fn(async (url: string) => {
      if (url.endsWith('/override')) {
        return new Response(JSON.stringify({ enabled: true, rules: [] }), { status: 200 })
      }
      if (url.endsWith('/relay/status')) {
        return new Response(JSON.stringify({
          running: false,
          groups: [{ groupId: 'g1', applyError: 'listen tcp: address already in use' }],
        }), { status: 200 })
      }
      if (url.endsWith('/mt/groups')) {
        return new Response(JSON.stringify({ available: true, groups: [], autoSave: true, draft: { active: false, dirty: 0 } }), { status: 200 })
      }
      return new Response(JSON.stringify({}), { status: 200 })
    })
    vi.stubGlobal('fetch', fetchMock)

    const w = mount(GroupOverrideSection, { props: { groupId: 'g1', open: false } })
    await w.setProps({ open: true })
    await vi.waitFor(() => expect(w.text()).toContain('listen tcp: address already in use'))
    w.unmount()
  })

  it('показывает статус IPv6 выбранного интерфейса при IPv6-целях', async () => {
    const fetchMock = vi.fn(async (url: string) => {
      if (url.endsWith('/override')) {
        return new Response(JSON.stringify({ enabled: true, ipv6Status: 'no_route', rules: [
          { on: true, sources: ['149.154.175.100/32'], target: '2001:4860:4860::8888' },
        ] }), { status: 200 })
      }
      if (url.endsWith('/relay/status')) {
        return new Response(JSON.stringify({ running: false, groups: [] }), { status: 200 })
      }

      return new Response(JSON.stringify({}), { status: 200 })
    })
    vi.stubGlobal('fetch', fetchMock)
    useGroups().state.groups = [{ id: 'g1', interface: 'nwg7', rules: [] }] as never

    const w = mount(GroupOverrideSection, { props: { groupId: 'g1', open: false } })
    await w.setProps({ open: true })
    await vi.waitFor(() => expect(w.text()).toContain('нет IPv6-маршрута'))
    expect(w.text()).toContain('IPv6-цель')
    // бейдж «привязка деактивирована» в окне при доказанно мёртвом v6
    // (слово владельца 17.12.2026)
    expect(w.text()).toContain('привязка деактивирована: IPv4 only')
    w.unmount()
  })

  it('без рабочего v6 у целей бейдж деактивации не показывается', async () => {
    const fetchMock = vi.fn(async (url: string) => {
      if (url.endsWith('/override')) {
        return new Response(JSON.stringify({ enabled: true, ipv6Status: 'ok', rules: [
          { on: true, sources: ['149.154.175.100/32'], target: '2001:4860:4860::8888' },
        ] }), { status: 200 })
      }
      if (url.endsWith('/relay/status')) {
        return new Response(JSON.stringify({ running: false, groups: [] }), { status: 200 })
      }
      return new Response(JSON.stringify({}), { status: 200 })
    })
    vi.stubGlobal('fetch', fetchMock)
    useGroups().state.groups = [{ id: 'g1', interface: 'nwg7', rules: [] }] as never

    const w = mount(GroupOverrideSection, { props: { groupId: 'g1', open: false } })
    await w.setProps({ open: true })
    await vi.waitFor(() => expect(w.text()).toContain('IPv6 работает'))
    expect(w.text()).not.toContain('привязка деактивирована')
    w.unmount()
  })

  it('отличает ненастроенную IPv6-пробу от ещё не проверенной', async () => {
    const fetchMock = vi.fn(async (url: string) => {
      if (url.endsWith('/override')) {
        return new Response(JSON.stringify({ enabled: true, ipv6Status: 'probe_not_configured', rules: [
          { on: true, sources: ['192.0.2.1/32'], target: '2606:4700:4700::1111' },
        ] }), { status: 200 })
      }
      if (url.endsWith('/relay/status')) {
        return new Response(JSON.stringify({ running: false, groups: [] }), { status: 200 })
      }
      return new Response(JSON.stringify({}), { status: 200 })
    })
    vi.stubGlobal('fetch', fetchMock)
    useGroups().state.groups = [{ id: 'g1', interface: 'warpv6', rules: [] }] as never

    const w = mount(GroupOverrideSection, { props: { groupId: 'g1', open: false } })
    await w.setProps({ open: true })
    await vi.waitFor(() => expect(w.text()).toContain('IPv6-проба не настроена'))
    expect(w.text()).toContain('задайте цель, чтобы проверять доступность')
    w.unmount()
  })

  it('показывает активное IPv6-соединение relay с оригинальной и целевой адресацией', async () => {
    let relayReads = 0
    const fetchMock = vi.fn(async (url: string) => {
      if (url.endsWith('/override')) {
        return new Response(JSON.stringify({ enabled: true, ipv6Status: 'ok', rules: [
          { on: true, sources: ['192.0.2.1/32'], target: '2606:4700:4700::1111' },
        ] }), { status: 200 })
      }
      if (url.endsWith('/relay/status')) {
        relayReads++
        const group = relayReads === 1
          ? { groupId: 'g1', port: 9050, active: 0, ok: 0, failed: 0 }
          : {
            groupId: 'g1', port: 9050, active: 1, ok: 1, failed: 0,
            connections: [{
              original: '192.0.2.1:443',
              target: '[2606:4700:4700::1111]:443',
              device: 'warpv6',
              family: 'ipv6',
            }],
          }
        return new Response(JSON.stringify({ running: true, groups: [{
          ...group,
        }] }), { status: 200 })
      }
      return new Response(JSON.stringify({}), { status: 200 })
    })
    vi.stubGlobal('fetch', fetchMock)
    useGroups().state.groups = [{ id: 'g1', interface: 'warpv6', rules: [] }] as never

    const w = mount(GroupOverrideSection, { props: { groupId: 'g1', open: false } })
    await w.setProps({ open: true })
    await vi.waitFor(() => expect(w.text()).toContain('listener: работает'))
    expect(w.text()).not.toContain('[2606:4700:4700::1111]:443')
    await w.findAll('button').find((button) => button.attributes('title') === 'Обновить статус')!.trigger('click')
    await vi.waitFor(() => expect(w.text()).toContain('[2606:4700:4700::1111]:443'))
    expect(w.text()).toContain('192.0.2.1:443')
    expect(w.text()).toContain('IPv6')
    expect(w.text()).toContain('warpv6')
    w.unmount()
  })

  it('сбрасывает IPv6-статус в неопределённый для изменённой черновой цели', async () => {
    const fetchMock = vi.fn(async (url: string) => {
      if (url.endsWith('/override')) {
        return new Response(JSON.stringify({ enabled: true, ipv6Status: 'ok', rules: [
          { on: true, sources: ['149.154.175.100/32'], target: '2001:4860:4860::8888' },
        ] }), { status: 200 })
      }
      if (url.endsWith('/relay/status')) {
        return new Response(JSON.stringify({ running: false, groups: [] }), { status: 200 })
      }
      return new Response(JSON.stringify({}), { status: 200 })
    })
    vi.stubGlobal('fetch', fetchMock)
    useGroups().state.groups = [{ id: 'g1', interface: 'nwg7', rules: [] }] as never

    const w = mount(GroupOverrideSection, { props: { groupId: 'g1', open: false } })
    await w.setProps({ open: true })
    await vi.waitFor(() => expect(w.text()).toContain('IPv6 работает'))
    await w.get('input[placeholder^="цель:"]').setValue('2001:4861::1')
    expect(w.text()).toContain('IPv6: неизвестно')
    expect(w.text()).toContain('доступность выбранного интерфейса не удалось определить')
    w.unmount()
  })

  it('зажимает «Применить» без изменений и отпускает после правки', async () => {
    let put = 0
    const fetchMock = vi.fn(async (url: string, init?: { method?: string; body?: string }) => {
      if (url.endsWith('/override') && init?.method === 'PUT') {
        put++
        return new Response(JSON.stringify({ saved: true }), { status: 200 })
      }
      if (url.endsWith('/override')) {
        return new Response(JSON.stringify({
          enabled: true,
          rules: [
            { on: true, sources: ['1.2.3.4/32'], target: '::1' },
            { on: false, sources: ['5.6.7.8/32'], target: '::2' },
          ],
        }), { status: 200 })
      }
      if (url.endsWith('/relay/status')) {
        return new Response(JSON.stringify({ running: false, groups: [] }), { status: 200 })
      }
      return new Response(JSON.stringify({}), { status: 200 })
    })
    vi.stubGlobal('fetch', fetchMock)

    const w = mount(GroupOverrideSection, { props: { groupId: 'g1', open: false } })
    await w.setProps({ open: true })
    await vi.waitFor(() => expect(w.findAll('input').some((i) => (i.element as HTMLInputElement).value === '1.2.3.4/32')).toBe(true))

    const apply = w.findAll('button').find((b) => b.text() === 'Применить')!
    expect(apply.attributes('disabled')).toBeDefined()
    // чип активности и серая выключенная строка
    expect(w.text()).toContain('активно')
    expect(w.text()).toContain('выключено')
    expect(w.findAll('.rule')[1].classes()).toContain('dimmed')

    // тумблер правила (первый чекбокс - «Включить подмену для группы»)
    await w.findAll('input[type="checkbox"]')[1].setValue(false)
    expect(apply.attributes('disabled')).toBeUndefined()
    // возврат к исходному состоянию снова зажимает кнопку
    await w.findAll('input[type="checkbox"]')[1].setValue(true)
    expect(apply.attributes('disabled')).toBeDefined()

    await w.findAll('input[type="checkbox"]')[1].setValue(false)
    await apply.trigger('click')
    await vi.waitFor(() => expect(put).toBe(1))
    w.unmount()
  })

  it('свёртывает правила при открытии и разворачивает по клику', async () => {
    const fetchMock = vi.fn(async (url: string) => {
      if (url.endsWith('/override')) {
        return new Response(JSON.stringify({
          enabled: true,
          rules: [
            { on: true, sources: ['1.2.3.4/32'], target: '::1' },
            { on: false, sources: ['5.6.7.8/32'], target: '::2' },
          ],
        }), { status: 200 })
      }
      if (url.endsWith('/relay/status')) {
        return new Response(JSON.stringify({ running: false, groups: [] }), { status: 200 })
      }
      return new Response(JSON.stringify({}), { status: 200 })
    })
    vi.stubGlobal('fetch', fetchMock)

    const w = mount(GroupOverrideSection, { props: { groupId: 'g1', open: false } })
    await w.setProps({ open: true })
    await vi.waitFor(() => expect(w.findAll('input').some((i) => (i.element as HTMLInputElement).value === '1.2.3.4/32')).toBe(true))
    expect((w.find('details').element as HTMLDetailsElement).open).toBe(false)
    expect(w.find('summary').text()).toContain('2 всего')
    expect(w.find('summary').text()).toContain('включено 1')
    expect(w.find('summary').text()).toContain('выключено 1')

    await w.find('summary').trigger('click')
    expect((w.find('details').element as HTMLDetailsElement).open).toBe(true)

    // повторное открытие окна - снова свёрнуто
    await w.setProps({ open: false })
    await w.setProps({ open: true })
    await vi.waitFor(() => expect((w.find('details').element as HTMLDetailsElement).open).toBe(false))
    w.unmount()
  })

  it('удаляет правило корзиной', async () => {
    let saved: { rules: { sources: string[] }[] } | undefined
    const fetchMock = vi.fn(async (url: string, init?: { method?: string; body?: string }) => {
      if (url.endsWith('/override') && init?.method === 'PUT') {
        saved = JSON.parse(init.body || '{}')
        return new Response(JSON.stringify({ saved: true }), { status: 200 })
      }
      if (url.endsWith('/override')) {
        return new Response(JSON.stringify({
          enabled: true,
          rules: [
            { on: true, sources: ['1.2.3.4/32'], target: '::1' },
            { on: true, sources: ['5.6.7.8/32'], target: '::2' },
          ],
        }), { status: 200 })
      }
      if (url.endsWith('/relay/status')) {
        return new Response(JSON.stringify({ running: false, groups: [] }), { status: 200 })
      }
      return new Response(JSON.stringify({}), { status: 200 })
    })
    vi.stubGlobal('fetch', fetchMock)

    const w = mount(GroupOverrideSection, { props: { groupId: 'g1', open: false } })
    await w.setProps({ open: true })
    await vi.waitFor(() => expect(w.findAll('input').some((i) => (i.element as HTMLInputElement).value === '1.2.3.4/32')).toBe(true))

    const del = w.findAll('button').filter((b) => b.attributes('title') === 'удалить правило')
    expect(del).toHaveLength(2)
    await del[0].trigger('click')
    expect(w.findAll('input').some((i) => (i.element as HTMLInputElement).value === '1.2.3.4/32')).toBe(false)
    await w.findAll('button').find((b) => b.text() === 'Применить')!.trigger('click')
    await vi.waitFor(() => expect(saved).toBeDefined())
    expect(saved!.rules).toHaveLength(1)
    expect(saved!.rules[0].sources).toEqual(['5.6.7.8/32'])
    w.unmount()
  })
})

describe('GroupOverrideSection: черновик', () => {
  it('при активном черновике подсказывает про Сохранить в списке групп', async () => {
    const fetchMock = vi.fn(async (url: string) => {
      if (url.endsWith('/override')) {
        return new Response(JSON.stringify({ enabled: true, rules: [
          { on: true, sources: ['149.154.175.100/32'], target: '2001:4860:4860::8888' },
        ] }), { status: 200 })
      }
      if (url.endsWith('/relay/status')) {
        return new Response(JSON.stringify({ running: false, groups: [] }), { status: 200 })
      }
      return new Response(JSON.stringify({}), { status: 200 })
    })
    vi.stubGlobal('fetch', fetchMock)
    useGroups().state.groups = [{ id: 'g1', interface: 'nwg7', rules: [] }] as never
    useGroups().state.draft = { active: true, dirty: 1 } as never

    const w = mount(GroupOverrideSection, { props: { groupId: 'g1', open: false } })
    await w.setProps({ open: true })
    await vi.waitFor(() => expect(w.text()).toContain('Применить'))
    expect(w.text()).toContain('Автосохранение выключено')
    expect(w.text()).toContain('Сохранить')
    w.unmount()
    useGroups().state.draft = { active: false, dirty: 0 } as never
  })
})
