import { describe, expect, it } from 'vitest';
import {
  cidrCovers,
  missingTelegramRules,
  telegramCoverageGaps,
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

  it('возвращает только отсутствующие override-правила без дубля по CIDR', () => {
    const t = telegramTemplate().slice(0, 2);
    const missing = missingTelegramRules(t, [{
      sources: ['149.154.175.100/32'],
      target: t[0].target,
    }]);
    expect(missing).toEqual([t[1]]);
  });

  it('учитывает только активное более широкое правило с тем же IPv6-назначением', () => {
    const [rule] = telegramTemplate();
    expect(missingTelegramRules([rule], [{
      sources: ['149.154.160.0/20'],
      target: rule.target,
      on: true,
    }])).toEqual([]);
    expect(missingTelegramRules([rule], [{
      sources: ['149.154.160.0/20'],
      target: '2001:db8::1',
      on: true,
    }])).toEqual([rule]);
    expect(missingTelegramRules([rule], [{
      sources: ['149.154.160.0/20'],
      target: rule.target,
      on: false,
    }])).toEqual([rule]);
  });
});