import { describe, expect, it } from 'vitest'
import type { DnsHostsMtRes } from '../../api/types'
import { durToSec, healthFieldValid, mtBadgeFor, mtConflictText, mtDiffSummary } from './dnsLogic'

// парсер Go-длительностей MT в секунды (поля политики автопроверки)
describe('durToSec', () => {
  it.each([
    ['10s', 10],
    ['2s', 2],
    ['0s', 0],
    ['45s', 45],
    ['5m0s', 300],
    ['1m30s', 90],
    ['1h0m0s', 3600],
    ['500ms', 1], // субсекундное округляется вверх до секунды
  ])('%s -> %i', (input, want) => {
    expect(durToSec(input)).toBe(want)
  })

  it.each([['', null], ['мусор', null], ['10', null]])('%s -> null', (input, want) => {
    expect(durToSec(input)).toBe(want)
  })
})

// диапазоны валидации полей политики автопроверки
describe('healthFieldValid', () => {
  it('интервал 5-300', () => {
    expect(healthFieldValid('5', 5, 300)).toBe(true)
    expect(healthFieldValid('300', 5, 300)).toBe(true)
    expect(healthFieldValid('4', 5, 300)).toBe(false)
    expect(healthFieldValid('301', 5, 300)).toBe(false)
  })
  it('пауза возврата 0-3600', () => {
    expect(healthFieldValid('0', 0, 3600)).toBe(true)
    expect(healthFieldValid('3601', 0, 3600)).toBe(false)
  })
  it.each([['', false], ['2a', false], ['-2', false], ['2.5', false], [' 2', false]])(
    'мусор %s отвергается',
    (v) => {
      expect(healthFieldValid(v, 0, 3600)).toBe(false)
    },
  )
})

// сверка таблицы статических hosts MT с «свои + роутер» (карточка
// «Локальные записи»): кейс 28.12 - устройства получали старые адреса из
// таблицы MT при верных записях роутера
describe('сверка таблицы MT', () => {
  const mt = (over: Partial<DnsHostsMtRes>): DnsHostsMtRes => ({
    capable: true,
    synced: true,
    count: 0,
    stale: [],
    mtOnly: [],
    missing: [],
    conflicts: [],
    ...over,
  })

  it('MT без rev21 или старый бинарь без mt - сводки, бейджей и конфликтов нет', () => {
    expect(mtDiffSummary(undefined)).toBeNull()
    expect(mtDiffSummary(mt({ capable: false, synced: false }))).toBeNull()
    expect(mtBadgeFor(undefined, 'a.test')).toBeNull()
    expect(mtConflictText(undefined)).toBeNull()
    // способен ли MT - важнее содержимого: без rev21 ничего не рисуем
    expect(
      mtConflictText(
        mt({ capable: false, conflicts: [{ name: 'own.test', family: 'ipv4', own: '10.0.0.1', router: '10.0.0.2' }] }),
      ),
    ).toBeNull()
  })

  it('актуальная таблица - зелёная сводка с числом записей', () => {
    expect(mtDiffSummary(mt({ count: 3 }))).toEqual({
      text: 'Таблица MagiTrickle актуальна: 3 - её получают устройства',
      variant: 'ok',
    })
  })

  it('расхождение - счётчики по видам', () => {
    const s = mtDiffSummary(
      mt({
        synced: false,
        stale: [{ name: 'a.test', address: '1.1.1.1' }],
        mtOnly: [{ name: 'b.test', address: '2.2.2.2' }],
        missing: [{ name: 'c.test', address: '3.3.3.3' }],
      }),
    )
    expect(s?.variant).toBe('warn')
    expect(s?.text).toContain('устаревших копий 1')
    expect(s?.text).toContain('только в MT 1')
    expect(s?.text).toContain('нет в MT 1')
  })

  it('MT не ответил - ошибка в сводке, бейджи не строятся', () => {
    const broken = mt({ synced: false, error: 'MagiTrickle не отвечает' })
    expect(mtDiffSummary(broken)?.text).toContain('не читается: MagiTrickle не отвечает')
    expect(mtBadgeFor(broken, 'a.test')).toBeNull()
  })

  it('бейдж записи: устаревшая копия важнее отсутствия, чужие имена не задеваются', () => {
    const d = mt({
      synced: false,
      stale: [{ name: 'www.example.com', address: '192.0.2.10' }],
      missing: [
        { name: 'www.example.com', address: '198.51.100.20' },
        { name: 'gone.test', address: '10.0.0.7' },
      ],
    })
    expect(mtBadgeFor(d, 'WWW.Example.com')).toEqual({ text: 'в MT устаревшая копия: 192.0.2.10', variant: 'warn' })
    expect(mtBadgeFor(d, 'gone.test')).toEqual({ text: 'нет в таблице MT', variant: 'warn' })
    expect(mtBadgeFor(d, 'other.test')).toBeNull()
  })

  it('конфликт «свои против роутера» - текст с адресами; без конфликтов null', () => {
    expect(mtConflictText(mt({}))).toBeNull()
    const t = mtConflictText(
      mt({ conflicts: [{ name: 'own.test', family: 'ipv4', own: '10.0.0.1', router: '10.0.0.2' }] }),
    )
    expect(t).toContain('own.test (ipv4: свой 10.0.0.1, роутер 10.0.0.2)')
  })
})
