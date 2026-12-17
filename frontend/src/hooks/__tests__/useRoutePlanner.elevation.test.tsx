import { describe, it, expect, beforeEach, vi } from 'vitest'
import { renderHook, waitFor, act } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import {
  ToastProvider,
  useRoutePlanner,
  clearMigrationCache,
  getElevationAtVerticesChunkedMock,
  addToastMock,
  computeInternalRouteMock,
  makeProfileSeg,
  makeTestRoute,
} from './useRoutePlanner.test-support'
import type { RouteSegment, PlannedRoute, RouteWaypoint, ElevationPoint } from '@/api/routes'

describe('useRoutePlanner elevation fallback during route changes', () => {
  let qc: QueryClient

  beforeEach(async () => {
    qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    addToastMock.mockClear()
    localStorage.removeItem('skadia-routing-profile')
    sessionStorage.removeItem('skadia.lazy_fill_notice_shown')
    computeInternalRouteMock.mockReset()
    clearMigrationCache()
    getElevationAtVerticesChunkedMock.mockResolvedValue([])

    const { getProfileDefaults, cacheServerDefaults } = await import('@/lib/routingProfiles')
    vi.mocked(getProfileDefaults).mockReturnValue(null)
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

  it('ignores a late elevation query for a previously loaded route', async () => {
    const { getElevationProfile } = await import('@/api/routes')
    const query = vi.mocked(getElevationProfile)
    query.mockClear()
    let finishFirst!: () => void
    const first = new Promise<{ profile: ElevationPoint[] }>(resolve => {
      finishFirst = () => resolve({ profile: [{ fraction: 0, elevation: 999 }] })
    })
    query.mockReturnValueOnce(first).mockResolvedValueOnce({
      profile: [
        { fraction: 0, elevation: 100 },
        { fraction: 1, elevation: 120 },
      ],
    })
    const route = (id: string) => makeTestRoute({ id, segments: [makeProfileSeg('wp1', 'wp2', 200)] })
    const { result } = renderHook(() => useRoutePlanner(), { wrapper })

    act(() => result.current.loadRoute(route('r1')))
    await waitFor(() => expect(query).toHaveBeenCalledTimes(1))
    act(() => result.current.loadRoute(route('r2')))
    await waitFor(() => expect(query).toHaveBeenCalledTimes(2))
    const expected = [
      { dist_m: 0, ele_m: 100 },
      { dist_m: 200, ele_m: 120 },
    ]
    await waitFor(() => expect(result.current.elevationProfile).toEqual(expected))

    await act(async () => {
      finishFirst()
      await first
    })
    await waitFor(() => expect(qc.isFetching()).toBe(0))
    expect(result.current.editingRouteId).toBe('r2')
    expect(result.current.elevationProfile).toEqual(expected)
    expect(result.current.lazyFillPendingSave).toBe(false)
  })
})

// ── Lazy-fill geometry-inclusive distance axis ────────────────────────────
//
// Legacy elevation profiles use the whole geometry, including approaches,
// rather than the approach-exclusive distance axis emitted by retrackUnified.
// The fallback is best-effort when per-segment profile_dist_m is unavailable.
// This test preserves that distinction so distance-axis changes are explicit.

describe('useRoutePlanner lazy-fill distance axis', () => {
  let qc: QueryClient

  beforeEach(async () => {
    qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    addToastMock.mockClear()
    localStorage.removeItem('skadia-routing-profile')
    sessionStorage.removeItem('skadia.lazy_fill_notice_shown')
    computeInternalRouteMock.mockReset()

    const { getProfileDefaults, cacheServerDefaults } = await import('@/lib/routingProfiles')
    vi.mocked(getProfileDefaults).mockReturnValue(null)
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

  it('TestLazyFill_DistanceAxis_GeometryInclusive_KnownDriftFromBackend', async () => {
    // Legacy route migration fills per-segment profiles from coordinate elevations.
    // buildCombinedProfileFromSegments then produces the effective profile.
    //
    // For a route with a 2-segment geometry:
    //   Segment 1: coords [11.0,47.0,500], [11.05,47.05,510], [11.1,47.1,520] (3 pts)
    //   Segment 2: coords [11.1,47.1,520], [11.15,47.15,530]                  (2 pts)
    //
    // After migration: seg1 gets elevation_profile with 3 points (dist_m from Z),
    //   seg2 gets elevation_profile with 2 points.
    // buildCombinedProfileFromSegments: junction-dedup → 3 + 2 - 1 = 4 points total.
    //
    // Switching to an approach-exclusive axis would require updating the
    // expected point count and dist_m values together.

    const seg1Coords = [
      [11.0, 47.0, 500],
      [11.05, 47.05, 510],
      [11.1, 47.1, 520],
    ]
    const seg2Coords = [
      [11.1, 47.1, 520],
      [11.15, 47.15, 530],
    ]

    const wp1: RouteWaypoint = { id: 'w1', latlng: [47.0, 11.0], type: 'start' }
    const wp2: RouteWaypoint = { id: 'w2', latlng: [47.1, 11.1], type: 'via' }
    const wp3: RouteWaypoint = { id: 'w3', latlng: [47.15, 11.15], type: 'end' }

    const seg1: RouteSegment = {
      from_waypoint: 'w1',
      to_waypoint: 'w2',
      mode: 'routed',
      geometry: { type: 'LineString', coordinates: seg1Coords },
      control_points: [],
      smooth: true,
      distance_m: 8000,
      elevation_gain: 20,
      elevation_loss: 0,
    }
    const seg2: RouteSegment = {
      from_waypoint: 'w2',
      to_waypoint: 'w3',
      mode: 'routed',
      geometry: { type: 'LineString', coordinates: seg2Coords },
      control_points: [],
      smooth: true,
      distance_m: 5000,
      elevation_gain: 10,
      elevation_loss: 0,
    }

    const route: PlannedRoute = {
      id: 'geom-inclusive-test',
      name: 'Geometry Inclusive Test',
      sport_type: 'hiking',
      profile: 'hiking',
      waypoints: [wp1, wp2, wp3],
      segments: [seg1, seg2],
      time_override: false,
      auto_tag: false,
      photos: [],
      tags: [],
      created_at: '2026-01-01T00:00:00Z',
      updated_at: '2026-01-01T00:00:00Z',
      elevation_profile: null,
      enrichment: null,
    }

    const { result } = renderHook(() => useRoutePlanner(), { wrapper })

    act(() => {
      result.current.loadRoute(route)
    })

    await waitFor(() => {
      expect(result.current.lazyFillInProgress).toBe(false)
    })

    const profile = result.current.elevationProfile
    expect(profile).not.toBeNull()
    // Coordinate elevations fill both segments → combined profile has
    // seg1 (3 pts) + seg2 (2 pts) - 1 junction dedup = 4 points.
    expect(profile!.length).toBe(4)

    // dist_m[0] must be 0
    expect(profile![0].dist_m).toBe(0)

    // dist_m values must be monotonically non-decreasing
    for (let i = 1; i < profile!.length; i++) {
      expect(profile![i].dist_m).toBeGreaterThanOrEqual(profile![i - 1].dist_m)
    }

    // Ele values match the inline-Z (500, 510, 520, 530)
    expect(profile![0].ele_m).toBe(500)
    expect(profile![1].ele_m).toBe(510)
    expect(profile![2].ele_m).toBe(520)
    expect(profile![3].ele_m).toBe(530)

    // Last dist_m > 0 (non-trivial distance axis)
    expect(profile![profile!.length - 1].dist_m).toBeGreaterThan(0)
  })
})
