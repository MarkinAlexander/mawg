import { beforeEach, describe, expect, it, vi } from 'vitest'
import { useLan } from './lan'

beforeEach(() => {
  vi.unstubAllGlobals();
  const { state } = useLan();
  state.loaded = false;
  state.segments = [];
  state.routerAddrs = [];
});

describe('lan store', () => {
  it('refresh наполняет сегменты и адреса роутера', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => new Response(JSON.stringify({
      segments: [{ cidr: '10.1.30.0/24', iface: 'Bridge1', title: 'Гостевая сеть' }],
      routerAddrs: ['10.1.30.1'],
    }), { status: 200 })));
    const { state, refresh } = useLan();
    await refresh();
    expect(state.loaded).toBe(true);
    expect(state.segments).toHaveLength(1);
    expect(state.segments[0].cidr).toBe('10.1.30.0/24');
    expect(state.routerAddrs).toEqual(['10.1.30.1']);
  });

  it('сбой API глушится: сегменты пусты, блок просто не показывается', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => { throw new TypeError('fail'); }));
    const { state, refresh } = useLan();
    await refresh();
    expect(state.loaded).toBe(false);
    expect(state.segments).toEqual([]);
    expect(state.routerAddrs).toEqual([]);
  });
});
