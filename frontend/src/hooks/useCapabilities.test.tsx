import { afterEach, describe, expect, it, vi } from 'vitest'
import { renderHook, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { getCapabilities } from '@/api/routes'
import {
  CAPABILITIES_MAP_REFETCH_MS,
  CAPABILITIES_QUERY_KEY,
  CAPABILITIES_STALE_TIME_MS,
  useCapabilities,
} from './useCapabilities'

vi.mock('@/api/routes', () => ({
  getCapabilities: vi.fn().mockResolvedValue({
    routing: false,
    brouter: false,
    badrouter: false,
    offline_map: true,
    surface_enrichment: false,
    dem_correction: false,
    isochrone: false,
    route_suggestion: false,
    ml_service: false,
    import_path_enabled: false,
  }),
}))

const wrapper = ({ children }: { children: React.ReactNode }) => {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return <QueryClientProvider client={qc}>{children}</QueryClientProvider>
}

describe('useCapabilities', () => {
  it('returns capabilities from the endpoint', async () => {
    const { result } = renderHook(() => useCapabilities(), { wrapper })
    await waitFor(() => expect(result.current.data).toBeTruthy())
    expect(result.current.data?.offline_map).toBe(true)
  })

  it('uses the shared capability query contract', () => {
    expect(CAPABILITIES_QUERY_KEY).toEqual(['capabilities'])
    expect(CAPABILITIES_STALE_TIME_MS).toBe(30_000)
  })

  describe('while a map is open', () => {
    afterEach(() => {
      vi.useRealTimers()
    })

    it('refetches every five minutes, and not without a map', async () => {
      vi.useFakeTimers({ shouldAdvanceTime: true })
      const fetchSpy = vi.mocked(getCapabilities)
      fetchSpy.mockClear()
      const { result, unmount } = renderHook(() => useCapabilities({ whileMapOpen: true }), { wrapper })
      await waitFor(() => expect(result.current.data).toBeTruthy())
      expect(fetchSpy).toHaveBeenCalledTimes(1)
      await vi.advanceTimersByTimeAsync(CAPABILITIES_MAP_REFETCH_MS)
      await waitFor(() => expect(fetchSpy).toHaveBeenCalledTimes(2))
      unmount()

      fetchSpy.mockClear()
      const plain = renderHook(() => useCapabilities(), { wrapper })
      await waitFor(() => expect(plain.result.current.data).toBeTruthy())
      await vi.advanceTimersByTimeAsync(CAPABILITIES_MAP_REFETCH_MS)
      expect(fetchSpy).toHaveBeenCalledTimes(1)
    })
  })
})
