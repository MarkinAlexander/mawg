import { beforeEach, describe, expect, it, vi } from 'vitest'
import { nextTick } from 'vue'
import { mount } from '@vue/test-utils'
import GroupOverrideSection from './GroupOverrideSection.vue'
import { useGroups } from '../../stores/groups'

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
    const fetchMock = vi.fn(async (url: string, init?: { method?: string; body?: string }) => {
      if (url.endsWith('/override') && init?.method !== 'PUT') {
        return new Response(JSON.stringify({ enabled: true, rules: [] }), { status: 200 })
      }
      if (url.endsWith('/relay/status')) {
        return new Response(JSON.stringify({ running: false, groups: [] }), { status: 200 })
      }
      if (url.endsWith('/mt/groups/g1/rules/import') && init?.method === 'POST') {
        const body = JSON.parse(init.body || '{}')
        expect(body.type).toBe('subnet')
        expect(body.text).toContain('149.154.175.100/32')
        return new Response(JSON.stringify({ added: 1 }), { status: 200 })
      }
      return new Response(JSON.stringify({}), { status: 200 })
    })
    vi.stubGlobal('fetch', fetchMock)
    useGroups().state.groups = [{ id: 'g1', rules: [] }] as never

    const w = mount(GroupOverrideSection, { props: { groupId: 'g1', open: false } })
    await w.setProps({ open: true })
    await vi.waitFor(() => expect(w.findAll('button').some((b) => b.text().includes('Telegram'))).toBe(true))
    await w.findAll('button').find((b) => b.text().includes('Telegram'))!.trigger('click')
    await vi.waitFor(() => expect(fetchMock.mock.calls.some((c) => (c[0] as string).endsWith('/mt/groups/g1/rules/import'))).toBe(true))
    expect(confirmMock).toHaveBeenCalledTimes(2)
    expect(confirmMock.mock.calls[0][0].text).toContain('Не покрыты обычными правилами')
    expect(confirmMock.mock.calls[1][0].text).toContain('149.154.175.100/32')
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
})
