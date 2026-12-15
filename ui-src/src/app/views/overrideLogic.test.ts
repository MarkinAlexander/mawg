import { describe, expect, it } from 'vitest';
import {
  cidrCovers,
  mergeTelegramRules,
  sameOverrideRules,
  telegramCoverageGaps,
  telegramOverrideConflicts,
  telegramTemplate,
} from './overrideLogic';

// Шаблон Telegram IPv6 (§10 ТЗ): 11 правил, порядок значим,
// у каждого - источники и IPv6-цель.
describe('telegramTemplate', () => {
  it('содержит все правила шаблона', () => {
    const t = telegramTemplate();
    expect(t.length).toBe(11);
    for (const r of t) {
      expect(r.sources.length).toBeGreaterThan(0);
      expect(r.target).toContain(':');
    }
  });

  it('сохраняет все 11 исходных соответствий и их фактический first-match результат', () => {
    const expected = [
      { sources: ['149.154.175.100/32'], target: '2001:b28:f23d:f003::a' },
      { sources: ['149.154.175.55/32', '149.154.175.50/32', '149.154.175.54/32'], target: '2001:b28:f23d:f001::a' },
      { sources: ['149.154.167.151/32', '149.154.167.222/32'], target: '2001:67c:4e8:f002::b' },
      { sources: ['149.154.167.91/32', '149.154.167.92/32'], target: '2001:67c:4e8:f004::a' },
      { sources: ['149.154.166.120/32'], target: '2001:67c:4e8:f004::b' },
      { sources: ['149.154.167.41/32', '149.154.167.51/32', '95.161.76.100/32'], target: '2001:67c:4e8:f002::a' },
      { sources: ['91.108.56.185/32', '149.154.171.5/32'], target: '2001:b28:f23f:f005::a' },
      { sources: ['149.154.172.0/22', '91.108.12.0/22'], target: '2001:b28:f23d:f001::a' },
      { sources: ['149.154.164.0/23', '149.154.166.0/24'], target: '2001:67c:4e8:f004::a' },
      { sources: ['149.154.160.0/22', '149.154.167.0/24', '91.108.4.0/22', '91.108.8.0/22', '95.161.64.0/20'], target: '2001:67c:4e8:f002::a' },
      { sources: ['149.154.168.0/22', '91.108.16.0/22', '91.108.56.0/22'], target: '2001:b28:f23f:f005::a' },
    ];
    const template = telegramTemplate();
    expect(template).toEqual(expected);
    const merged = mergeTelegramRules(template, [{ on: true, sources: ['0.0.0.0/0'], target: '2001:db8::dead' }]);
    for (const row of expected) {
      for (const source of row.sources) {
        const first = merged.find((rule) => rule.on !== false && rule.sources.some((range) => cidrCovers(range, source)));
        expect(first?.target, source).toBe(row.target);
      }
    }
  });

  it('первое и последнее правило совпадают с ТЗ', () => {
    const t = telegramTemplate();
    expect(t[0]).toEqual({ sources: ['149.154.175.100/32'], target: '2001:b28:f23d:f003::a' });
    expect(t[10]).toEqual({
      sources: ['149.154.168.0/22', '91.108.16.0/22', '91.108.56.0/22'],
      target: '2001:b28:f23f:f005::a',
    });
  });

  it('источники - IPv4-адреса или подсети', () => {
    for (const r of telegramTemplate()) {
      for (const s of r.sources) {
        expect(s).toMatch(/^\d+\.\d+\.\d+\.\d+(\/\d+)?$/);
      }
    }
  });

  it('считает более широкую обычную подсеть покрытием', () => {
    expect(cidrCovers('149.154.160.0/20', '149.154.167.151/32')).toBe(true);
    expect(cidrCovers('149.154.167.0/25', '149.154.167.151/32')).toBe(false);
    expect(telegramCoverageGaps(telegramTemplate(), [
      { type: 'subnet', rule: '149.154.160.0/21', enable: true },
    ])).toContain('149.154.175.100/32');
  });

  it('сохраняет порядок first-match шаблона и пользовательских правил', () => {
    const template = telegramTemplate();
    const custom = { on: true, sources: ['8.8.8.8/32'], target: '2001:db8::8' };
    const existing = [
      { on: true, sources: ['149.154.175.100/32'], target: template[0].target },
      { on: true, sources: ['149.154.160.0/19'], target: '2001:db8::7' },
      custom,
      { on: false, sources: ['149.154.160.0/19'], target: '2001:db8::9' },
    ];
    const merged = mergeTelegramRules(template, existing);
    expect(merged.slice(0, template.length)).toEqual(template.map((r) => ({ ...r, on: true })));
    expect(merged.slice(template.length)).toEqual([
      { ...existing[1] }, custom, existing[3],
    ]);
    const firstMatch = merged.find((r) => r.on !== false && r.sources.some((s) => cidrCovers(s, '149.154.175.100/32')));
    expect(firstMatch?.target).toBe(template[0].target);
  });

  it('перечисляет активные конфликтующие правила, но не выключенные', () => {
    const conflicts = telegramOverrideConflicts(telegramTemplate(), [
      { on: true, sources: ['149.154.160.0/19'], target: '2001:db8::1' },
      { on: false, sources: ['149.154.160.0/19'], target: '2001:db8::2' },
      { on: true, sources: ['8.8.8.8/32'], target: '2001:db8::3' },
    ]);
    expect(conflicts).toEqual([{ on: true, sources: ['149.154.160.0/19'], target: '2001:db8::1' }]);
  });

  it('считает повторное применение полного шаблона идемпотентным', () => {
    const template = telegramTemplate();
    const complete = template.map((row) => ({ ...row, on: true }));
    expect(sameOverrideRules(mergeTelegramRules(template, complete), complete)).toBe(true);
  });
});