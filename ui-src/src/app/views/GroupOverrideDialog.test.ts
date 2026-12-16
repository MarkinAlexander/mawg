import { beforeEach, describe, expect, it, vi } from 'vitest'
import { nextTick } from 'vue'
import { mount } from '@vue/test-utils'
import GroupOverrideDialog from './GroupOverrideDialog.vue'
import GroupOverrideSection from './GroupOverrideSection.vue'
import { useGroups } from '../../stores/groups'

beforeEach(() => {
  vi.unstubAllGlobals()
  const { state } = useGroups()
  state.autoSave = true
  state.draft = { active: false, dirty: 0 }
  state.groups = []
})

// «Привязка IP» отдельным окном (слово владельца 16.12.2026): диалог -
// обёртка над прежней секцией; открывается с группой, закрывается кнопкой,
// секция получает open и groupId (по open секция перезачитывает конфиг).

describe('GroupOverrideDialog', () => {
  it('рендерит секцию с группой и закрывается кнопкой', async () => {
    const fetchMock = vi.fn(async (url: string) => {
      if (url.endsWith('/override')) {
        return new Response(JSON.stringify({ enabled: false, rules: [] }), { status: 200 })
      }
      if (url.endsWith('/relay/status')) {
        return new Response(JSON.stringify({ running: false, groups: [] }), { status: 200 })
      }
      return new Response(JSON.stringify({}), { status: 200 })
    })
    vi.stubGlobal('fetch', fetchMock)

    const w = mount(GroupOverrideDialog, {
      props: { groupId: 'g1', groupName: 'тест', open: false },
      global: { stubs: { teleport: true } },
    })
    await w.setProps({ open: true })
    await nextTick()

    expect(w.text()).toContain('Привязка IP — тест')
    const section = w.findComponent(GroupOverrideSection)
    expect(section.exists()).toBe(true)
    expect(section.props('groupId')).toBe('g1')
    expect(section.props('open')).toBe(true)
    // открытие окна дёргает перезачит конфигурации группы (watch open)
    await vi.waitFor(() => expect(fetchMock.mock.calls.some((c) => (c[0] as string).includes('/mt/groups/g1/override'))).toBe(true))

    const close = w.findAll('button').find((b) => b.text() === 'Закрыть')
    expect(close).toBeTruthy()
    await close!.trigger('click')
    expect(w.emitted('update:open')?.at(-1)).toEqual([false])
    w.unmount()
  })
})
