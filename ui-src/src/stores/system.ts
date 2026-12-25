// Системная проверка зависимостей: GET /system/check (сервер кэширует
// ответ на 3 минуты, так что частый опрос дешёв).
import { reactive } from 'vue'
import { api } from '../api/client'
import type { CoreDownloadsRes, CoreInfo, EnginesDiagRes, InstallRes, ManualUpdateInfo, ManualUploadAnalyze, SingboxSourceInfo, SniqReleases, SniqSettingsRes, SniqStatus, SystemCheckRes, UpdateInfo, UploadAnalyzeRes } from '../api/types'

const state = reactive<{ loaded: boolean; data: SystemCheckRes | null }>({ loaded: false, data: null });
const cores = reactive<{ loaded: boolean; list: CoreInfo[] }>({ loaded: false, list: [] });
const upd = reactive<{ info: UpdateInfo | null }>({ info: null });
// sniq (126-док): статус карточки + последний релиз (кэш на сервере 10 мин
// не заводили - карточка берёт релиз только для строки «доступно обновление»)
const sniq = reactive<{ loaded: boolean; status: SniqStatus | null; releases: SniqReleases | null }>({ loaded: false, status: null, releases: null });

let timer: ReturnType<typeof setInterval> | null = null;

// ход установок (MT, ядра, sniq) и самообновления mawg: объём/скорость
// для диалогов. Токен генерирует вызывающий, шлёт в payload и опрашивает
// бекенд; установщик пишет скачанные байты
export const installProgress = reactive({ active: false, done: 0, total: 0, speed: 0 });
let progressStop: (() => void) | null = null;

export function startProgressPoll(token: string): void {
  stopProgressPoll();
  installProgress.active = true;
  installProgress.done = 0;
  installProgress.total = 0;
  installProgress.speed = 0;
  let lastDone = 0;
  let lastAt = 0;
  const timerId = setInterval(async () => {
    try {
      const r = await fetch('/api/v1/system/install/progress?id=' + encodeURIComponent(token));
      if (!r.ok) return;
      const p = (await r.json()) as { active: boolean; done?: number; total?: number };
      if (!p.active) return;
      const now = Date.now();
      if (lastAt && installProgress.done >= lastDone) {
        const dt = (now - lastAt) / 1000;
        if (dt > 0.2) {
          const inst = (installProgress.done - lastDone) / dt;
          installProgress.speed = installProgress.speed > 0 ? installProgress.speed * 0.5 + inst * 0.5 : inst;
        }
      } else {
        installProgress.speed = 0;
      }
      if (p.done !== undefined) installProgress.done = p.done;
      if (p.total) installProgress.total = p.total;
      lastDone = installProgress.done;
      lastAt = now;
    } catch {
      // сеть - следующий тик
    }
  }, 800);
  progressStop = () => {
    clearInterval(timerId);
    installProgress.active = false;
  };
}

export function stopProgressPoll(): void {
  if (progressStop) {
    progressStop();
    progressStop = null;
  }
}

export function useSystem() {
  async function refresh(): Promise<void> {
    try {
      const data = await api<SystemCheckRes>('GET', '/system/check');
      state.data = data;
      state.loaded = true;
    } catch {
      // сеть - держим предыдущее
    }
  }
  async function refreshCores(): Promise<void> {
    try {
      const data = await api<{ cores: CoreInfo[] }>('GET', '/cores');
      cores.list = data.cores || [];
      cores.loaded = true;
    } catch {
      // сеть - держим предыдущее
    }
  }
  async function refreshSniq(): Promise<void> {
    try {
      sniq.status = await api<SniqStatus>('GET', '/sniq/status');
      sniq.loaded = true;
    } catch {
      // сеть - держим предыдущее
    }
  }
  function start(intervalMs = 60000) {
    void refresh();
    void refreshCores();
    void refreshSniq();
    if (timer) return;
    timer = setInterval(() => {
      void refresh();
      void refreshCores();
      void refreshSniq();
    }, intervalMs);
  }
  function stop() {
    if (timer) {
      clearInterval(timer);
      timer = null;
    }
  }
  async function checkUpdate(): Promise<UpdateInfo> {
    const info = await api<UpdateInfo>('GET', '/system/update/check');
    upd.info = info;
    return info;
  }
  // источники установки ядра sing-box (живой дискавери, кэш 10 мин)
  async function coreSources(): Promise<SingboxSourceInfo[]> {
    try {
      const data = await api<{ sources: SingboxSourceInfo[] }>('GET', '/cores/singbox/sources');
      return data.sources || [];
    } catch {
      return [];
    }
  }
  // установка компонента идёт до пары минут - raw fetch, БЕЗ 90с-таймаута
  // api() (легаси тоже ходил сырым fetch). Токен прогресса: панель
  // опрашивает бекенд, установщик пишет скачанные байты
  async function install(payload: { id: string; flavor?: string; source?: string; backup?: boolean; replace?: boolean; workdir?: string }): Promise<InstallRes> {
    const token = 'ins-' + Date.now().toString(36) + Math.random().toString(36).slice(2, 8);
    startProgressPoll(token);
    try {
      const r = await fetch('/api/v1/system/install', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ ...payload, progress: token }),
      });
      return (await r.json()) as InstallRes;
    } finally {
      stopProgressPoll();
    }
  }
  async function setSingboxMode(mode: string): Promise<{ mode?: string; warning?: string }> {
    return api('POST', '/singbox/mode', { mode });
  }
  async function setSingboxCache(mode: 'off' | 'tmp'): Promise<void> {
    await api('POST', '/singbox/cache-file', { mode });
  }
  // рестарт активного MagiTrickle (платформенно: Кинетик mtc/S99,
  // OpenWrt mtc/magitrickle) - кнопка на вкладке Система
  async function mtRestart(): Promise<void> {
    await api('POST', '/system/mt-restart', {});
  }
  // ручная перепроверка глючной сборки MT (114-док): проба совместимости,
  // чистая запись снимает липкий флаг; результат - в журнале и в статусе
  async function mtRecheck(): Promise<void> {
    await api('POST', '/system/mt-recheck', {});
  }
  // Уровень лога MT (rev22 форка): кноб на «Системе» - поднять для
  // диагностики, вернуть назад; форк применяет сразу и пишет в свой конфиг
  async function mtLogLevel(): Promise<{ level: string; mtCapable: boolean }> {
    return api<{ level: string; mtCapable: boolean }>('GET', '/mt/loglevel');
  }
  async function setMtLogLevel(level: string): Promise<void> {
    await api('PUT', '/mt/loglevel', { level });
  }
  // lifecycle ядра: start|stop|restart|enable|disable|uninstall
  async function corePower(id: string, action: string): Promise<CoreInfo> {
    const r = await api<{ core: CoreInfo }>('POST', `/cores/${id}/power`, { action });
    const i = cores.list.findIndex((c) => c.id === id);
    if (i >= 0) cores.list[i] = r.core;
    else cores.list.push(r.core);
    return r.core;
  }
  // заливка бинаря/пакета движка, фаза 1 - analyze (112-док 4.1, слово
  // владельца 04.11: панель сама понимает, sing-box/mihomo/пакет MT это):
  // multipart в tmpfs + детект, ничего не меняется до подтверждения
  async function analyzeCoreBinary(file: File): Promise<UploadAnalyzeRes> {
    const form = new FormData();
    form.append('file', file, file.name);
    const ctrl = new AbortController();
    const timer = setTimeout(() => ctrl.abort(), 8 * 60_000);
    try {
      const r = await fetch('/api/v1/cores/binary', { method: 'POST', body: form, signal: ctrl.signal });
      return (await r.json()) as UploadAnalyzeRes;
    } finally {
      clearTimeout(timer);
    }
  }
  // фаза 2 - применить распознанное (ядра - конвейер замены, MT - пакет)
  async function applyCoreBinary(backup: boolean): Promise<InstallRes> {
    const r = await fetch('/api/v1/cores/binary/apply', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ backup }),
    });
    return (await r.json()) as InstallRes;
  }
  // прямые ссылки на релизные ассеты под арх роутера (кэш 10 мин)
  async function coreDownloads(): Promise<CoreDownloadsRes | null> {
    try {
      return await api<CoreDownloadsRes>('GET', '/cores/downloads');
    } catch {
      return null;
    }
  }
  // диагностика движков: живость/версии/хвосты логов
  async function enginesDiag(): Promise<EnginesDiagRes | null> {
    try {
      return await api<EnginesDiagRes>('GET', '/system/engines');
    } catch {
      return null;
    }
  }
  // sniq (126-док): релизы для строки «доступно обновление»
  async function sniqReleases(): Promise<SniqReleases | null> {
    try {
      sniq.releases = await api<SniqReleases>('GET', '/sniq/releases');
      return sniq.releases;
    } catch {
      return null;
    }
  }
  // ручная установка бинаря mawg (загрузка с ПК: повышение и откат);
  // фаза проверки локальна и без GitHub
  async function mawgManualInfo(): Promise<ManualUpdateInfo | null> {
    try {
      return await api<ManualUpdateInfo>('GET', '/system/update/manual-info');
    } catch {
      return null;
    }
  }
  async function uploadMawgBinary(file: File): Promise<ManualUploadAnalyze> {
    const form = new FormData();
    form.append('file', file, file.name);
    const r = await fetch('/api/v1/system/update/upload', { method: 'POST', body: form });
    return (await r.json()) as ManualUploadAnalyze;
  }
  async function applyMawgBinary(): Promise<{ ok?: string; from?: string; to?: string; error?: string }> {
    const r = await fetch('/api/v1/system/update/upload/apply', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: '{}',
    });
    return (await r.json()) as { ok?: string; from?: string; to?: string; error?: string };
  }
  // lifecycle демона: start|stop|restart|uninstall (uninstall - полное
  // удаление: бинарь, init-скрипт, конфиг, адреса из групп)
  async function sniqPower(action: string): Promise<void> {
    await api('POST', '/sniq/power', { action });
    await refreshSniq();
  }
  // настройки карточки: адрес/токен/вкл; токен null = не менять
  async function setSniqSettings(payload: { enabled: boolean; url?: string; token?: string | null }): Promise<SniqSettingsRes> {
    return api<SniqSettingsRes>('PUT', '/sniq/settings', payload);
  }
  // установка из загруженного вручную архива (офлайн-роутер): минуты,
  // сырой fetch без 90с-таймаута api()
  async function sniqUpload(file: File): Promise<InstallRes> {
    const form = new FormData();
    form.append('file', file, file.name);
    const r = await fetch('/api/v1/sniq/upload', { method: 'POST', body: form });
    return (await r.json()) as InstallRes;
  }
  return { state, cores, upd, sniq, refresh, refreshCores, refreshSniq, start, stop, checkUpdate, coreSources, install, setSingboxMode, setSingboxCache, corePower, mtRestart, mtRecheck, mtLogLevel, setMtLogLevel, analyzeCoreBinary, applyCoreBinary, coreDownloads, enginesDiag, sniqReleases, sniqPower, setSniqSettings, sniqUpload, mawgManualInfo, uploadMawgBinary, applyMawgBinary };
}
