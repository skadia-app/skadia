import { describe, it, expect, beforeEach, vi } from 'vitest'
import { renderHook, waitFor, act } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { ToastProvider, useRoutePlanner, addToastMock, computeInternalRouteMock } from './useRoutePlanner.test-support'
import { makeFakeSuggestion } from '@/test-utils/routeFixtures'

// ── Hook-Integration: loadSuggestion sets routeStats (Quelle 2) ───────────────

// makeFakeSuggestion imported from @/test-utils/routeFixtures (zentrale Factory).

describe('useRoutePlanner routeStats V6-Retrofit', () => {
  let qc: QueryClient

  beforeEach(async () => {
    qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    addToastMock.mockClear()
    localStorage.removeItem('skadia-routing-profile')
    localStorage.removeItem('skadia-routing-profile')

    const { getProfileDefaults, cacheServerDefaults } = await import('@/lib/routingProfiles')
    vi.mocked(getProfileDefaults).mockReturnValue(null)
    vi.mocked(cacheServerDefaults).mockReset()

    const { getProfileDefaults: fetchProfileDefaults } = await import('@/api/routes')
    vi.mocked(fetchProfileDefaults).mockReset()
    vi.mocked(fetchProfileDefaults).mockResolvedValue({
      profile: 'hiking',
      uphill_cost: 7,
    } as any)
    computeInternalRouteMock.mockReset()
  })

  const wrapper = ({ children }: { children: React.ReactNode }) => (
    <ToastProvider>
      <QueryClientProvider client={qc}>{children}</QueryClientProvider>
    </ToastProvider>
  )

  it('routeStats startet als null', () => {
    const { result } = renderHook(() => useRoutePlanner(), { wrapper })
    expect(result.current.routeStats).toBeNull()
  })

  it('Core mit BRouter-only faellt beim frischen Planen auf BRouter zurueck', async () => {
    const { getCapabilities } = await import('@/api/routes')
    vi.mocked(getCapabilities).mockResolvedValueOnce({
      routing: true,
      brouter: true,
      badrouter: false,
      route_suggestion: false,
      features: {
        routing: { configured: true, available: true },
        brouter: { configured: true, available: true },
        badrouter: { configured: false, available: false, reason: 'core_profile' },
        route_suggestion: { configured: false, available: false, reason: 'core_profile' },
      },
    } as any)

    const { result } = renderHook(() => useRoutePlanner(), { wrapper })

    await waitFor(() => {
      expect(result.current.routingEngine).toBe('brouter')
    })
  })

  it('loadSuggestion setzt routeStats mit forest_pct + sac_ranges (Quelle 2)', async () => {
    const { getProfileDefaults } = await import('@/lib/routingProfiles')
    vi.mocked(getProfileDefaults).mockReturnValue({ profile: 'hiking', uphill_cost: 7 } as any)

    const { result } = renderHook(() => useRoutePlanner(), { wrapper })
    await waitFor(() => {
      expect(result.current.profile.status).toBe('ready')
    })

    act(() => {
      result.current.loadSuggestion(
        makeFakeSuggestion({
          forest_pct: 0.42,
          protected_pct: 0.1,
          sac_ranges: { T3: [{ from: 0, to: 3 }] },
          summits_passed: [
            { osm_id: 99, name: 'Gipfel', ele_m: 1800, category: 'summit', lat: 49.0, lng: 12.0, dist_m: 10 },
          ],
        }),
      )
    })

    expect(result.current.routeStats).not.toBeNull()
    expect(result.current.routeStats!.forest_pct).toBe(0.42)
    expect(result.current.routeStats!.protected_pct).toBe(0.1)
    expect(result.current.routeStats!.sac_ranges).toEqual({ T3: [{ from: 0, to: 3 }] })
    expect(result.current.routeStats!.summits_passed).toHaveLength(1)
  })

  it('loadSuggestion uebernimmt Sub-Segmente fuer Wegearten und Oberflaechen', async () => {
    const { getProfileDefaults } = await import('@/lib/routingProfiles')
    vi.mocked(getProfileDefaults).mockReturnValue({ profile: 'hiking', uphill_cost: 7 } as any)

    const { result } = renderHook(() => useRoutePlanner(), { wrapper })
    await waitFor(() => {
      expect(result.current.profile.status).toBe('ready')
    })

    act(() => {
      result.current.loadSuggestion(
        makeFakeSuggestion({
          geojson: {
            type: 'FeatureCollection',
            features: [
              {
                type: 'Feature',
                geometry: {
                  type: 'LineString',
                  coordinates: [
                    [12.0, 49.0, 500],
                    [12.01, 49.01, 510],
                    [12.02, 49.02, 505],
                  ],
                },
                properties: {
                  segments: [
                    {
                      from_idx: 0,
                      to_idx: 2,
                      highway: 'path',
                      surface: 'gravel',
                      sac_scale: 'T2',
                    },
                  ],
                },
              },
            ],
          },
        }),
      )
    })

    expect(result.current.segments).toHaveLength(1)
    expect(result.current.segments[0].sub_segments).toEqual([
      {
        from_idx: 0,
        to_idx: 2,
        highway: 'path',
        surface: 'gravel',
        sac_scale: 'T2',
      },
    ])
  })

  it('routeStats wird null nach recalculateAll (Quelle 4 — reset)', async () => {
    const { getProfileDefaults } = await import('@/lib/routingProfiles')
    vi.mocked(getProfileDefaults).mockReturnValue({ profile: 'hiking', uphill_cost: 7 } as any)

    const { result } = renderHook(() => useRoutePlanner(), { wrapper })
    await waitFor(() => {
      expect(result.current.profile.status).toBe('ready')
    })

    // Set routeStats via loadSuggestion
    act(() => {
      result.current.loadSuggestion(makeFakeSuggestion({ forest_pct: 0.5 }))
    })
    expect(result.current.routeStats).not.toBeNull()

    // recalculateAll ohne Waypoints → Segments werden gecleart, routeStats = null
    await act(async () => {
      if (result.current.profile.status === 'ready') {
        await result.current.profile.recalculate()
      }
    })
    expect(result.current.routeStats).toBeNull()
  })

  it('routeStats wird null nach clear()', async () => {
    const { getProfileDefaults } = await import('@/lib/routingProfiles')
    vi.mocked(getProfileDefaults).mockReturnValue({ profile: 'hiking', uphill_cost: 7 } as any)

    const { result } = renderHook(() => useRoutePlanner(), { wrapper })
    await waitFor(() => {
      expect(result.current.profile.status).toBe('ready')
    })

    act(() => {
      result.current.loadSuggestion(makeFakeSuggestion({ forest_pct: 0.3 }))
    })
    expect(result.current.routeStats).not.toBeNull()

    act(() => {
      result.current.clear()
    })
    expect(result.current.routeStats).toBeNull()
  })

  it('routeStats wird null nach setRoutingEngine (BRouter-Switch, Quelle 4)', async () => {
    const { getProfileDefaults } = await import('@/lib/routingProfiles')
    vi.mocked(getProfileDefaults).mockReturnValue({ profile: 'hiking', uphill_cost: 7 } as any)

    const { result } = renderHook(() => useRoutePlanner(), { wrapper })
    await waitFor(() => {
      expect(result.current.profile.status).toBe('ready')
    })

    act(() => {
      result.current.loadSuggestion(makeFakeSuggestion({ forest_pct: 0.3 }))
    })
    expect(result.current.routeStats).not.toBeNull()

    await act(async () => {
      await result.current.setRoutingEngine('brouter')
    })
    expect(result.current.routeStats).toBeNull()
  })

  it('loadSuggestion markiert die geladene Vorschlagsroute als BadRouter-Geometrie', async () => {
    const { getProfileDefaults } = await import('@/lib/routingProfiles')
    vi.mocked(getProfileDefaults).mockReturnValue({ profile: 'hiking', uphill_cost: 7 } as any)

    const { result } = renderHook(() => useRoutePlanner(), { wrapper })
    await waitFor(() => {
      expect(result.current.profile.status).toBe('ready')
    })

    await act(async () => {
      await result.current.setRoutingEngine('brouter')
    })
    expect(result.current.routingEngine).toBe('brouter')

    act(() => {
      result.current.loadSuggestion(makeFakeSuggestion())
    })

    expect(result.current.routingEngine).toBe('badrouter')
  })
})

// ── Hook-Integration: addWaypoint → computeInternalRoute → routeStats (Quelle 1) ─

describe('useRoutePlanner routeStats Quelle 1 — addWaypoint via computeInternalRoute', () => {
  let qc: QueryClient

  beforeEach(async () => {
    qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    addToastMock.mockClear()
    localStorage.removeItem('skadia-routing-profile')
    computeInternalRouteMock.mockClear()

    const { getProfileDefaults, cacheServerDefaults } = await import('@/lib/routingProfiles')
    // Make profileConfig available immediately so addWaypoint triggers _calculateSegment
    vi.mocked(getProfileDefaults).mockReturnValue({ profile: 'hiking', uphill_cost: 7 } as any)
    vi.mocked(cacheServerDefaults).mockReset()

    const { getProfileDefaults: fetchProfileDefaults } = await import('@/api/routes')
    vi.mocked(fetchProfileDefaults).mockResolvedValue({
      profile: 'hiking',
      uphill_cost: 7,
    } as any)
  })

  const wrapper = ({ children }: { children: React.ReactNode }) => (
    <ToastProvider>
      <QueryClientProvider client={qc}>{children}</QueryClientProvider>
    </ToastProvider>
  )

  it('addWaypoint (2 Waypoints) → computeInternalRoute → routeStats enthält forest_pct + sac_ranges', async () => {
    // Mock computeInternalRoute to return an enriched FeatureCollection
    // with enrichment keys (Quelle 1 path).
    const mockCoords = [
      [12.0, 49.0, 500],
      [12.01, 49.01, 510],
      [12.02, 49.02, 520],
    ]
    computeInternalRouteMock.mockResolvedValue({
      type: 'FeatureCollection',
      features: [
        {
          type: 'Feature',
          geometry: {
            type: 'LineString',
            coordinates: mockCoords,
          },
          properties: {
            distance_m: 3000,
            ascent_m: 80,
            descent_m: 20,
            forest_pct: 0.65,
            protected_pct: 0.15,
            sac_ranges: { T2: [{ from: 0, to: 2 }] },
            summits_passed: null,
            mtb_ranges: null,
            vf_ranges: null,
            vf_unknown_ranges: null,
          },
        },
      ],
    })

    const { result } = renderHook(() => useRoutePlanner(), { wrapper })

    // Wait for profileConfig to be hydrated (Quelle-1 path requires it)
    await waitFor(() => {
      expect(result.current.profile.status).toBe('ready')
    })

    // Add two waypoints — second addWaypoint triggers _calculateSegment
    await act(async () => {
      await result.current.addWaypoint([49.0, 12.0])
    })
    await act(async () => {
      await result.current.addWaypoint([49.02, 12.02])
    })

    // Wait for segment calculation to complete
    await waitFor(() => {
      expect(result.current.isCalculating).toBe(false)
    })

    // Verify Quelle-1 path: computeInternalRoute was called
    expect(computeInternalRouteMock).toHaveBeenCalledOnce()

    // Verify routeStats are populated from computeInternalRoute response
    expect(result.current.routeStats).not.toBeNull()
    expect(result.current.routeStats!.forest_pct).toBe(0.65)
    expect(result.current.routeStats!.protected_pct).toBe(0.15)
    expect(result.current.routeStats!.sac_ranges).not.toBeNull()
    expect(result.current.routeStats!.sac_ranges!['T2']).toEqual([{ from: 0, to: 2 }])
  })
})
