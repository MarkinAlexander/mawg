import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import DnsHostsCard from './DnsHostsCard.vue'
import type { DnsHostsMtRes, DnsHostsRes } from '../../api/types'

// Карточка «Локальные записи» × таблица статических hosts MagiTrickle:
// сводка, бейджи записей, блок «только в MT», кнопка пересборки. Логика
// сверки - dnsLogic.test.ts; старый бинарь без mt карточку не ломает.

const { push } = vi.hoisted(() => ({ push: vi.fn() }))

vi.mock('../../stores/toast', () => ({ useToast: () => ({ push }) }))
vi.mock('../../stores/confirm', () => ({ useConfirm: () => ({ confirm: async () => true }) }))

// кейс 28.12: внешний скрипт переписал запись роутера - в MT старый адрес,
// чужое имя, своей записи в таблице нет, свой адрес расходится с роутером
const diverged: DnsHostsMtRes = {
  capable: true,
  synced: false,
  count: 3,
  stale: [{ name: 'www.example.com', address: '192.0.2.10' }],
  mtOnly: [{ name: 'old.test', address: '10.9.9.9' }],
  missing: [{ name: 'own.test', address: '10.0.0.1' }],
  conflicts: [{ name: 'own.test', family: 'ipv4', own: '10.0.0.1', router: '10.0.0.2' }],
}

const card: DnsHostsRes = {
  platform: 'keenetic',
  router: [{ name: 'www.example.com', ipv4: '198.51.100.20', source: 'ndm', own: false }],
  own: [{ id: 'h1', name: 'own.test', ipv4: '10.0.0.1' }],
  v6Capable: false,
  mt: diverged,
}

const synced: DnsHostsMtRes = {
  capable: true,
  synced: true,
  count: 2,
  stale: [],
  mtOnly: [],
  missing: [],
  conflicts: [],
}

type Stub = (url: string, opts?: RequestInit) => Promise<Response>

// res.current - то, что отдаёт GET; POST resync заменяет mt на synced
function apiStub(res: { current: DnsHostsRes }, posts: string[] = []): Stub {
  return async (url, opts) => {
    if (url.endsWith('/dns/hosts/resync') && (opts?.method ?? 'GET') === 'POST') {
      posts.push(url)
      res.current = { ...res.current, mt: { ...synced, changed: true, removed: 2, added: 1 } }
      return new Response(JSON.stringify({ ok: true, mt: res.current.mt }), { status: 200 })
    }
    return new Response(JSON.stringify(res.current), { status: 200 })
  }
}

async function mountCard(stub: Stub) {
  vi.stubGlobal('fetch', stub)
  const w = mount(DnsHostsCard)
  await flushPromises()
  return w
}

const cardText = (w: ReturnType<typeof mount>) => w.find('#card-dns-hosts').text()

beforeEach(() => {
  vi.unstubAllGlobals()
  push.mockClear()
})

describe('DnsHostsCard - таблица MagiTrickle', () => {
  it('расхождение: сводка, бейдж своей записи, «только в MT», конфликт', async () => {
    const w = await mountCard(apiStub({ current: card }))
    const text = cardText(w)
    expect(text).toContain('Таблица MagiTrickle расходится')
    expect(text).toContain('устаревших копий 1')
    // своя запись (вкладка «Свои» открыта по умолчанию): в таблице её нет
    expect(text).toContain('нет в таблице MT')
    expect(text).toContain('old.test')
    expect(text).toContain('10.9.9.9')
    expect(text).toContain('own.test (ipv4: свой 10.0.0.1, роутер 10.0.0.2)')
    w.unmount()
  })

  it('запись роутера помечается устаревшей копией в MT', async () => {
    const w = await mountCard(apiStub({ current: card }))
    const tabs = w.findAll('.tabs .uibtn')
    expect(tabs[1].text()).toContain('Роутер')
    await tabs[1].trigger('click')
    const text = cardText(w)
    expect(text).toContain('198.51.100.20')
    expect(text).toContain('в MT устаревшая копия: 192.0.2.10')
    w.unmount()
  })

  it('кнопка «Синхронизировать MT» зовёт POST resync и карточка показывает актуальность', async () => {
    const posts: string[] = []
    const w = await mountCard(apiStub({ current: card }, posts))
    const btn = w.findAll('#card-dns-hosts .uibtn').find((b) => b.text() === 'Синхронизировать MT')
    expect(btn).toBeDefined()
    await btn!.trigger('click')
    await flushPromises()
    expect(posts).toEqual(['/api/v1/dns/hosts/resync'])
    expect(push).toHaveBeenCalledWith('Таблица MagiTrickle пересобрана: убрано 2, добавлено 1')
    const text = cardText(w)
    expect(text).toContain('Таблица MagiTrickle актуальна: 2')
    expect(text).not.toContain('old.test')
    w.unmount()
  })

  it('актуальная таблица: зелёная сводка, бейджей и лишних записей нет', async () => {
    const w = await mountCard(apiStub({ current: { ...card, mt: synced } }))
    const text = cardText(w)
    expect(text).toContain('Таблица MagiTrickle актуальна: 2')
    expect(text).not.toContain('устаревшая копия')
    expect(text).not.toContain('нет в таблице MT')
    expect(text).not.toContain('old.test')
    w.unmount()
  })

  it('MT не ответил: ошибка в сводке, кнопки пересборки нет', async () => {
    const w = await mountCard(
      apiStub({ current: { ...card, mt: { ...diverged, error: 'MagiTrickle не отвечает' } } }),
    )
    const text = cardText(w)
    expect(text).toContain('Таблица MagiTrickle не читается: MagiTrickle не отвечает')
    expect(text).not.toContain('Синхронизировать MT')
    w.unmount()
  })

  it('старый бинарь без mt и MT без rev21: карточка работает как раньше', async () => {
    const noMt = await mountCard(apiStub({ current: { ...card, mt: undefined } }))
    let text = cardText(noMt)
    expect(text).toContain('own.test')
    expect(text).not.toContain('MagiTrickle')
    noMt.unmount()

    const oldRev = await mountCard(apiStub({ current: { ...card, mt: { ...diverged, capable: false } } }))
    text = cardText(oldRev)
    expect(text).not.toContain('MagiTrickle')
    oldRev.unmount()
  })

  it('подсказка про ipv6 на Keenetic - компонент, а не сырой тег (забытый импорт)', async () => {
    const w = await mountCard(apiStub({ current: card }))
    const banner = w.find('#card-dns-hosts .uibanner')
    expect(banner.exists()).toBe(true)
    expect(banner.text()).toContain('Keenetic не умеет ipv6 host')
    expect(w.find('#card-dns-hosts').html()).not.toContain('<uibanner')
    w.unmount()
  })
})
