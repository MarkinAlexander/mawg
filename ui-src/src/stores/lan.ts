// Локальные подсети роутера (GET /lan/segments): галочки «локальные
// сети роутера» в источниках группы - гостевые сегменты Кинетика по
// одному хосту не перечислить. Без поллинга: читается при открытии
// диалога группы; сбой глушится - поле списка работает и руками.
import { reactive } from 'vue'
import { api } from '../api/client'
import type { LanSegmentsRes } from '../api/types'

interface LanState {
  loaded: boolean
  segments: LanSegmentsRes['segments']
  routerAddrs: string[]
}

const state = reactive<LanState>({
  loaded: false,
  segments: [],
  routerAddrs: [],
});

export function useLan() {
  async function refresh(): Promise<void> {
    try {
      const r = await api<LanSegmentsRes>('GET', '/lan/segments');
      state.segments = r.segments || [];
      state.routerAddrs = r.routerAddrs || [];
      state.loaded = true;
    } catch {
      // галочки - удобство; без данных просто не показываем блок
    }
  }
  return { state, refresh };
}
