import { act, renderHook } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { apiFetch } from '@/lib/auth'
import { PLACE_SEARCH_DEBOUNCE_MS, usePlaceSearch } from '@/hooks/usePlaceSearch'

vi.mock('@/lib/auth', () => ({
  apiFetch: vi.fn(),
}))

const mockedApiFetch = vi.mocked(apiFetch)

function jsonResponse(names: string[]): Response {
  return new Response(
    JSON.stringify({ results: names.map((name, i) => ({ name, type: 'settlement', lat: i, lng: i })) }),
    { status: 200, headers: { 'Content-Type': 'application/json' } },
  )
}

/** A fetch whose response the test releases explicitly. */
function deferredFetch({ respondsAfterAbort = false } = {}) {
  const pending: Array<{ url: string; signal?: AbortSignal; resolve: (r: Response) => void }> = []
  mockedApiFetch.mockImplementation(
    (url: string, init?: RequestInit) =>
      new Promise<Response>((resolve, reject) => {
        if (!respondsAfterAbort) {
          init?.signal?.addEventListener('abort', () => reject(new DOMException('Aborted', 'AbortError')))
        }
        pending.push({ url, signal: init?.signal ?? undefined, resolve })
      }),
  )
  return pending
}

async function flush() {
  await act(async () => {
    await Promise.resolve()
    await Promise.resolve()
  })
}

describe('usePlaceSearch', () => {
  beforeEach(() => {
    vi.useFakeTimers()
  })

  afterEach(() => {
    vi.useRealTimers()
    vi.clearAllMocks()
  })

  it('hides results of the previous query as soon as the query changes', async () => {
    const pending = deferredFetch()
    const { result } = renderHook(() => usePlaceSearch())

    act(() => result.current.changeQuery('Alpha'))
    await act(async () => {
      vi.advanceTimersByTime(PLACE_SEARCH_DEBOUNCE_MS)
    })
    pending[0].resolve(jsonResponse(['Alpha Town']))
    await flush()
    expect(result.current.results.map(r => r.name)).toEqual(['Alpha Town'])
    expect(result.current.isOpen).toBe(true)

    act(() => result.current.changeQuery('Beta'))
    expect(result.current.results).toEqual([])
    expect(result.current.isOpen).toBe(false)
    // Loading shows during the debounce already, not only once the request runs.
    expect(result.current.isLoading).toBe(true)
  })

  it('ignores a response for a superseded query and keeps loading until the latest one settles', async () => {
    const pending = deferredFetch()
    const { result } = renderHook(() => usePlaceSearch())

    act(() => result.current.changeQuery('Alpha'))
    await act(async () => {
      vi.advanceTimersByTime(PLACE_SEARCH_DEBOUNCE_MS)
    })
    act(() => result.current.changeQuery('Beta'))
    await act(async () => {
      vi.advanceTimersByTime(PLACE_SEARCH_DEBOUNCE_MS)
    })
    expect(pending).toHaveLength(2)
    expect(pending[0].signal?.aborted).toBe(true)

    // The aborted first request settles; the second is still running.
    await flush()
    expect(result.current.isLoading).toBe(true)
    expect(result.current.results).toEqual([])

    pending[1].resolve(jsonResponse(['Beta Village']))
    await flush()
    expect(result.current.isLoading).toBe(false)
    expect(result.current.results.map(r => r.name)).toEqual(['Beta Village'])
  })

  it('does not search below two characters and stops loading', async () => {
    const pending = deferredFetch()
    const { result } = renderHook(() => usePlaceSearch())

    act(() => result.current.changeQuery('Alpha'))
    act(() => result.current.changeQuery(' A '))
    await act(async () => {
      vi.advanceTimersByTime(PLACE_SEARCH_DEBOUNCE_MS * 2)
    })
    expect(pending).toHaveLength(0)
    expect(result.current.isLoading).toBe(false)
    expect(result.current.results).toEqual([])
  })

  it('searches two-letter place names', async () => {
    const pending = deferredFetch()
    const { result } = renderHook(() => usePlaceSearch())

    act(() => result.current.changeQuery('Al'))
    await act(async () => {
      vi.advanceTimersByTime(PLACE_SEARCH_DEBOUNCE_MS)
    })
    expect(pending).toHaveLength(1)
    expect(new URL(pending[0].url, 'http://localhost').searchParams.get('q')).toBe('Al')
    pending[0].resolve(jsonResponse(['Al']))
    await flush()
    expect(result.current.results.map(r => r.name)).toEqual(['Al'])
  })

  it('keeps the chosen name without searching again and clears everything on clear', async () => {
    const pending = deferredFetch()
    const { result } = renderHook(() => usePlaceSearch())

    act(() => result.current.changeQuery('Alpha'))
    await act(async () => {
      vi.advanceTimersByTime(PLACE_SEARCH_DEBOUNCE_MS)
    })
    pending[0].resolve(jsonResponse(['Alpha Town']))
    await flush()

    act(() => result.current.choose(result.current.results[0]))
    expect(result.current.query).toBe('Alpha Town')
    expect(result.current.isOpen).toBe(false)
    await act(async () => {
      vi.advanceTimersByTime(PLACE_SEARCH_DEBOUNCE_MS)
    })
    expect(pending).toHaveLength(1)

    act(() => result.current.clear())
    expect(result.current.query).toBe('')
    expect(result.current.results).toEqual([])
    expect(result.current.isLoading).toBe(false)
  })

  it('aborts a running request on unmount', async () => {
    const pending = deferredFetch()
    const { result, unmount } = renderHook(() => usePlaceSearch())

    act(() => result.current.changeQuery('Alpha'))
    await act(async () => {
      vi.advanceTimersByTime(PLACE_SEARCH_DEBOUNCE_MS)
    })
    unmount()
    expect(pending[0].signal?.aborted).toBe(true)
  })

  it('moves the keyboard selection through the results and wraps around', async () => {
    const pending = deferredFetch()
    const { result } = renderHook(() => usePlaceSearch())

    act(() => result.current.changeQuery('Alpha'))
    await act(async () => {
      vi.advanceTimersByTime(PLACE_SEARCH_DEBOUNCE_MS)
    })
    pending[0].resolve(jsonResponse(['A', 'B']))
    await flush()

    expect(result.current.activeIndex).toBe(-1)
    act(() => result.current.moveActive(1))
    act(() => result.current.moveActive(1))
    expect(result.current.activeIndex).toBe(1)
    act(() => result.current.moveActive(1))
    expect(result.current.activeIndex).toBe(0)
    act(() => result.current.moveActive(-1))
    expect(result.current.activeIndex).toBe(1)
  })
})

describe('usePlaceSearch input handling', () => {
  beforeEach(() => {
    vi.useFakeTimers()
  })

  afterEach(() => {
    vi.useRealTimers()
    vi.clearAllMocks()
  })

  it('sends the trimmed query', async () => {
    const pending = deferredFetch()
    const { result } = renderHook(() => usePlaceSearch())

    act(() => result.current.changeQuery('  Alpha  '))
    await act(async () => {
      vi.advanceTimersByTime(PLACE_SEARCH_DEBOUNCE_MS)
    })
    expect(pending[0].url).toContain('q=Alpha&')
  })

  it('dismiss cancels a pending search so no list opens later', async () => {
    const pending = deferredFetch()
    const { result } = renderHook(() => usePlaceSearch())

    act(() => result.current.changeQuery('Alpha'))
    act(() => result.current.dismiss())
    await act(async () => {
      vi.advanceTimersByTime(PLACE_SEARCH_DEBOUNCE_MS)
    })
    expect(pending).toHaveLength(0)
    expect(result.current.isLoading).toBe(false)

    act(() => result.current.changeQuery('Alpha'))
    await act(async () => {
      vi.advanceTimersByTime(PLACE_SEARCH_DEBOUNCE_MS)
    })
    act(() => result.current.dismiss())
    expect(pending[0].signal?.aborted).toBe(true)
    await flush()
    expect(result.current.isOpen).toBe(false)
    expect(result.current.isLoading).toBe(false)
  })

  it('aborts a running place search on a coordinate fragment and ignores its late response', async () => {
    const pending = deferredFetch({ respondsAfterAbort: true })
    const { result } = renderHook(() => usePlaceSearch({ coordinates: true }))

    act(() => result.current.changeQuery('Alpha'))
    await act(async () => {
      vi.advanceTimersByTime(PLACE_SEARCH_DEBOUNCE_MS)
    })
    act(() => result.current.changeQuery('12.345678'))
    expect(mockedApiFetch.mock.calls[0][1]?.signal?.aborted).toBe(true)
    await act(async () => {
      vi.advanceTimersByTime(PLACE_SEARCH_DEBOUNCE_MS)
    })
    expect(mockedApiFetch).toHaveBeenCalledTimes(1)
    expect(result.current.endState).toBeNull()
    act(() => result.current.confirmCoordinateError())
    expect(result.current.endState).toEqual({ kind: 'coordinateFormat' })

    act(() => result.current.changeQuery('12.345678, -45.678901'))
    pending[0].resolve(jsonResponse(['Alpha Town']))
    await flush()
    expect(result.current.items).toEqual([
      {
        kind: 'result',
        result: { type: 'coordinate', name: '12.345678, -45.678901', lat: 12.345678, lng: -45.678901 },
      },
    ])
    expect(result.current.endState).toBeNull()
    expect(result.current.isLoading).toBe(false)
  })

  it('still sends postcodes with coordinate search enabled', async () => {
    const pending = deferredFetch()
    const { result } = renderHook(() => usePlaceSearch({ coordinates: true }))
    act(() => result.current.changeQuery(' 12345 '))
    await act(async () => {
      vi.advanceTimersByTime(PLACE_SEARCH_DEBOUNCE_MS)
    })
    expect(pending).toHaveLength(1)
    expect(pending[0].url).toContain('q=12345&')
    expect(pending[0].url).toContain('sources=local')
  })
})
