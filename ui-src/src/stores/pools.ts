// Мутации пулов (легаси actPool 367/upload 352/toggleCfg 377/moveCfg 388/
// delCfg 393/delPool 398/importPremium/premium-country, создание 670-805,
// настройки openSettings/spSave 935-1043). Данные карточек - из useStatus()
// (GET /status каждые 5с); после мутаций - отложенное перечитывание
// (легаси setTimeout(refresh, 700)), кроме быстрых конфиг-хвостов - там сразу.
import { api, apiForm, apiText } from '../api/client'
import { useStatus } from './status'
import type { LinkInspect, PoolEngine, PoolMember, SlotInfo, SmartCascadeState } from '../api/types'

export type PoolAct = 'enable' | 'disable' | 'rotate' | 'check';

// ответ POST /pools/{name}/configs (легаси upload)
export interface UploadRes {
  added: number
  duplicates?: string[]
  errors?: string[]
  warnings?: string[]
}

// тело создания пула из конфигов (легаси pCreate, режим cfg);
// engineMode "singbox" - пустой пул сразу на движке (95-док, слово
// владельца 30.10): конфиги (в т.ч. AWG 3.x) льются после создания
export interface CreatePoolBody {
  name: string
  fallback: string
  keeneticSlot?: string
  openwrtProto?: string
  engineMode?: string
  engineCore?: string
}

export function usePoolActions() {
  const { refresh } = useStatus();

  function later(): void {
    setTimeout(() => void refresh(), 700);
  }

  async function act(name: string, act: PoolAct): Promise<void> {
    await api('POST', `/pools/${encodeURIComponent(name)}/${act}`, {});
    later();
  }

  // удаление пула (слово владельца 30.10): devices - судьба групп его
  // устройств (97-док): delete - удалить вместе с пулом, direct -
  // оставить выключенными (устройства идут напрямую, без интернета
  // никто не остаётся); пусто = серверный дефолт direct
  async function del(name: string, devices?: 'delete' | 'direct'): Promise<void> {
    const q = devices ? `?devices=${devices}` : '';
    await api('DELETE', `/pools/${encodeURIComponent(name)}${q}`);
    void refresh();
  }

  async function upload(name: string, files: FileList | File[]): Promise<UploadRes> {
    const list = Array.from(files);
    if (!list.length) return { added: 0 };
    const fd = new FormData();
    for (const f of list) fd.append('files', f);
    const r = await apiForm<UploadRes>('POST', `/pools/${encodeURIComponent(name)}/configs`, fd);
    void refresh();
    return r;
  }

  // сервер отказал (например, адрес занят другим интерфейсом) - стор просто
  // перечитывает статус, тумблер возвращается к фактическому состоянию
  async function toggleCfg(name: string, file: string, enabled: boolean): Promise<void> {
    await api('POST', `/pools/${encodeURIComponent(name)}/configs/${encodeURIComponent(file)}/enable`, { enabled });
    void refresh();
  }

  async function moveCfg(name: string, file: string, delta: number): Promise<void> {
    await api('POST', `/pools/${encodeURIComponent(name)}/configs/${encodeURIComponent(file)}/move`, { delta });
    void refresh();
  }

  async function delCfg(name: string, file: string): Promise<void> {
    await api('DELETE', `/pools/${encodeURIComponent(name)}/configs/${encodeURIComponent(file)}`);
    void refresh();
  }
  // массовое удаление: выбранное или всё (files пуст = все) - один запрос,
  // одна запись на диск; возвращает сколько удалено
  async function delCfgs(name: string, files: string[]): Promise<number> {
    const body = files.length ? { files } : { all: true };
    const r = await api<{ deleted: number }>('POST', `/pools/${encodeURIComponent(name)}/configs/delete`, body);
    void refresh();
    return r.deleted;
  }

  // явное переключение интерфейса на конкретный конфиг (POST /activate,
  // сервер проверяет конфликт живых адресов)
  async function activateCfg(name: string, file: string): Promise<void> {
    await api('POST', `/pools/${encodeURIComponent(name)}/activate`, { file });
    void refresh();
  }

  async function importPremium(name: string, key: string): Promise<void> {
    await api('POST', `/pools/${encodeURIComponent(name)}/premium`, { key });
    void refresh();
  }

  async function switchPremiumCountry(name: string, country: string): Promise<void> {
    await api('POST', `/pools/${encodeURIComponent(name)}/premium/country`, { country });
    void refresh();
  }

  async function create(body: CreatePoolBody): Promise<void> {
    await api('POST', '/pools', body);
    void refresh();
  }

  async function createFromSource(body: CreatePoolBody & { source: string; exchange?: boolean; via?: string; country?: string }): Promise<SourcePlanRes> {
    const r = await api<SourcePlanRes>('POST', '/pools/from-source', body);
    void refresh();
    return r;
  }

  // Amnezia Free: повтор с решением капчи - тем же телом + captchaId/Solution
  async function requestFree(fields: { name: string; fallback: string; keeneticSlot?: string }, answer?: { id: string; solution: string }): Promise<SourcePlanRes> {
    const body = answer ? { ...fields, captchaId: answer.id, captchaSolution: answer.solution } : fields;
    const r = await api<SourcePlanRes>('POST', answer ? '/pools/amnezia-free/captcha' : '/pools/amnezia-free', body);
    void refresh();
    return r;
  }

  async function inspect(source: string): Promise<LinkInspect> {
    return api<LinkInspect>('POST', '/links/inspect', { source });
  }

  async function slots(): Promise<SlotInfo[]> {
    const r = await api<{ slots: SlotInfo[] }>('GET', '/slots');
    return r.slots || [];
  }

  async function createSlot(): Promise<string> {
    const r = await api<{ slot: string }>('POST', '/slots/create', {});
    return r.slot || '';
  }

  async function refreshSource(name: string, body: { source: string; country?: string }): Promise<SourcePlanRes> {
    const r = await api<SourcePlanRes>('POST', `/pools/${encodeURIComponent(name)}/refresh-source`, body);
    void refresh();
    return r;
  }

  async function update(name: string, body: Record<string, unknown>): Promise<void> {
    await api('PUT', `/pools/${encodeURIComponent(name)}`, body);
    void refresh();
  }

  async function rename(name: string, newName: string): Promise<void> {
    await api('POST', `/pools/${encodeURIComponent(name)}/rename`, { name: newName });
    later();
  }

  async function reissueFree(name: string, answer?: { id: string; solution: string }): Promise<SourcePlanRes> {
    const r = await api<SourcePlanRes>('POST', `/pools/${encodeURIComponent(name)}/free/reissue`, answer ? { captchaId: answer.id, captchaSolution: answer.solution } : {});
    void refresh();
    return r;
  }

  async function members(name: string): Promise<PoolMember[]> {
    const r = await api<{ members: PoolMember[] }>('GET', `/pools/${encodeURIComponent(name)}/members`);
    return r.members || [];
  }

  // кто использует пул (14.11): наборы-участники, зоны с путём в него,
  // фоллбеки других пулов - предупреждение ДО удаления (аудит 12.11
  // подсвечивает постфактум, ссылка мёртвая уже после)
  async function references(name: string): Promise<PoolRefs> {
    const r = await api<Partial<PoolRefs>>('GET', `/pools/${encodeURIComponent(name)}/references`);
    return { bundles: r.bundles || [], zones: r.zones || [], pools: r.pools || [] };
  }
  async function engine(name: string): Promise<PoolEngine> {
    return api<PoolEngine>('GET', `/pools/${encodeURIComponent(name)}/engine`);
  }

  async function engineSelect(name: string, node: string): Promise<void> {
    await api('PUT', `/pools/${encodeURIComponent(name)}/engine/select`, { node });
    void refresh();
  }
  // ручной порядок узлов (13.11): переживает обновление подписок (новые -
  // в конец); пересобирает движок, чтобы порядок доехал до конфига группы
  async function nodeOrder(name: string, order: string[]): Promise<void> {
    await api('PUT', `/pools/${encodeURIComponent(name)}/node-order`, { order });
    void refresh();
  }

  async function engineToggle(name: string, node: string): Promise<{ ok: boolean; off: boolean }> {
    const r = await api<{ ok: boolean; off: boolean }>('POST', `/pools/${encodeURIComponent(name)}/engine/toggle`, { node });
    void refresh();
    return r;
  }
  async function engineRetest(name: string): Promise<Record<string, number>> {
    const r = await api<{ ok: boolean; delays?: Record<string, number> }>('POST', `/pools/${encodeURIComponent(name)}/engine/retest`, {});
    void refresh();
    return r.delays || {};
  }

  // умный каскад (86-док): ручные кнопки - проверить прямой сейчас /
  // завернуть в каскад / вернуть напрямую; ответ - свежий стейт автомата
  async function smartCascade(name: string, act: 'check-now' | 'on' | 'off'): Promise<SmartCascadeState | null> {
    const r = await api<{ smart: SmartCascadeState | null }>('POST', `/pools/${encodeURIComponent(name)}/smart-cascade/${act}`, {});
    void refresh();
    return r.smart ?? null;
  }

  async function configText(name: string, file: string): Promise<string> {
    return apiText(`/pools/${encodeURIComponent(name)}/configs/${encodeURIComponent(file)}`);
  }

  // Перенумерация локальных адресов (120-док, слово владельца 15.11):
  // base - адрес первого конфига, следующим файлам +1 к последнему
  // октету; files пуст - весь пул. Либо явные addresses 1:1 к files
  // (правка по одному, слово владельца 20.11)
  async function readdress(name: string, body: { base?: string; files?: string[]; addresses?: string[] }): Promise<ReaddressRes> {
    const r = await api<ReaddressRes>('POST', `/pools/${encodeURIComponent(name)}/configs/readdress`, body);
    later();
    return r;
  }

  return {
    act, del, upload, toggleCfg, moveCfg, delCfg, delCfgs, activateCfg, importPremium, switchPremiumCountry,
    create, createFromSource, requestFree, inspect, slots, createSlot,
    refreshSource, update, rename, reissueFree, members, configText, engine, engineSelect, nodeOrder, engineToggle, engineRetest, smartCascade, references, readdress,
  };
}

// ответ POST /pools/{name}/configs/readdress (120-док)
export interface ReaddressRes {
  changed: { file: string; old?: string; address: string }[]
  warnings?: string[]
}

// ответ GET /pools/{name}/references: кто ссылается на пул
export interface PoolRefs {
  bundles: string[]
  zones: string[]
  pools: string[]
}

// SourcePlan из api/types
type SourcePlanRes = import('../api/types').SourcePlan;
