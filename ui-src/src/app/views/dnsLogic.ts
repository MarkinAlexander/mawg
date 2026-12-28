// Чистые функции DNS-страницы (без Vue - тестируются напрямую, как groupsLogic).
import type { DnsHostsMtRes } from '../../api/types';

// durToSec - секунды из Go-длительности MT ("10s" -> 10, "5m0s" -> 300,
// "1m30s" -> 90, "0s" -> 0); нечитаемое/пустое - null.
export function durToSec(s: string): number | null {
  const re = /(\d+)(ms|[smh])/g;
  let total = 0;
  let matched = false;
  let m: RegExpExecArray | null;
  while ((m = re.exec(s)) !== null) {
    matched = true;
    const n = +m[1];
    if (m[2] === 'ms') total += n / 1000;
    else if (m[2] === 's') total += n;
    else if (m[2] === 'm') total += n * 60;
    else total += n * 3600;
  }
  if (!matched) return null;
  return Math.round(total);
}

export function healthFieldValid(v: string, min: number, max: number): boolean {
  return /^[0-9]+$/.test(v) && +v >= min && +v <= max;
}

// тексты вердиктов проб DNS (свои серверы Keenetic, уровни L1-L5, зоны) -
// единые для всех карточек страницы
export const verdictRu: Record<string, string> = { clean: 'работает', spoof: 'ПОДМЕНА', noanswer: 'нет ответа', error: 'недоступен' };
export function verdictVariant(v: string): 'ok' | 'warn' | 'err' {
  return v === 'clean' ? 'ok' : v === 'error' ? 'err' : 'warn';
}

// многострочное поле -> строки адресов (trim, пустые выброшены)
export const linesOf = (s: string): string[] => s.split('\n').map((x) => x.trim()).filter(Boolean);

// Карточка «Локальные записи»: таблица статических hosts MagiTrickle
// против «свои + записи роутера» (DnsHostsRes.mt). MT отвечает устройствам
// раньше резолвера роутера, расхождение = устройства получают не то, что
// роутер. Списки читаются с гардом: старый бинарь отдаёт карточку без mt.

export interface MtBadge {
  text: string;
  variant: 'ok' | 'warn';
}

// сводка таблицы: null - MT без rev21, показывать нечего
export function mtDiffSummary(mt: DnsHostsMtRes | undefined): MtBadge | null {
  if (!mt?.capable) return null;
  if (mt.error) return { text: `Таблица MagiTrickle не читается: ${mt.error}`, variant: 'warn' };
  if (mt.synced) return { text: `Таблица MagiTrickle актуальна: ${mt.count} - её получают устройства`, variant: 'ok' };
  const parts: string[] = [];
  if (mt.stale?.length) parts.push(`устаревших копий ${mt.stale.length}`);
  if (mt.mtOnly?.length) parts.push(`только в MT ${mt.mtOnly.length}`);
  if (mt.missing?.length) parts.push(`нет в MT ${mt.missing.length}`);
  return { text: `Таблица MagiTrickle расходится: ${parts.join(', ')}`, variant: 'warn' };
}

// бейдж записи (своей или роутерной) по сверке с MT: в таблице другой
// адрес этого имени либо имени в ней нет; null - записи в MT верны
export function mtBadgeFor(mt: DnsHostsMtRes | undefined, name: string): MtBadge | null {
  if (!mt?.capable || mt.error) return null;
  const n = name.toLowerCase();
  const stale = (mt.stale ?? []).filter((p) => p.name === n).map((p) => p.address);
  if (stale.length) return { text: `в MT устаревшая копия: ${stale.join(', ')}`, variant: 'warn' };
  if ((mt.missing ?? []).some((p) => p.name === n)) return { text: 'нет в таблице MT', variant: 'warn' };
  return null;
}

// конфликт «свои против роутера»: в таблицу попадают оба адреса, устройство
// получает их вперемешку. null - конфликтов нет
export function mtConflictText(mt: DnsHostsMtRes | undefined): string | null {
  if (!mt?.capable || !mt.conflicts?.length) return null;
  const list = mt.conflicts.map((c) => `${c.name} (${c.family}: свой ${c.own}, роутер ${c.router})`).join('; ');
  return `Имя есть и в своём списке, и у роутера с разными адресами - устройство получает оба вперемешку: ${list}. Оставьте один источник: уберите запись из «Своих» или правьте запись роутера.`;
}
