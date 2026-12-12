import { describe, expect, it } from 'vitest';
import { telegramTemplate } from './overrideLogic';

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
});