import { beforeEach, describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import { nextTick } from 'vue'
import DnsView from './DnsView.vue'
import { useStatus } from '../../stores/status'
import type { DnsState, DnsPolicyRes, DnsUpstreamsRes, KeeneticOwn, Status } from '../../api/types'

// DNS-раздел: состояние службы DNS + резервные серверы MT + правила
// автопереключения L1-L5. Формулировки - «язык задач», подробности в [?]
// (UiHelp, 67-док).

const statePayload: DnsState = {
  platform: 'openwrt',
  dnsmasq: { servers: ['127.0.0.1#3553'], inMT: true, noresolv: false, cacheSize: 1000, strict: false },
  mt: { upstream: '8.8.8.8:53', upstreams: ['8.8.8.8:53', '77.88.8.8:53'], remap53: true },
}

const cascadePayload: DnsUpstreamsRes = {
  capable: true,
  state: {
    available: true,
    health: { enabled: true, interval: '10s', timeout: '2s', failCycles: 3, restoreCycles: 2, restoreGap: '5m0s' },
    upstreams: [
      { address: '8.8.8.8:53', alive: true, active: true, fails: 0, oks: 5, lastSwap: '0001-01-01T00:00:00Z' },
      {
        address: '77.88.8.8:53',
        alive: false,
        active: false,
        fails: 3,
        oks: 0,
        lastSwap: '2026-10-16T10:00:00Z',
        reason: 'подмена: канонических адресов нет',
      },
    ],
  },
}

function apiStub(state: DnsState = statePayload, cascade: DnsUpstreamsRes | null = null, capture?: { put?: unknown }) {
  return vi.fn(async (url: string, opts?: RequestInit) => {
    if (url.endsWith('/dns/upstreams')) {
      if ((opts?.method ?? 'GET') === 'PUT') {
        if (capture) capture.put = JSON.parse(String(opts?.body))
        return new Response(JSON.stringify({ ok: true }), { status: 200 })
      }
      if (cascade === null) {
        return new Response(JSON.stringify({ error: 'MT недоступен' }), { status: 502 })
      }
      return new Response(JSON.stringify(cascade), { status: 200 })
    }
    if (url.endsWith('/dns/policy')) {
      if ((opts?.method ?? 'GET') === 'PUT') {
        return new Response(JSON.stringify({ ok: true }), { status: 200 })
      }
      return new Response(JSON.stringify({ capable: false, policy: { enabled: false } }), { status: 200 })
    }
    if (url.endsWith('/dns/state')) {
      return new Response(JSON.stringify(state), { status: 200 })
    }
    if (url.endsWith('/dns/managed')) {
      if ((opts?.method ?? 'GET') === 'PUT') {
        if (capture) capture.put = JSON.parse(String(opts?.body))
        return new Response(JSON.stringify({ ok: true }), { status: 200 })
      }
      return new Response(JSON.stringify({ managed: null, remap53: state.mt.remap53, platform: state.platform }), { status: 200 })
    }
    if (url.endsWith('/dns/dnsmasq')) {
      return new Response(JSON.stringify({ ok: true, state }), { status: 200 })
    }
    return new Response(JSON.stringify({}), { status: 200 })
  })
}

vi.mock('../../stores/confirm', () => ({
  useConfirm: () => ({ confirm: async () => true }),
}))
vi.mock('../../stores/toast', () => ({
  useToast: () => ({ push: vi.fn() }),
}))

beforeEach(() => {
  vi.unstubAllGlobals()
  const s = useStatus()
  s.stop()
  s.state.data = null
})

describe('DnsView - состояние DNS (OpenWrt)', () => {
  const waitState = async (w: ReturnType<typeof mount>): Promise<void> => {
    // (строка «Надёжность» рендерится и без данных - ждём данные /dns/state)
    await vi.waitFor(() => expect(w.find('#card-dns').text()).toContain('Служба DNS'))
  }

  it('грузит состояние, бейджи «через MT»/перенаправление/серверы, кнопка возврата', async () => {
    const stub = apiStub(statePayload, { capable: false })
    vi.stubGlobal('fetch', stub)
    const w = mount(DnsView)
    await waitState(w)

    const text = w.find('#card-dns').text()
    expect(text).toContain('через MT (127.0.0.1#3553)')
    expect(text).toContain('весь :53 → MT')
    expect(text).toContain('8.8.8.8:53 → 77.88.8.8:53 (первый - главный)')
    expect(w.find('#card-dns .dnsactions .uibtn').text()).toContain('Вернуть на прямые DNS')
    // UiHelp разрешён компонентом, не <uihelp>-тегом (грабля забытого импорта)
    expect(w.find('#card-dns .uihelp').exists()).toBe(true)
    expect(w.find('#card-dns').html()).not.toContain('<uihelp')
    w.unmount()
  })

  it('кнопка дергает POST /dns/dnsmasq с рестором и перечитывает состояние', async () => {
    const stub = apiStub(statePayload, { capable: false })
    vi.stubGlobal('fetch', stub)
    const w = mount(DnsView)
    await waitState(w)

    await w.find('#card-dns .dnsactions .uibtn').trigger('click')
    await vi.waitFor(() => {
      const postCalls = stub.mock.calls.filter((c) => (c[0] as string).endsWith('/dns/dnsmasq'))
      const stateCalls = stub.mock.calls.filter((c) => (c[0] as string).endsWith('/dns/state'))
      expect(postCalls.length).toBe(1)
      expect(stateCalls.length).toBeGreaterThanOrEqual(2)
    })
    w.unmount()
  })

  it('переключатель «Маршрутизация DNS»: PUT /dns/managed с confirm, перечитка state+routing (115-док)', async () => {
    const capture: { put?: unknown } = {}
    const stub = apiStub(statePayload, { capable: false }, capture)
    vi.stubGlobal('fetch', stub)
    const w = mount(DnsView)
    await waitState(w)

    // кнопка переключателя - первая в карточке (kv-строка над статусом)
    await w.find('#card-dns .uibtn').trigger('click')
    await vi.waitFor(() => {
      expect(capture.put).toEqual({ routing: false, confirm: true })
      const managedCalls = stub.mock.calls.filter((c) => (c[0] as string).endsWith('/dns/managed'))
      expect(managedCalls.length).toBeGreaterThanOrEqual(2) // GET при маунте + GET после PUT
    })
    w.unmount()
  })

  it('маршрутизация DNS выключена: баннер, гашение кнопки dnsmasq, редакторы каскада скрыты', async () => {
    const stub = apiStub(statePayload, cascadePayload)
    const rawFetch = stub.getMockImplementation()!
    stub.mockImplementation(async (url: string, opts?: RequestInit) => {
      if (url.endsWith('/dns/managed')) {
        return new Response(JSON.stringify({ routing: false, remap53: true, platform: 'openwrt' }), { status: 200 })
      }
      return rawFetch(url, opts)
    })
    vi.stubGlobal('fetch', stub)
    const w = mount(DnsView)
    await waitState(w)

    const text = w.find('#card-dns').text()
    expect(text).toContain('отвечает DNS роутера')
    expect(text).toContain('На DNS-запросы устройств отвечает')
    // кнопка направления dnsmasq скрыта в режиме «не лезть»
    expect(w.find('#card-dns .dnsactions').text()).not.toContain('Направить DNS через MT')
    expect(w.find('#card-dns .dnsactions').text()).not.toContain('Вернуть на прямые DNS')
    // редактор «Резервных серверов» скрыт (кнопки редактирования нет)
    expect(w.find('#card-dns').text()).not.toContain('Редактировать список')
    w.unmount()
  })

  it('строгий режим помечен как SPOF, не в MT - кнопка направления', async () => {
    const strict: DnsState = {
      platform: 'openwrt',
      dnsmasq: { servers: [], inMT: false, noresolv: true, cacheSize: 0, strict: true },
      mt: { upstream: '127.0.0.1:53', remap53: false },
    }
    vi.stubGlobal('fetch', apiStub(strict, { capable: false }))
    const w = mount(DnsView)
    await waitState(w)

    const text = w.find('#card-dns').text()
    expect(text).toContain('строгий режим (SPOF)')
    expect(text).toContain('напрямую (серверы провайдера)')
    expect(w.find('#card-dns .dnsactions .uibtn').text()).toContain('Направить DNS через MT')
    w.unmount()
  })

  it('много своих серверов: чип компактный (счётчик), полный список - по клику [?]', async () => {
    // слово владельца: чип с десятками серверов разросся и вылез за карточку
    const many: DnsState = {
      platform: 'openwrt',
      dnsmasq: { servers: ['127.0.0.1#5054', '10.14.103.1', '8.8.4.4'], inMT: false, noresolv: false, cacheSize: 1500, strict: false },
      mt: { upstream: '127.0.0.1:53', remap53: true },
    }
    vi.stubGlobal('fetch', apiStub(many, { capable: false }))
    const w = mount(DnsView)
    await waitState(w)

    const text = w.find('#card-dns').text()
    expect(text).toContain('свои серверы: 3')
    expect(text).not.toContain('10.14.103.1') // список не растёт в чипе
    // [?] рядом с чипом (сосед-бейдж): в поповере весь список
    const mine = w.findAll('#card-dns .uihelp-wrap').find(
      (x) => (x.element.previousElementSibling as HTMLElement | null)?.classList.contains('uibadge'),
    )
    expect(mine).toBeTruthy()
    await mine!.find('button.uihelp').trigger('click')
    await nextTick()
    const pop = w.find('.uihelp-pop')
    expect(pop.exists()).toBe(true)
    expect(pop.text()).toContain('Свои серверы dnsmasq')
    expect(pop.text()).toContain('· 10.14.103.1')
    expect(pop.text()).toContain('· 8.8.4.4')
    w.unmount()
  })

  it('платформа без DNS-менеджера - честная заглушка', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => new Response(JSON.stringify({ error: 'платформа пока без DNS-менеджера (срез OpenWrt)' }), { status: 501 })))
    const w = mount(DnsView)
    await vi.waitFor(() => expect(w.find('#card-dns').text()).toContain('пока реализовано для OpenWrt'))
    w.unmount()
  })
})

describe('DnsView - резервные серверы MT (форк rev8+)', () => {
  it('живой стейт: «работает сейчас»/«не работает», автопроверка; дубль из конфига скрыт', async () => {
    vi.stubGlobal('fetch', apiStub(statePayload, cascadePayload))
    const w = mount(DnsView)
    // (не по заголовку секции - он же в UiHelp-текстах; ждём кнопку данных)
    await vi.waitFor(() => expect(w.find('#card-dns').text()).toContain('Редактировать список'))

    const text = w.find('#card-dns').text()
    expect(text).toContain('8.8.8.8:53')
    expect(text).toContain('77.88.8.8:53')
    expect(text).toContain('работает сейчас')
    expect(text).toContain('не работает')
    expect(text).toContain('отключение при 3 сбоях подряд, восстановление после 2 успешных проверок')
    // при живом списке строка серверов из config.yaml скрыта (дубль)
    expect(text).not.toContain('8.8.8.8:53 → 77.88.8.8:53 (первый - главный)')
    // причина нерабочего - в tooltip бейджа адреса
    const badges = w.findAll('#card-dns .uibadge')
    const dead = badges.find((b) => b.text() === '77.88.8.8:53')
    expect(dead?.attributes('title')).toContain('подмена: канонических адресов нет')
    w.unmount()
  })

  // маркер самолечения (dnsheal.go): авто-запись помечена «страховая»,
  // чужие - нет; схемная запись маркером не покрывается
  it('страховая метка только у записи из auto (хост без порта), tls:// не метится', async () => {
    const payload: DnsUpstreamsRes = {
      ...cascadePayload,
      auto: ['8.8.8.8'],
      state: {
        ...cascadePayload.state!,
        upstreams: [
          ...cascadePayload.state!.upstreams,
          { address: 'tls://dns.comss.one:853', alive: false, active: false, fails: 2, oks: 0, lastSwap: '0001-01-01T00:00:00Z' },
        ],
      },
    }
    vi.stubGlobal('fetch', apiStub(statePayload, payload))
    const w = mount(DnsView)
    await vi.waitFor(() => expect(w.find('#card-dns').text()).toContain('Редактировать список'))
    const badges = w.findAll('#card-dns .uibadge')
    expect(badges.filter((b) => b.text() === 'страховая').length).toBe(1)
    w.unmount()
  })

  it('знак вопроса [?] у «Резервных серверов» открывает подсказку с подробностями', async () => {
    vi.stubGlobal('fetch', apiStub(statePayload, cascadePayload))
    const w = mount(DnsView)
    await vi.waitFor(() => expect(w.find('#card-dns .subhead .uihelp').exists()).toBe(true))
    expect(w.find('#card-dns .uihelp-pop').exists()).toBe(false)
    await w.find('#card-dns .subhead .uihelp').trigger('click')
    expect(w.find('#card-dns .uihelp-pop').exists()).toBe(true)
    expect(w.find('#card-dns .uihelp-pop').text()).toContain('deb.torproject.org')
    await w.find('#card-dns .subhead .uihelp').trigger('click')
    expect(w.find('#card-dns .uihelp-pop').exists()).toBe(false)
    w.unmount()
  })

  it('MT без rev8 - список из config.yaml и честный хинт вместо списка', async () => {
    vi.stubGlobal('fetch', apiStub(statePayload, { capable: false }))
    const w = mount(DnsView)
    await vi.waitFor(() => expect(w.find('#card-dns').text()).toContain('требуют MagiTrickle 0.8.2-rev8+'))

    const text = w.find('#card-dns').text()
    expect(text).toContain('8.8.8.8:53 → 77.88.8.8:53 (первый - главный)')
    expect(text).not.toContain('Редактировать список')
    w.unmount()
  })

  it('редактор: удалить/добавить/поднять, PUT с новым порядком, перечитка', async () => {
    const capture: { put?: unknown } = {}
    vi.stubGlobal('fetch', apiStub(statePayload, cascadePayload, capture))
    const w = mount(DnsView)
    const btn = (label: string) => w.findAll('#card-dns .uibtn').find((b) => b.text().includes(label))

    await vi.waitFor(() => expect(btn('Редактировать список')).toBeTruthy())
    await btn('Редактировать список')!.trigger('click')
    await vi.waitFor(() => expect(w.findAll('#card-dns .editrow').length).toBe(2))

    // UiInput разрешён (GOTCHAS: забытый импорт тихо рендерит кастом-элемент)
    expect(w.find('#card-dns').html()).not.toContain('<uiinput')

    // удалить первый (8.8.8.8), добавить 1.1.1.1, поднять его наверх
    const rows = () => w.findAll('#card-dns .editrow')
    await rows()[0].findAll('.uibtn')[2].trigger('click') // ✕
    await vi.waitFor(() => expect(rows().length).toBe(1))
    await w.find('#card-dns input').setValue('1.1.1.1')
    await btn('Добавить')!.trigger('click')
    await vi.waitFor(() => expect(rows().length).toBe(2))
    await rows()[1].findAll('.uibtn')[0].trigger('click') // ↑ второй строки
    expect(rows()[0].text()).toContain('1.1.1.1')

    await btn('Сохранить')!.trigger('click')
    await vi.waitFor(() => {
      expect(capture.put).toEqual({ upstreams: ['1.1.1.1', '77.88.8.8:53'], confirm: false })
    })
    await vi.waitFor(() => expect(w.find('#card-dns').text()).toContain('Редактировать список'))
    w.unmount()
  })

  // петлезащита (openwrt, dnsmasq.inMT): адрес dnsmasq в списке -
  // подсветка «петля?» и PUT с подтверждением (предупреждение, слово
  // владельца 2026-10-18)
  it('петлезащита: 127.0.0.1:53 в списке подсвечен, PUT уходит с confirm:true', async () => {
    const capture: { put?: unknown } = {}
    vi.stubGlobal('fetch', apiStub(statePayload, cascadePayload, capture))
    const w = mount(DnsView)
    const btn = (label: string) => w.findAll('#card-dns .uibtn').find((b) => b.text().includes(label))

    await vi.waitFor(() => expect(btn('Редактировать список')).toBeTruthy())
    await btn('Редактировать список')!.trigger('click')
    await vi.waitFor(() => expect(w.findAll('#card-dns .editrow').length).toBe(2))

    await w.find('#card-dns input').setValue('127.0.0.1:53')
    await btn('Добавить')!.trigger('click')
    await vi.waitFor(() => expect(w.findAll('#card-dns .editrow').length).toBe(3))

    // строка подсвечена честным «риск петли»
    const rows = () => w.findAll('#card-dns .editrow')
    expect(rows()[2].text()).toContain('риск петли')
    // кнопка сохранения доступна, но рядом предупреждение
    await vi.waitFor(() => expect(w.find('#card-dns').text()).toContain('спросит подтверждение'))

    await btn('Сохранить')!.trigger('click')
    await vi.waitFor(() => {
      expect(capture.put).toEqual({ upstreams: ['8.8.8.8:53', '77.88.8.8:53', '127.0.0.1:53'], confirm: true })
    })
    w.unmount()
  })
})

describe('DnsView - политика автопроверки (форк rev14, 82-док)', () => {
  const rev14 = { ...cascadePayload, healthCapable: true } as DnsUpstreamsRes;

  it('rev14: свитч и поля предзаполнены из health (10s->10, 5m0s->300), правка -> health-only PUT без upstreams', async () => {
    const capture: { put?: unknown } = {};
    vi.stubGlobal('fetch', apiStub(statePayload, rev14, capture));
    const w = mount(DnsView);
    await vi.waitFor(() => expect(w.find('#card-dns').text()).toContain('Автопроверка серверов'));

    // UiSwitch разрешён компонентом (грабля забытого импорта)
    expect(w.find('#card-dns .uiswitch').exists()).toBe(true);
    expect(w.find('#card-dns').html()).not.toContain('<uiswitch');

    const nums = w.findAll('#card-dns input[type="number"]');
    expect(nums.length).toBe(5);
    expect((nums[0].element as HTMLInputElement).value).toBe('10');
    expect((nums[1].element as HTMLInputElement).value).toBe('2');
    expect((nums[2].element as HTMLInputElement).value).toBe('3');
    expect((nums[3].element as HTMLInputElement).value).toBe('2');
    expect((nums[4].element as HTMLInputElement).value).toBe('300');

    const save = w.findAll('#card-dns .uibtn').find((b) => b.text() === 'сохранить')!;
    expect(save.attributes('disabled')).toBeDefined(); // без правок недоступна

    await nums[0].setValue('30');
    await nextTick();
    expect(save.attributes('disabled')).toBeUndefined();
    await save.trigger('click');
    await vi.waitFor(() => {
      expect(capture.put).toEqual({
        health: { enabled: true, intervalSec: 30, timeoutSec: 2, failCycles: 3, restoreCycles: 2, restoreGapSec: 300 },
      });
    });
    w.unmount();
  });

  it('выключение свитча и возврат паузы 0 уходят одним PUT (enabled=false доезжает)', async () => {
    const capture: { put?: unknown } = {};
    vi.stubGlobal('fetch', apiStub(statePayload, rev14, capture));
    const w = mount(DnsView);
    await vi.waitFor(() => expect(w.find('#card-dns').text()).toContain('Автопроверка серверов'));

    // правки при включённом свитче (после выключения поля disabled -
    // jsdom не доставляет input по задизейбленному инпуту)
    const nums = w.findAll('#card-dns input[type="number"]');
    await nums[4].setValue('0');
    await nextTick();
    await w.find('#card-dns .uiswitch input').setValue(false);
    await nextTick();
    const save = w.findAll('#card-dns .uibtn').find((b) => b.text() === 'сохранить')!;
    expect(save.attributes('disabled')).toBeUndefined();
    await save.trigger('click');
    await vi.waitFor(() => {
      expect(capture.put).toEqual({
        health: { enabled: false, intervalSec: 10, timeoutSec: 2, failCycles: 3, restoreCycles: 2, restoreGapSec: 0 },
      });
    });
    w.unmount();
  });

  it('невалидное значение (интервал 4) - кнопка заблокирована, PUT не уходит', async () => {
    const capture: { put?: unknown } = {};
    vi.stubGlobal('fetch', apiStub(statePayload, rev14, capture));
    const w = mount(DnsView);
    await vi.waitFor(() => expect(w.find('#card-dns').text()).toContain('Автопроверка серверов'));

    const nums = w.findAll('#card-dns input[type="number"]');
    await nums[0].setValue('4');
    await nextTick();
    const save = w.findAll('#card-dns .uibtn').find((b) => b.text() === 'сохранить')!;
    expect(save.attributes('disabled')).toBeDefined();
    await save.trigger('click');
    await nextTick();
    expect(capture.put).toBeUndefined();
    w.unmount();
  });

  it('rev13 (без healthCapable): настроек нет, список работает как раньше', async () => {
    vi.stubGlobal('fetch', apiStub(statePayload, cascadePayload));
    const w = mount(DnsView);
    await vi.waitFor(() => expect(w.find('#card-dns').text()).toContain('Редактировать список'));
    expect(w.find('#card-dns').text()).not.toContain('Автопроверка серверов');
    expect(w.findAll('#card-dns input[type="number"]').length).toBe(0);
    w.unmount();
  });
});

describe('DnsView - правила автопереключения L1-L5', () => {
  const policyPayload: DnsPolicyRes = {
    capable: true,
    dohCapable: true,
    policy: { enabled: true, primary: ['8.8.8.8'], tunnel: 'proton', fallback: ['1.1.1.1:5353'], yandex: true, provider: false },
    composed: ['8.8.8.8:53', '1.1.1.1:5353', '77.88.8.8:53'],
    active: ['8.8.8.8:53', '1.1.1.1:5353', '77.88.8.8:53'],
    tunnelGroup: { id: '597de595', interface: 'proton' },
  };

  function policyStub(capture?: { put?: unknown; probe?: boolean }) {
    return vi.fn(async (url: string, opts?: RequestInit) => {
      if (url.endsWith('/dns/policy/probe')) {
        if (capture) capture.probe = true;
        return new Response(JSON.stringify({ results: [
          { level: 'L2 туннель proton: 8.8.8.8:53', kind: 'udp', server: '8.8.8.8:53', verdict: 'clean', canonical: 5, total: 5, ms: 265 },
          { level: 'L4 Яндекс', kind: 'udp', server: '77.88.8.8:53', verdict: 'clean', canonical: 5, total: 5, ms: 22 },
        ] }), { status: 200 });
      }
      if (url.endsWith('/dns/policy')) {
        if ((opts?.method ?? 'GET') === 'PUT') {
          if (capture) capture.put = JSON.parse(String(opts?.body));
          return new Response(JSON.stringify({ ok: true }), { status: 200 });
        }
        return new Response(JSON.stringify(policyPayload), { status: 200 });
      }
      if (url.endsWith('/dns/upstreams')) {
        if ((opts?.method ?? 'GET') === 'PUT') return new Response(JSON.stringify({ ok: true }), { status: 200 });
        return new Response(JSON.stringify(cascadePayload), { status: 200 });
      }
      if (url.endsWith('/dns/state')) {
        return new Response(JSON.stringify(statePayload), { status: 200 });
      }
      if (url.endsWith('/status')) {
        return new Response(JSON.stringify({ pools: [{ name: 'proton' }, { name: 'warp' }] }), { status: 200 });
      }
      return new Response(JSON.stringify({}), { status: 200 });
    });
  }

  it('карточка: сохранённые правила в полях, цепочка/активно/туннель видны', async () => {
    useStatus().state.data = {
      version: 'v', platform: 'openwrt', backendName: 'openwrt', authEnabled: false,
      nativeAWG3: false, mtSources: true,
      pools: [{ name: 'proton' }, { name: 'warp' }] as Status['pools'],
    } as Status;
    vi.stubGlobal('fetch', policyStub());
    const w = mount(DnsView);
    await vi.waitFor(() => expect(w.find('#card-dns-policy').text()).toContain('настроен через proton'));
    const text = w.find('#card-dns-policy').text();
    expect(text).toContain('Автопереключение включено');
    expect(text).toContain('8.8.8.8:53 → 1.1.1.1:5353 → 77.88.8.8:53');
    expect(text).toContain('Активно сейчас');
    // селект туннеля резолвит текущее значение из пулов /status
    expect(text).toContain('proton');
    w.unmount();
  });

  it('Сохранить и применить: confirm -> PUT /dns/policy с собранным телом', async () => {
    const capture: { put?: unknown; probe?: boolean } = {};
    vi.stubGlobal('fetch', policyStub(capture));
    const w = mount(DnsView);
    // (селектор по карточке политики: у диалога зонных DNS в футере такая
    // же кнопка - общий поиск по кнопкам ловит её раньше данных)
    const btn = (label: string) => w.findAll('#card-dns-policy button').find((b) => b.text().includes(label));
    await vi.waitFor(() => expect(btn('Сохранить и применить')).toBeTruthy());

    // без правок кнопка недоступна (слово владельца 2026-10-18)
    const saveBtn = w.findAll('#card-dns-policy button').find((b) => b.text().includes('Сохранить и применить'))!;
    expect(saveBtn.attributes('disabled')).toBeDefined();

    const areas = w.findAll('#card-dns-policy textarea');
    expect(areas.length).toBe(2);
    await areas[1].setValue('9.9.9.9\n149.112.112.112');
    await nextTick();
    // правка есть - кнопка доступна
    expect(saveBtn.attributes('disabled')).toBeUndefined();
    await btn('Сохранить и применить')!.trigger('click');
    await vi.waitFor(() => {
      expect(capture.put).toEqual({
        enabled: true,
        primary: ['8.8.8.8'],
        tunnel: 'proton',
        fallback: ['9.9.9.9', '149.112.112.112'],
        yandex: true,
        provider: false,
        confirm: false,
      });
    });
    w.unmount();
  });

  it('Проверить все уровни: POST probe -> строки с вердиктами', async () => {
    const capture: { put?: unknown; probe?: boolean } = {};
    vi.stubGlobal('fetch', policyStub(capture));
    const w = mount(DnsView);
    const btn = (label: string) => w.findAll('button').find((b) => b.text().includes(label));
    await vi.waitFor(() => expect(btn('Проверить все уровни')).toBeTruthy());
    await btn('Проверить все уровни')!.trigger('click');
    await vi.waitFor(() => expect(capture.probe).toBe(true));
    await vi.waitFor(() => expect(w.find('#card-dns-policy').text()).toContain('L2 туннель proton: 8.8.8.8:53'));
    expect(w.find('#card-dns-policy .uibadge.v-ok').exists()).toBe(true);
    w.unmount();
  });

  it('MT rev11+: пресеты DoH/DoT дописывают адрес в основные (без дубля)', async () => {
    const capture: { put?: unknown } = {};
    vi.stubGlobal('fetch', policyStub(capture));
    const w = mount(DnsView);
    const btn = (label: string) => w.findAll('button').find((b) => b.text() === label);
    await vi.waitFor(() => expect(btn('Google DoT')).toBeTruthy());

    await btn('Google DoT')!.trigger('click');
    await btn('Google DoT')!.trigger('click'); // дубль не размножается
    await btn('Cloudflare DoH')!.trigger('click');
    await nextTick();
    const areas = w.findAll('#card-dns-policy textarea');
    const primaryEl = areas[0].element as HTMLTextAreaElement;
    expect(primaryEl.value).toContain('tls://8.8.8.8');
    expect(primaryEl.value).toContain('https://1.1.1.1/dns-query');
    expect(primaryEl.value.match(/tls:\/\/8\.8\.8\.8/g)).toHaveLength(1);

    await w.findAll('button').find((b) => b.text().includes('Сохранить и применить'))!.trigger('click');
    await vi.waitFor(() => {
      expect(capture.put).toMatchObject({ primary: ['8.8.8.8', 'tls://8.8.8.8', 'https://1.1.1.1/dns-query'] });
    });
    w.unmount();
  });

  it('MT rev10-: пресетов DoH/DoT нет', async () => {
    const noDoh = { ...policyPayload, dohCapable: false };
    vi.stubGlobal('fetch', vi.fn(async (url: string) => {
      if (url.endsWith('/dns/policy')) return new Response(JSON.stringify(noDoh), { status: 200 });
      if (url.endsWith('/dns/state')) return new Response(JSON.stringify(statePayload), { status: 200 });
      if (url.endsWith('/dns/upstreams')) return new Response(JSON.stringify(cascadePayload), { status: 200 });
      if (url.endsWith('/status')) return new Response(JSON.stringify({ pools: [{ name: 'proton' }] }), { status: 200 });
      return new Response(JSON.stringify({}), { status: 200 });
    }));
    const w = mount(DnsView);
    await vi.waitFor(() => expect(w.find('#card-dns-policy').text()).toContain('настроен через proton'));
    expect(w.findAll('button').some((b) => b.text() === 'Google DoT')).toBe(false);
    w.unmount();
  });

  it('MT без rev8 - честный хинт вместо формы', async () => {
    vi.stubGlobal('fetch', vi.fn(async (url: string) => {
      if (url.endsWith('/dns/policy')) {
        return new Response(JSON.stringify({ capable: false, policy: { enabled: false } }), { status: 200 });
      }
      if (url.endsWith('/dns/state')) {
        return new Response(JSON.stringify(statePayload), { status: 200 });
      }
      if (url.endsWith('/dns/upstreams')) {
        return new Response(JSON.stringify({ capable: false }), { status: 200 });
      }
      return new Response(JSON.stringify({}), { status: 200 });
    }));
    const w = mount(DnsView);
    await vi.waitFor(() => expect(w.find('#card-dns-policy').text()).toContain('нужен MagiTrickle 0.8.2-rev8+'));
    expect(w.find('#card-dns-policy textarea').exists()).toBe(false);
    w.unmount();
  });
});

describe('DnsView - зонные DNS (форк rev13)', () => {
  const zonesPayload = {
    capable: true,
    zones: [
      { id: 'z1', zone: 'corp.example.com', upstreams: ['10.8.0.1:53', '10.8.0.2:53'], pool: 'proton', enable: true },
      { id: 'z2', zone: 'lab.corp.example.com', upstreams: ['tls://10.8.1.1:853'], enable: false },
      { id: 'z3', zone: 'old.example.net', upstreams: ['192.0.2.53:53'], fallbackOpen: true, enable: true },
    ],
    live: {
      available: true,
      zones: [
        { zone: 'corp.example.com', fallback: false, upstreams: [
          { address: '10.8.0.1:53', alive: true, active: true, fails: 0, oks: 9, lastSwap: '0001-01-01T00:00:00Z' },
          { address: '10.8.0.2:53', alive: false, active: false, fails: 3, oks: 0, lastSwap: '2026-10-20T10:00:00Z', reason: 'dial: i/o timeout' },
        ] },
      ],
    },
  };

  function zonesStub(capture?: { put?: unknown; probe?: string[] }) {
    return vi.fn(async (url: string, opts?: RequestInit) => {
      if (url.endsWith('/dns/zones') && (opts?.method ?? 'GET') === 'PUT') {
        if (capture) capture.put = JSON.parse(String(opts?.body));
        const sent = JSON.parse(String(opts?.body));
        return new Response(JSON.stringify({ ok: true, zones: sent.zones, warnings: [] }), { status: 200 });
      }
      if (url.endsWith('/dns/zones')) {
        return new Response(JSON.stringify(zonesPayload), { status: 200 });
      }
      if (url.includes('/dns/zones/') && url.endsWith('/probe')) {
        if (capture) capture.probe = (capture.probe || []).concat(url);
        return new Response(JSON.stringify({ results: [
          { level: 'зона corp.example.com: 10.8.0.1:53', kind: 'udp', server: '10.8.0.1:53', verdict: 'clean', canonical: 5, total: 5, ms: 34 },
        ] }), { status: 200 });
      }
      if (url.endsWith('/dns/state')) {
        return new Response(JSON.stringify(statePayload), { status: 200 });
      }
      if (url.endsWith('/dns/upstreams')) {
        return new Response(JSON.stringify({ capable: false }), { status: 200 });
      }
      if (url.endsWith('/dns/policy')) {
        return new Response(JSON.stringify({ capable: false, policy: { enabled: false } }), { status: 200 });
      }
      if (url.endsWith('/status')) {
        return new Response(JSON.stringify({ pools: [{ name: 'proton' }, { name: 'warp' }] }), { status: 200 });
      }
      if (url.endsWith('/mt/interfaces')) {
        return new Response(JSON.stringify({ interfaces: [
          { device: 'proton', title: 'пул proton' },   // дублирует пул
          { device: 'tun1', title: 'warp' },            // движковый пул - дублирует
          { device: 'work', title: '' },                // device = имя пула
          { device: 'wg9', title: 'ручной WG' },        // уникальный - остаётся
        ] }), { status: 200 });
      }
      return new Response(JSON.stringify({}), { status: 200 });
    });
  }

  it('карточка: зоны с бейджами пути/выключена/fallback, живые серверы зоны', async () => {
    useStatus().state.data = {
      version: 'v', platform: 'openwrt', backendName: 'openwrt', authEnabled: false,
      nativeAWG3: false, mtSources: true,
      pools: [{ name: 'proton' }, { name: 'warp' }] as Status['pools'],
    } as Status;
    vi.stubGlobal('fetch', zonesStub());
    const w = mount(DnsView);
    await vi.waitFor(() => expect(w.find('#card-dns-zones').text()).toContain('corp.example.com'));
    const text = w.find('#card-dns-zones').text();
    expect(text).toContain('lab.corp.example.com');
    expect(text).toContain('выключена');
    expect(text).toContain('через proton');
    expect(text).toContain('fallback');
    expect(text).toContain('10.8.0.1:53');
    expect(text).toContain('жив: 10.8.0.1:53');
    expect(text).toContain('мёртв: 10.8.0.2:53');
    // мёртвый - с причиной в tooltip
    const dead = w.findAll('#card-dns-zones .uibadge').find((b) => b.text().includes('мёртв: 10.8.0.2:53'));
    expect(dead?.attributes('title')).toContain('dial: i/o timeout');
    expect(w.find('#card-dns-zones').html()).not.toContain('<uibadge');
    w.unmount();
  });

  it('Шрёдингер: мёртвый по health-воркеру + чистая проба - пояснение, адрес без дубля', async () => {
    useStatus().state.data = {
      version: 'v', platform: 'openwrt', backendName: 'openwrt', authEnabled: false,
      nativeAWG3: false, mtSources: true,
      pools: [{ name: 'proton' }] as Status['pools'],
    } as Status;
    vi.stubGlobal('fetch', zonesStub());
    const w = mount(DnsView);
    await vi.waitFor(() => expect(w.find('#card-dns-zones').text()).toContain('мёртв: 10.8.0.2:53'));
    const zbox = w.findAll('.zonebox')[0];
    // живой статус есть - голый список адресов спрятан, адрес живёт только
    // в бейдже (жалоба: адрес светился трижды)
    expect((zbox.text().match(/10\.8\.0\.1:53/g) || []).length).toBe(1);
    // расхождения с пробой ещё нет - пояснения нет
    expect(zbox.text()).not.toContain('health-воркер MT ещё считает');
    // проба зоны: clean - появляется пояснение Шрёдингера
    const probeBtn = zbox.findAll('button').find((b) => b.attributes('title') === 'проверить зону');
    await probeBtn!.trigger('click');
    await vi.waitFor(() => expect(zbox.text()).toContain('Проба через путь клиентов проходит'));
    // tooltip мёртвого сервера объясняет, что пользоваться можно
    const dead = zbox.findAll('.uibadge').find((b) => b.text().includes('мёртв: 10.8.0.2:53'));
    expect(dead?.attributes('title')).toContain('health-воркер догонит');
    w.unmount();
  });

  it('rev12 - честный хинт вместо карточки, кнопки нет', async () => {
    vi.stubGlobal('fetch', vi.fn(async (url: string) => {
      if (url.endsWith('/dns/zones')) {
        return new Response(JSON.stringify({ capable: false, zones: [] }), { status: 200 });
      }
      if (url.endsWith('/dns/state')) return new Response(JSON.stringify(statePayload), { status: 200 });
      return new Response(JSON.stringify({}), { status: 200 });
    }));
    const w = mount(DnsView);
    await vi.waitFor(() => expect(w.find('#card-dns-zones').text()).toContain('нужен MagiTrickle 0.8.2-rev13+'));
    expect(w.findAll('#card-dns-zones button').some((b) => b.text().includes('зона'))).toBe(false);
    w.unmount();
  });

  it('«+ зона»: диалог -> сохранение -> PUT со всей таблицей (новая запись в конце)', async () => {
    const capture: { put?: unknown; probe?: string[] } = {};
    useStatus().state.data = {
      version: 'v', platform: 'openwrt', backendName: 'openwrt', authEnabled: false,
      nativeAWG3: false, mtSources: true,
      pools: [{ name: 'proton' }] as Status['pools'],
    } as Status;
    vi.stubGlobal('fetch', zonesStub(capture));
    const w = mount(DnsView);
    const btn = (label: string) => w.findAll('#card-dns-zones button').find((b) => b.text().includes(label));
    await vi.waitFor(() => expect(btn('+ зона')).toBeTruthy());
    await btn('+ зона')!.trigger('click');

    const dlg = w.find('dialog');
    expect(dlg.exists()).toBe(true);
    const inputs = dlg.findAll('input');
    await inputs[0].setValue('new.corp.example.com.'); // хвостовая точка срежется
    const areas = dlg.findAll('textarea');
    await areas[0].setValue('10.9.0.1');
    await dlg.findAll('button').find((b) => b.text().includes('Сохранить и применить'))!.trigger('click');
    await vi.waitFor(() => {
      const put = capture.put as { zones: { zone: string; upstreams: string[]; enable: boolean }[] } | undefined;
      expect(put?.zones).toHaveLength(4);
      expect(put?.zones[3]).toMatchObject({ zone: 'new.corp.example.com', upstreams: ['10.9.0.1'], enable: true });
    });
    w.unmount();
  });

  it('строки зон: чекер вкл/выкл + иконки (стрелка/карандаш/корзина), «Проверить» у выключенной недоступна', async () => {
    const capture: { put?: unknown; probe?: string[] } = {};
    vi.stubGlobal('fetch', zonesStub(capture));
    const w = mount(DnsView);
    const probe = () => w.findAll('#card-dns-zones button[title="проверить зону"]');
    await vi.waitFor(() => expect(probe().length).toBe(3));
    // UiIcon разрешён компонентом, не кастом-тегом (грабля забытого импорта)
    expect(w.find('#card-dns-zones .uiicon').exists()).toBe(true);
    expect(w.find('#card-dns-zones').html()).not.toContain('<uiicon');
    // чекер на каждой строке (z1/z3 включены, z2 выключена)
    const switches = w.findAll('#card-dns-zones .zonebox .uiswitch input');
    expect(switches.length).toBe(3);
    expect((switches[0].element as HTMLInputElement).checked).toBe(true);
    expect((switches[1].element as HTMLInputElement).checked).toBe(false);
    // «Проверить»: включённой зоне доступна, выключенной - нет
    expect(probe()[0].attributes('disabled')).toBeUndefined();
    expect(probe()[1].attributes('disabled')).toBeDefined();

    await probe()[0].trigger('click');
    await vi.waitFor(() => expect(w.find('#card-dns-zones').text()).toContain('зона corp.example.com: 10.8.0.1:53'));
    expect((capture.probe || []).some((u) => u.includes('/dns/zones/z1/probe'))).toBe(true);
    w.unmount();
  });

  it('дедуп пути: интерфейс, чьё устройство/подпись - имя пула, не дублируется (скрин друга)', async () => {
    useStatus().state.data = {
      version: 'v', platform: 'openwrt', backendName: 'openwrt', authEnabled: false,
      nativeAWG3: false, mtSources: true,
      pools: [{ name: 'proton' }, { name: 'warp' }, { name: 'work' }] as Status['pools'],
    } as Status;
    vi.stubGlobal('fetch', zonesStub());
    const w = mount(DnsView);
    const btn = (label: string) => w.findAll('#card-dns-zones button').find((b) => b.text().includes(label));
    await vi.waitFor(() => expect(btn('+ зона')).toBeTruthy());
    await btn('+ зона')!.trigger('click');
    await nextTick();
    const dlg = w.find('dialog');
    // открываем селект ОДНИМ кликом (клик внутри waitFor тогглит open/close)
    const trigger = dlg.findAll('button').find((b) => b.text().includes('напрямую'));
    await trigger!.trigger('click');
    // готовые интерфейсы грузятся запросом при открытии диалога - на медленном
    // раннере CI их ещё нет сразу (гонка воркфлоу v0.7.6, 83-док)
    await vi.waitFor(() => expect(dlg.text()).toContain('wg9 - ручной WG'));
    const snap = dlg.text();
    // пулы по одному разу
    expect(snap.match(/proton/g)?.length).toBe(1);
    expect(snap.match(/warp/g)?.length).toBe(1);
    // iface-дубли пула выброшены (proton-девайс, tun1+warp, work-девайс)
    expect(snap).not.toContain('iface:proton');
    expect(snap).not.toContain('tun1');
    // уникальный готовый интерфейс остался
    expect(snap).toContain('wg9 - ручной WG');
    w.unmount();
  });
});

describe('DnsView - keenetic (71-док)', () => {
  const keenState: DnsState = {
    platform: 'keenetic',
    dnsmasq: { servers: [], inMT: false, noresolv: false, strict: false },
    mt: { upstream: '8.8.8.8:53', upstreams: ['8.8.8.8:53'], remap53: true },
  };

  it('перехват DNS вместо dnsmasq-разреза, без кнопок переключения, MT-часть на месте', async () => {
    vi.stubGlobal('fetch', vi.fn(async (url: string) => {
      if (url.endsWith('/dns/state')) {
        return new Response(JSON.stringify(keenState), { status: 200 });
      }
      if (url.endsWith('/dns/upstreams')) {
        return new Response(JSON.stringify(cascadePayload), { status: 200 });
      }
      if (url.endsWith('/dns/policy')) {
        return new Response(JSON.stringify({ capable: true, policy: { enabled: false } }), { status: 200 });
      }
      if (url.endsWith('/status')) {
        return new Response(JSON.stringify({ pools: [] }), { status: 200 });
      }
      return new Response(JSON.stringify({}), { status: 200 });
    }));
    const w = mount(DnsView);
    await vi.waitFor(() => expect(w.find('#card-dns').text()).toContain('Перехват DNS'));
    const card = w.find('#card-dns');
    // keenetic-разрез: нет dnsmasq-строк и кнопок переключения
    expect(card.text()).not.toContain('Служба DNS');
    expect(card.text()).not.toContain('Кэш адресов');
    expect(card.text()).not.toContain('Направить DNS через MT');
    expect(card.text()).not.toContain('Надёжность');
    expect(card.text()).toContain('Собственные серверы Keenetic панель не меняет');
    // [?] у перехвата, MT-часть переиспользована
    expect(card.html()).not.toContain('<uihelp');
    expect(card.text()).toContain('Резервные серверы');
    w.unmount();
  });
});

describe('DnsView - keenetic: собственные серверы (71-док §4.1)', () => {
  const ownPayload: KeeneticOwn = {
    doh: [{ uri: 'https://dns.google/dns-query', format: 'dnsm' }],
    dot: [{ address: '1.1.1.1' }],
    udp: [
      { interface: 'ISP', servers: ['8.8.8.8'] },
      { interface: 'Wireguard5', servers: ['8.8.8.8', '8.8.4.4'] },
    ],
  };

  function stubOwn(withOwn: boolean): void {
    vi.stubGlobal('fetch', vi.fn(async (url: string) => {
      if (url.endsWith('/dns/state')) {
        return new Response(JSON.stringify({
          platform: 'keenetic',
          dnsmasq: { servers: [], inMT: false, noresolv: false, strict: false },
          mt: { upstream: '8.8.8.8:53', remap53: true },
        }), { status: 200 });
      }
      if (url.endsWith('/dns/keenetic/own')) {
        return new Response(JSON.stringify(withOwn ? ownPayload : { doh: [], dot: [], udp: [] }), { status: 200 });
      }
      if (url.endsWith('/dns/upstreams')) {
        return new Response(JSON.stringify({ capable: false }), { status: 200 });
      }
      if (url.endsWith('/dns/policy')) {
        return new Response(JSON.stringify({ capable: false, policy: { enabled: false } }), { status: 200 });
      }
      if (url.includes('/dns/probe?')) {
        return new Response(JSON.stringify({ results: [
          { level: url, kind: 'udp', server: 'x', verdict: 'clean', canonical: 5, total: 5, ms: 10 },
        ] }), { status: 200 });
      }
      return new Response(JSON.stringify({}), { status: 200 });
    }));
  }

  it('список своих серверов с разбивкой по типам, проба даёт вердикты', async () => {
    stubOwn(true);
    const w = mount(DnsView);
    await vi.waitFor(() => expect(w.find('#card-dns').text()).toContain('Собственные серверы Keenetic'));
    const card = w.find('#card-dns');
    expect(card.text()).toContain('https://dns.google/dns-query');
    expect(card.text()).toContain('формат dnsm');
    expect(card.text()).toContain('1.1.1.1:853');
    expect(card.text()).toContain('подключение Wireguard5');
    expect(card.text()).not.toContain('записей не найдено');

    await card.findAll('.uibtn').find((b) => b.text() === 'Проверить')!.trigger('click');
    await vi.waitFor(() => expect(card.text()).toContain('работает'));
    w.unmount();
  });

  it('пустые типы - честные «записей не найдено»', async () => {
    stubOwn(false);
    const w = mount(DnsView);
    await vi.waitFor(() => expect(w.find('#card-dns').text()).toContain('записей не найдено'));
    const card = w.find('#card-dns').text();
    expect(card).toContain('DoH');
    expect(card).toContain('DoT');
    expect(card).toContain('Простые (UDP)');
    w.unmount();
  });
});

describe('DnsView - keenetic: совет «Усилить DNS» (71-док §3.2)', () => {
  it('с DoH/DoT - подтверждение основы, простой UDP только с оговоркой (дизайн-слово владельца)', async () => {
    vi.stubGlobal('fetch', vi.fn(async (url: string) => {
      if (url.endsWith('/dns/state')) {
        return new Response(JSON.stringify({
          platform: 'keenetic',
          dnsmasq: { servers: [], inMT: false, noresolv: false, strict: false },
          mt: { upstream: '8.8.8.8:53', remap53: true },
        }), { status: 200 });
      }
      if (url.endsWith('/dns/keenetic/own')) {
        return new Response(JSON.stringify({
          doh: [{ uri: 'https://dns.google/dns-query', format: 'dnsm' }],
          dot: [{ address: '1.1.1.1' }],
          udp: [{ interface: 'ISP', servers: ['8.8.8.8'] }],
        }), { status: 200 });
      }
      if (url.endsWith('/dns/upstreams') || url.endsWith('/dns/policy')) {
        return new Response(JSON.stringify({ capable: false, policy: { enabled: false } }), { status: 200 });
      }
      return new Response(JSON.stringify({}), { status: 200 });
    }));
    const w = mount(DnsView);
    await vi.waitFor(() => expect(w.find('#card-dns-advice').exists()).toBe(true));
    const advice = w.find('#card-dns-advice').text();
    expect(advice).toContain('Шифрованный DNS (DoH/DoT) настроен');
    expect(advice).not.toContain('запасным'); // вредный совет убран (слово владельца)
    expect(advice).toContain('держите их, только если уверены');
    expect(advice).toContain('зависит от настроек ТСПУ'); // честная оговорка про антиподмену
    // ссылка на антиподмену zator - живая
    const z = w.find('#card-dns-advice a[href*="github.com/AloofLibra/zator"]');
    expect(z.exists()).toBe(true);
    expect(z.text()).toContain('zator');
    w.unmount();
  });

  it('только простые UDP - warn «добавьте DoH или DoT»', async () => {
    vi.stubGlobal('fetch', vi.fn(async (url: string) => {
      if (url.endsWith('/dns/state')) {
        return new Response(JSON.stringify({
          platform: 'keenetic',
          dnsmasq: { servers: [], inMT: false, noresolv: false, strict: false },
          mt: { upstream: '8.8.8.8:53', remap53: true },
        }), { status: 200 });
      }
      if (url.endsWith('/dns/keenetic/own')) {
        return new Response(JSON.stringify({ doh: [], dot: [], udp: [{ interface: 'ISP', servers: ['8.8.8.8'] }] }), { status: 200 });
      }
      if (url.endsWith('/dns/upstreams') || url.endsWith('/dns/policy')) {
        return new Response(JSON.stringify({ capable: false, policy: { enabled: false } }), { status: 200 });
      }
      return new Response(JSON.stringify({}), { status: 200 });
    }));
    const w = mount(DnsView);
    await vi.waitFor(() => expect(w.find('#card-dns-advice').exists()).toBe(true));
    const advice = w.find('#card-dns-advice').text();
    // шифрованных нет - «основа» не показывается, но UDP-оговорки есть
    expect(advice).not.toContain('Шифрованный DNS (DoH/DoT) настроен');
    expect(advice).toContain('Простые UDP отвечают быстрее, но не защищены');
    expect(advice).toContain('держите их, только если уверены');
    const z = w.find('#card-dns-advice a[href*="github.com/AloofLibra/zator"]');
    expect(z.exists()).toBe(true);
    w.unmount();
  });
});

describe('DnsView - keenetic: честные формулировки DNS-механизма (98-док)', () => {
  function stub98(own: { doh: unknown[]; dot: unknown[]; udp: unknown[] }): void {
    vi.stubGlobal('fetch', vi.fn(async (url: string) => {
      if (url.endsWith('/dns/state')) {
        return new Response(JSON.stringify({
          platform: 'keenetic',
          dnsmasq: { servers: [], inMT: false, noresolv: false, strict: false },
          mt: { upstream: '8.8.8.8:53', remap53: true },
        }), { status: 200 });
      }
      if (url.endsWith('/dns/keenetic/own')) {
        return new Response(JSON.stringify(own), { status: 200 });
      }
      if (url.endsWith('/dns/upstreams') || url.endsWith('/dns/policy')) {
        return new Response(JSON.stringify({ capable: false, policy: { enabled: false } }), { status: 200 });
      }
      return new Response(JSON.stringify({}), { status: 200 });
    }));
  }

  it('серверов нет: warn-баннер «не осталось ни одного DNS-сервера» + хинт про роутер', async () => {
    // кейс пользователя: ndm без единого апстрима - локалка жива (MT),
    // а сам роутер оглох; панель обязана это честно показать
    stub98({ doh: [], dot: [], udp: [] });
    const w = mount(DnsView);
    await vi.waitFor(() => expect(w.find('#card-dns').text()).toContain('записей не найдено'));

    const hint = w.find('#card-dns').text();
    expect(hint).toContain('Без хотя бы одного сервера');
    expect(hint).toContain('hostname-эндпоинты пулов');

    const banner = w.find('#card-dns .uibanner.k-warn');
    expect(banner.exists()).toBe(true);
    expect(banner.text()).toContain('не осталось ни одного DNS-сервера');
    expect(banner.text()).toContain('например WARP');

    // совета-карточки при нуле серверов нет (она про имеющиеся записи)
    expect(w.find('#card-dns-advice').exists()).toBe(false);
    w.unmount();
  });

  it('серверы есть: баннера нет, совет объясняет зоны ответственности', async () => {
    stub98({ doh: [{ uri: 'https://dns.google/dns-query', format: 'dnsm' }], dot: [], udp: [] });
    const w = mount(DnsView);
    await vi.waitFor(() => expect(w.find('#card-dns-advice').exists()).toBe(true));

    expect(w.find('#card-dns .uibanner.k-warn').exists()).toBe(false);
    const advice = w.find('#card-dns-advice').text();
    expect(advice).toContain('Эти записи обслуживает сам роутер');
    expect(advice).toContain('Домашние устройства их не видят');
    w.unmount();
  });
});

describe('DnsView - keenetic: DNS самого роутера (98-док)', () => {
  type KeenDNSState = { mode: string; spare?: string; iface?: string; applied?: string; live: boolean; intercept?: boolean };

  function stubRouterDNS(state: KeenDNSState | null, capture?: { put?: unknown }) {
    vi.stubGlobal('fetch', vi.fn(async (url: string, opts?: RequestInit) => {
      if (url.endsWith('/dns/keenetic/dns')) {
        if ((opts?.method ?? 'GET') === 'PUT') {
          if (capture) capture.put = JSON.parse(String(opts?.body));
          const sent = JSON.parse(String(opts?.body));
          if (sent.intercept !== undefined) {
            return new Response(JSON.stringify({
              ok: true,
              state: { ...state, intercept: !!sent.intercept },
            }), { status: 200 });
          }
          const applied = sent.mode === 'off' ? '' : sent.mode === 'mt' ? '127.0.0.1 3553' : `8.8.8.8 "" on ISP`;
          return new Response(JSON.stringify({
            ok: true,
            state: { mode: sent.mode, spare: sent.spare, iface: sent.iface, applied: applied || undefined, live: applied !== '', intercept: state?.intercept ?? false },
          }), { status: 200 });
        }
        if (state === null) {
          return new Response(JSON.stringify({ error: 'режим есть только на Keenetic' }), { status: 501 });
        }
        return new Response(JSON.stringify(state), { status: 200 });
      }
      if (url.endsWith('/dns/state')) {
        return new Response(JSON.stringify({
          platform: 'keenetic',
          dnsmasq: { servers: [], inMT: false, noresolv: false, strict: false },
          mt: { upstream: '8.8.8.8:53', remap53: true },
        }), { status: 200 });
      }
      if (url.endsWith('/dns/keenetic/own')) {
        return new Response(JSON.stringify({ doh: [{ uri: 'https://dns.google/dns-query', format: 'dnsm' }], dot: [], udp: [] }), { status: 200 });
      }
      if (url.endsWith('/dns/upstreams') || url.endsWith('/dns/policy')) {
        return new Response(JSON.stringify({ capable: false, policy: { enabled: false } }), { status: 200 });
      }
      return new Response(JSON.stringify({}), { status: 200 });
    }));
  }

  it('не-Кинетик (501) - карточки нет', async () => {
    stubRouterDNS(null);
    const w = mount(DnsView);
    await vi.waitFor(() => expect(w.find('#card-dns').text()).toContain('Перехват DNS'));
    await vi.waitFor(() => expect(w.find('#card-dns').text()).toContain('Собственные серверы Keenetic'));
    expect(w.find('#card-dns-router').exists()).toBe(false);
    w.unmount();
  });

  it('режимы записи в ndm выведены: селекта нет, остался только перехват + подсказка про легаси', async () => {
    stubRouterDNS({ mode: '', live: false });
    const w = mount(DnsView);
    await vi.waitFor(() => expect(w.find('#card-dns-router').exists()).toBe(true));
    const card = w.find('#card-dns-router');
    expect(card.text()).toContain('DNS самого роутера');
    // селекта режима и кнопки Применить больше нет
    expect(card.findAll('.psel-btn').length).toBe(0);
    expect(card.findAll('button').find((b) => b.text() === 'Применить')).toBeUndefined();
    // подсказка объясняет, почему режимы сняты и что будет с легаси
    expect(card.text()).toContain('выведены из панели');
    expect(card.text()).toContain('легаси-запись снимется автоматически');
    w.unmount();
  });

  it('легаси-запись в стейте: панель не рендерит applied-строку (снятие делает сервер при открытии)', async () => {
    stubRouterDNS({ mode: 'spare', spare: '8.8.8.8', iface: 'ISP', applied: '8.8.8.8 "" on ISP', live: true });
    const w = mount(DnsView);
    await vi.waitFor(() => expect(w.find('#card-dns-router').exists()).toBe(true));
    const card = w.find('#card-dns-router');
    expect(card.text()).not.toContain('ip name-server 8.8.8.8 "" on ISP');
    expect(card.findAll('button').find((b) => b.text() === 'Убрать запись')).toBeUndefined();
    w.unmount();
  });
});

describe('DnsView - keenetic: перехват ndm (98-док, находка пользователя 31.10)', () => {
  function stubIntercept(state: { mode: string; intercept: boolean }, capture?: { put?: unknown }): void {
    vi.stubGlobal('fetch', vi.fn(async (url: string, opts?: RequestInit) => {
      if (url.endsWith('/dns/keenetic/dns')) {
        if ((opts?.method ?? 'GET') === 'PUT') {
          if (capture) capture.put = JSON.parse(String(opts?.body));
          const sent = JSON.parse(String(opts?.body));
          const next = { mode: sent.mode ?? state.mode, intercept: sent.intercept !== undefined ? !!sent.intercept : state.intercept };
          return new Response(JSON.stringify({ ok: true, state: next }), { status: 200 });
        }
        return new Response(JSON.stringify(state), { status: 200 });
      }
      if (url.endsWith('/dns/state')) {
        return new Response(JSON.stringify({
          platform: 'keenetic',
          dnsmasq: { servers: [], inMT: false, noresolv: false, strict: false },
          mt: { upstream: '8.8.8.8:53', remap53: true },
        }), { status: 200 });
      }
      if (url.endsWith('/dns/keenetic/own')) {
        return new Response(JSON.stringify({ doh: [], dot: [], udp: [] }), { status: 200 });
      }
      if (url.endsWith('/dns/upstreams') || url.endsWith('/dns/policy')) {
        return new Response(JSON.stringify({ capable: false, policy: { enabled: false } }), { status: 200 });
      }
      return new Response(JSON.stringify({}), { status: 200 });
    }));
  }

  it('выключен: бейдж «выключен», кнопка «Включить» уходит с confirm:true', async () => {
    const capture: { put?: unknown } = {};
    stubIntercept({ mode: '', intercept: false }, capture);
    const w = mount(DnsView);
    await vi.waitFor(() => expect(w.find('#card-dns-router').text()).toContain('Перехват DNS прошивки Keenetic'));
    const card = w.find('#card-dns-router');
    expect(card.text()).toContain('выключен');

    const btn = card.findAll('button').find((b) => b.text() === 'Включить')!;
    await btn.trigger('click');
    await vi.waitFor(() => {
      expect(capture.put).toEqual({ intercept: true, confirm: true });
    });
    await vi.waitFor(() => expect(card.text()).toContain('включён'));
    w.unmount();
  });

  it('включён: бейдж ок и кнопка «Выключить»', async () => {
    stubIntercept({ mode: 'spare', intercept: true });
    const w = mount(DnsView);
    await vi.waitFor(() => expect(w.find('#card-dns-router').text()).toContain('включён'));
    const card = w.find('#card-dns-router');
    expect(card.findAll('button').some((b) => b.text() === 'Выключить')).toBe(true);
    w.unmount();
  });
});
