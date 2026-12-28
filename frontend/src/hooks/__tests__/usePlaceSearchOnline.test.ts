import { act, renderHook } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { apiFetch } from '@/lib/auth'
import { PLACE_SEARCH_DEBOUNCE_MS, dedupeOnlineResults, usePlaceSearch } from '@/hooks/usePlaceSearch'

vi.mock('@/lib/auth', () => ({
  apiFetch: vi.fn(),
}))

const mockedApiFetch = vi.mocked(apiFetch)

type Pending = { url: string; signal?: AbortSignal; resolve: (body: unknown) => void }

/** A fetch whose JSON response the test releases explicitly. */
function deferredFetch({ respondsAfterAbort = false } = {}): Pending[] {
  const pending: Pending[] = []
  mockedApiFetch.mockImplementation(
    (url: string, init?: RequestInit) =>
      new Promise<Response>((resolve, reject) => {
        if (!respondsAfterAbort) {
          init?.signal?.addEventListener('abort', () => reject(new DOMException('Aborted', 'AbortError')))
        }
        pending.push({
          url,
          signal: init?.signal ?? undefined,
          resolve: body =>
            resolve(
              new Response(JSON.stringify(body), { status: 200, headers: { 'Content-Type': 'application/json' } }),
            ),
        })
      }),
  )
  return pending
}

async function flush() {
  await act(async () => {
    for (let i = 0; i < 5; i++) await Promise.resolve()
  })
}

async function advance(ms: number) {
  await act(async () => {
    vi.advanceTimersByTime(ms)
  })
}

const street = (name: string, municipality: string, source = 'local') => ({
  name,
  type: 'street',
  lat: 1,
  lng: 2,
  source,
  area: { municipality },
})

function localBody(online: { enabled: boolean; suggested: boolean }, results: unknown[] = [], extra = {}) {
  return { results, online, address_detected: false, ...extra }
}

describe('usePlaceSearch online', () => {
  beforeEach(() => {
    vi.useFakeTimers()
  })

  afterEach(() => {
    vi.useRealTimers()
    vi.clearAllMocks()
  })

  it('U2: searches online only when chosen, once, keeps local results and drops duplicates', async () => {
    const pending = deferredFetch()
    const { result } = renderHook(() => usePlaceSearch({ getReference: () => ({ lat: 47.1, lng: 10.2 }), lang: 'de' }))
    act(() => result.current.changeQuery('Example Street 4'))
    await advance(PLACE_SEARCH_DEBOUNCE_MS)
    expect(pending).toHaveLength(1)
    expect(pending[0].url).toContain('type=all')
    expect(pending[0].url).toContain('lat=47.1')
    expect(pending[0].url).toContain('lang=de')
    pending[0].resolve(localBody({ enabled: true, suggested: true }, [street('Example Street', 'Exampletown')]))
    await flush()
    expect(result.current.results).toHaveLength(1)

    // Nothing goes online by itself, even when the server suggests it.
    await advance(10_000)
    expect(pending).toHaveLength(1)
    expect(result.current.endState).toEqual({ kind: 'searchOnline' })

    act(() => result.current.searchOnline())
    await flush()
    expect(pending).toHaveLength(2)
    expect(pending[1].url).toContain('type=external')
    expect(pending[1].url).toContain('sources=external')
    expect(pending[1].url).toContain('lat=47.1')
    expect(result.current.isOnlineLoading).toBe(true)
    expect(result.current.endState).toEqual({ kind: 'onlineLoading' })
    expect(result.current.results).toHaveLength(1)
    // Choosing it again while it runs sends no second request.
    act(() => result.current.searchOnline())
    await flush()
    expect(pending).toHaveLength(2)

    pending[1].resolve({
      external_status: 'available',
      results: [
        street('Example Street', 'Exampletown', 'external'),
        { name: 'Example Street 4', type: 'address', lat: 1, lng: 2, source: 'external' },
      ],
    })
    await flush()
    expect(result.current.onlineResults.map(r => r.name)).toEqual(['Example Street 4'])
    expect(result.current.items).toHaveLength(2)
    expect(result.current.endState).toBeNull()
    expect(result.current.isOnlineLoading).toBe(false)
    act(() => result.current.searchOnline())
    await flush()
    expect(pending).toHaveLength(2)
  })

  it('U3: offers "search online" as a selectable row when enabled', async () => {
    const pending = deferredFetch()
    const { result } = renderHook(() => usePlaceSearch())
    act(() => result.current.changeQuery('Exampletown'))
    await advance(PLACE_SEARCH_DEBOUNCE_MS)
    pending[0].resolve(localBody({ enabled: true, suggested: false }, [street('Exampletown Road', 'Exampletown')]))
    await flush()
    expect(pending).toHaveLength(1)
    expect(result.current.endState).toEqual({ kind: 'searchOnline' })
    expect(result.current.items.map(i => i.kind)).toEqual(['result', 'searchOnline'])

    act(() => result.current.moveActive(1))
    act(() => result.current.moveActive(1))
    expect(result.current.activeIndex).toBe(1)
    act(() => result.current.searchOnline())
    await flush()
    expect(pending).toHaveLength(2)
    expect(pending[1].url).toContain('type=external')
  })

  it('U5: a new input aborts both requests and shows no old results', async () => {
    const pending = deferredFetch()
    const { result } = renderHook(() => usePlaceSearch())
    act(() => result.current.changeQuery('Alpha 4'))
    await advance(PLACE_SEARCH_DEBOUNCE_MS)
    pending[0].resolve(localBody({ enabled: true, suggested: true }, [street('Alpha', 'Exampletown')]))
    await flush()
    act(() => result.current.searchOnline())
    await flush()
    expect(pending).toHaveLength(2)
    expect(result.current.isOnlineLoading).toBe(true)

    act(() => result.current.changeQuery('Beta'))
    expect(pending[0].signal?.aborted).toBe(true)
    expect(pending[1].signal?.aborted).toBe(true)
    await flush()
    expect(result.current.results).toEqual([])
    expect(result.current.onlineResults).toEqual([])
    expect(result.current.isOnlineLoading).toBe(false)
    expect(result.current.isLoading).toBe(true)
    expect(result.current.endState).toBeNull()
  })

  it('replaces an in-flight online search with a single coordinate result', async () => {
    const pending = deferredFetch({ respondsAfterAbort: true })
    const { result } = renderHook(() => usePlaceSearch({ coordinates: true }))

    act(() => result.current.changeQuery('Exampletown 12'))
    await advance(PLACE_SEARCH_DEBOUNCE_MS)
    pending[0].resolve(localBody({ enabled: true, suggested: true }))
    await flush()
    expect(result.current.endState).toEqual({ kind: 'searchOnline' })
    act(() => result.current.searchOnline())
    expect(result.current.isOnlineLoading).toBe(true)

    act(() => result.current.changeQuery('12, -45'))
    expect(mockedApiFetch.mock.calls[1][1]?.signal?.aborted).toBe(true)
    pending[1].resolve({ external_status: 'available', results: [street('Late', 'Exampletown')] })
    await flush()
    act(() => result.current.searchOnline())
    await advance(PLACE_SEARCH_DEBOUNCE_MS)
    expect(mockedApiFetch).toHaveBeenCalledTimes(2)
    expect(result.current.onlineResults).toEqual([])
    expect(result.current.isOnlineLoading).toBe(false)
    expect(result.current.endState).toBeNull()
    expect(result.current.items).toHaveLength(1)
    expect(result.current.coordinateResult).toMatchObject({ lat: 12, lng: -45 })
  })

  it('U6: reports nothing new, the limit, an unreachable service and nothing found', async () => {
    const cases: Array<[unknown, unknown]> = [
      [
        { external_status: 'available', results: [street('Alpha', 'Exampletown', 'external')] },
        { kind: 'onlineNothingNew' },
      ],
      [
        { external_status: 'rate_limited', results: [], rate_limit: { reset_at: '2026-01-01T12:30:00Z' } },
        { kind: 'rateLimited', resetAt: new Date('2026-01-01T12:30:00Z') },
      ],
      [{ external_status: 'unreachable', results: [] }, { kind: 'unreachable' }],
    ]
    for (const [online, want] of cases) {
      const pending = deferredFetch()
      const { result, unmount } = renderHook(() => usePlaceSearch())
      act(() => result.current.changeQuery('Alpha 4'))
      await advance(PLACE_SEARCH_DEBOUNCE_MS)
      pending[0].resolve(localBody({ enabled: true, suggested: true }, [street('Alpha', 'Exampletown')]))
      await flush()
      act(() => result.current.searchOnline())
      await flush()
      pending[1].resolve(online)
      await flush()
      expect(result.current.endState).toEqual(want)
      unmount()
    }

    const pending = deferredFetch()
    const { result } = renderHook(() => usePlaceSearch())
    act(() => result.current.changeQuery('Nowhere'))
    await advance(PLACE_SEARCH_DEBOUNCE_MS)
    pending[0].resolve(localBody({ enabled: false, suggested: false }))
    await flush()
    expect(result.current.endState).toEqual({ kind: 'nothingFound' })
    expect(result.current.isOpen).toBe(true)

    act(() => result.current.changeQuery('Example Street 4'))
    await advance(PLACE_SEARCH_DEBOUNCE_MS)
    pending[1].resolve(localBody({ enabled: false, suggested: false }, [], { address_detected: true }))
    await flush()
    expect(result.current.endState).toEqual({ kind: 'addressHint' })
  })
})

describe('usePlaceSearch online edge cases', () => {
  beforeEach(() => {
    vi.useFakeTimers()
  })

  afterEach(() => {
    vi.useRealTimers()
    vi.clearAllMocks()
  })

  async function localDone(
    pending: Pending[],
    result: { current: ReturnType<typeof usePlaceSearch> },
    suggested: boolean,
  ) {
    act(() => result.current.changeQuery('Alpha 4'))
    await advance(PLACE_SEARCH_DEBOUNCE_MS)
    pending[0].resolve(localBody({ enabled: true, suggested }, [street('Alpha', 'Exampletown')]))
    await flush()
  }

  it('resets the selection when the "search online" row gives way to the online state', async () => {
    const pending = deferredFetch()
    const { result } = renderHook(() => usePlaceSearch())
    await localDone(pending, result, false)
    act(() => result.current.moveActive(-1))
    expect(result.current.items[result.current.activeIndex]?.kind).toBe('searchOnline')
    act(() => result.current.searchOnline())
    await flush()
    expect(result.current.activeIndex).toBe(-1)
    pending[1].resolve({ external_status: 'available', results: [street('Alpha', 'Othertown', 'external')] })
    await flush()
    expect(result.current.activeIndex).toBe(-1)
    expect(result.current.items).toHaveLength(2)
  })

  it('sends nothing online without a choice and sends nothing for the online search turned off', async () => {
    const pending = deferredFetch()
    const { result } = renderHook(() => usePlaceSearch())
    await localDone(pending, result, true)
    act(() => result.current.setOpen(false))
    act(() => result.current.setOpen(true))
    await advance(10_000)
    expect(pending).toHaveLength(1)
    expect(result.current.endState).toEqual({ kind: 'searchOnline' })

    act(() => result.current.changeQuery('Beta 4'))
    await advance(PLACE_SEARCH_DEBOUNCE_MS)
    pending[1].resolve(localBody({ enabled: false, suggested: true }, [], { address_detected: true }))
    await flush()
    act(() => result.current.searchOnline())
    await flush()
    expect(pending).toHaveLength(2)
    expect(result.current.endState).toEqual({ kind: 'addressHint' })
  })

  it('treats an online search turned off meanwhile as off', async () => {
    const pending = deferredFetch()
    const { result } = renderHook(() => usePlaceSearch())
    act(() => result.current.changeQuery('Alpha 4'))
    await advance(PLACE_SEARCH_DEBOUNCE_MS)
    pending[0].resolve(localBody({ enabled: true, suggested: true }, [], { address_detected: true }))
    await flush()
    act(() => result.current.searchOnline())
    await flush()
    pending[1].resolve({ external_status: 'disabled', results: [] })
    await flush()
    expect(result.current.endState).toEqual({ kind: 'addressHint' })
  })
})

describe('dedupeOnlineResults', () => {
  it('drops an online result of the same kind, name and municipality', () => {
    const local = [street('Exämple Street', 'Exampletown'), { name: 'Alpha', type: 'settlement', lat: 0, lng: 0 }]
    const online = [
      street('example street', 'exampletown', 'external'),
      street('Example Street', 'Othertown', 'external'),
      { name: 'Alpha', type: 'place', lat: 0, lng: 0, source: 'external' },
      { name: 'Exämple Street', type: 'address', lat: 0, lng: 0, source: 'external' },
    ]
    expect(dedupeOnlineResults(local, online).map(r => `${r.name}/${r.type}/${r.area?.municipality ?? ''}`)).toEqual([
      'Example Street/street/Othertown',
      'Exämple Street/address/',
    ])
  })
})
