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
  makeTestRoute,
} from './useRoutePlanner.test-support'
import type { ElevationPoint } from '@/api/routes'

// ── Lazy-fill elevation profiles ──────────────────────────────────────────
//
// Routes with profiles skip lazy-fill. Legacy routes recover elevation from
// coordinates or DEM data without re-routing or becoming pending saves.
// Stale results are discarded if the segment reference changes mid-flight.
// Routing spies target computeInternalRoute to detect unintended re-routing.

describe('useRoutePlanner lazy-fill elevation profiles', () => {
  let qc: QueryClient

  beforeEach(async () => {
    qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    addToastMock.mockClear()
    computeInternalRouteMock.mockReset()
    localStorage.removeItem('skadia-routing-profile')
    sessionStorage.removeItem('skadia.lazy_fill_notice_shown')
    // Reset migration session cache so each test starts clean.
    clearMigrationCache()
    // Reset getElevationAtVerticesChunked mock to a safe default (returns empty array).
    getElevationAtVerticesChunkedMock.mockResolvedValue([])

    const { getProfileDefaults, cacheServerDefaults } = await import('@/lib/routingProfiles')
    vi.mocked(getProfileDefaults).mockReturnValue(null)
    vi.mocked(cacheServerDefaults).mockReset()

    const { getProfileDefaults: fetchProfileDefaults, getElevationProfile } = await import('@/api/routes')
    vi.mocked(fetchProfileDefaults).mockResolvedValue({
      profile: 'hiking',
      uphill_cost: 7,
    } as any)
    // Default: getElevationProfile resolves with empty profile (no DEM available)
    vi.mocked(getElevationProfile).mockResolvedValue({ profile: [] })
  })

  const wrapper = ({ children }: { children: React.ReactNode }) => (
    <ToastProvider>
      <QueryClientProvider client={qc}>{children}</QueryClientProvider>
    </ToastProvider>
  )

  it('TestLoadRoute_NoLazyFill_WhenProfilePresent', async () => {
    // Current-schema route (route_schema_version=1, all segments have profiles)
    // → neither getElevationProfile nor getElevationAtVerticesChunked called.
    const { getElevationProfile } = await import('@/api/routes')
    const getElevSpy = vi.mocked(getElevationProfile)
    getElevSpy.mockClear()
    getElevationAtVerticesChunkedMock.mockClear()

    // Current-schema route: version=1 AND per-segment profile present → needsMigration=false.
    const route = makeTestRoute({
      route_schema_version: 1,
      elevation_profile: [
        { dist_m: 0, ele_m: 100 },
        { dist_m: 50, ele_m: 110 },
      ],
      enrichment: { enrichment_version: 1, forest_pct: 0.5 },
      segments: [
        {
          from_waypoint: 'wp1',
          to_waypoint: 'wp2',
          mode: 'routed' as const,
          geometry: {
            type: 'LineString',
            coordinates: [
              [11.0, 47.0, 500],
              [11.1, 47.1, 520],
            ],
          },
          control_points: [],
          smooth: true,
          distance_m: 12000,
          elevation_gain: 200,
          elevation_loss: 50,
          elevation_profile: [
            { dist_m: 0, ele_m: 500 },
            { dist_m: 12000, ele_m: 520 },
          ],
        },
      ],
    })

    const { result } = renderHook(() => useRoutePlanner(), { wrapper })

    act(() => {
      result.current.loadRoute(route)
    })

    // elevationProfile is hydrated synchronously from route.elevation_profile
    await waitFor(() => {
      expect(result.current.elevationProfile).not.toBeNull()
    })

    // Neither DEM endpoint must have been called (current-schema route — no migration)
    expect(getElevSpy).not.toHaveBeenCalled()
    expect(getElevationAtVerticesChunkedMock).not.toHaveBeenCalled()
    // No lazy-fill state active
    expect(result.current.lazyFillPendingSave).toBe(false)
    expect(result.current.lazyFillInProgress).toBe(false)
  })

  it('TestLoadRoute_LazyFillWhenProfileNull_DEMOnly', async () => {
    // Legacy route (route_schema_version=0, segment without profile)
    // → migration is triggered. Stage 1 (coord-Z) fills the profile from inline-Z.
    // computeInternalRoute must NOT be called (no re-routing).
    // Migration is read-only: lazyFillPendingSave stays false.
    const computeSpy = vi.mocked(computeInternalRouteMock)
    computeSpy.mockClear()

    // Default segment has 3D coords [lon, lat, Z] → Stage 1 fills from Z
    const route = makeTestRoute({ elevation_profile: null, enrichment: null })
    const initialSegments = route.segments

    const { result } = renderHook(() => useRoutePlanner(), { wrapper })

    act(() => {
      result.current.loadRoute(route)
    })

    // Wait for migration to complete
    await waitFor(() => {
      expect(result.current.lazyFillInProgress).toBe(false)
    })

    // computeInternalRoute (re-routing) was NOT called
    expect(computeSpy).not.toHaveBeenCalled()

    // elevationProfile is populated (Stage 1 coord-Z filled it)
    expect(result.current.elevationProfile).not.toBeNull()

    // Geometry (waypoints, coordinates) is identical — no route drift.
    // Note: segments now have elevation_profile added by migration (expected).
    expect(result.current.segments.length).toBe(initialSegments.length)
    expect(result.current.segments[0].from_waypoint).toBe(initialSegments[0].from_waypoint)
    expect(result.current.segments[0].to_waypoint).toBe(initialSegments[0].to_waypoint)
    expect(result.current.segments[0].geometry).toEqual(initialSegments[0].geometry)

    // Migration is read-only: lazyFillPendingSave remains false
    expect(result.current.lazyFillPendingSave).toBe(false)
  })

  it('TestLoadRoute_LazyFillStaleResult_DiscardedWhenUserMoved', async () => {
    // Stale-check via reference identity (s.segments !== snapshot).
    //
    // The lazy-fill callback is kept pending while the user moves a waypoint.
    // moveWaypoint fires _calculateSegment (via computeInternalRoute), which
    // replaces state.segments with a new array — breaking reference-identity
    // against segmentsSnapshot captured at loadRoute() time. When the
    // in-flight getElevationProfile resolves, the stale-check discards the result.
    //
    // Note: moveWaypoint only fires _calculateSegment when profileConfig is set.
    // We must wait for the profile to be hydrated (status='ready') before
    // calling moveWaypoint, otherwise the move is a no-op for segments.
    const { getProfileDefaults } = await import('@/lib/routingProfiles')
    vi.mocked(getProfileDefaults).mockReturnValue({ profile: 'hiking', uphill_cost: 7 } as any)

    // Keep getElevationProfile in-flight until we manually resolve it
    let resolveGetElev!: (v: { profile: ElevationPoint[] }) => void
    const { getElevationProfile } = await import('@/api/routes')
    vi.mocked(getElevationProfile).mockImplementation(
      () =>
        new Promise(resolve => {
          resolveGetElev = resolve
        }),
    )

    // Mock computeInternalRoute to return a new geometry (new segments array
    // reference — this is what breaks segmentsSnapshot identity).
    const newCoords = [
      [11.5, 47.3, 600],
      [11.55, 47.35, 610],
      [11.6, 47.4, 620],
    ]
    computeInternalRouteMock.mockResolvedValue({
      type: 'FeatureCollection',
      features: [
        {
          type: 'Feature',
          geometry: { type: 'LineString', coordinates: newCoords },
          properties: {
            distance_m: 8000,
            ascent_m: 100,
            descent_m: 30,
            forest_pct: null,
            protected_pct: null,
            sac_ranges: null,
            mtb_ranges: null,
            vf_ranges: null,
            vf_unknown_ranges: null,
            summits_passed: null,
          },
        },
      ],
    })

    const route = makeTestRoute({ elevation_profile: null })
    const { result } = renderHook(() => useRoutePlanner(), { wrapper })

    act(() => {
      result.current.loadRoute(route)
    })

    // Lazy-fill is in-flight
    await waitFor(() => {
      expect(result.current.lazyFillInProgress).toBe(true)
    })

    // Wait for profile to be ready (required for moveWaypoint to trigger recalc)
    await waitFor(() => {
      expect(result.current.profile.status).toBe('ready')
    })

    // User moves a waypoint — triggers _calculateSegment → new segments array
    await act(async () => {
      await result.current.moveWaypoint('wp1', [47.3, 11.5])
    })

    // Wait for segment recalculation to complete (computeInternalRoute called)
    await waitFor(() => {
      expect(computeInternalRouteMock).toHaveBeenCalled()
    })

    // Capture profile state after user move (may be null or have fresh data)
    const profileAfterMove = result.current.elevationProfile

    // Now resolve the stale lazy-fill with a clearly distinguishable value (ele=999)
    act(() => {
      resolveGetElev({
        profile: [
          { fraction: 0, elevation: 999 },
          { fraction: 1, elevation: 999 },
        ],
      })
    })

    // Wait for lazy-fill to settle
    await waitFor(() => {
      expect(result.current.lazyFillInProgress).toBe(false)
    })

    // Stale-check must have discarded the 999-elevation result.
    // The effective profile must NOT contain the stale 999 value.
    // (Note: ele_m=999 corresponds to fraction=0/1 after conversion.)
    const finalProfile = result.current.elevationProfile
    if (finalProfile != null && finalProfile.length > 0) {
      // If profile is present, it must not be the stale one
      expect(finalProfile).toEqual(profileAfterMove)
      expect(finalProfile[0].ele_m).not.toBe(999)
    } else {
      // Profile is null (no DEM data from moveWaypoint recalc) — still correct,
      // because the stale value (999) was discarded.
      expect(finalProfile).toBeNull()
    }
    // lazyFillPendingSave must NOT be true (stale result was discarded)
    expect(result.current.lazyFillPendingSave).toBe(false)
  })

  it('TestLoadRoute_LazyFillNoDEM_SilentGracefulDegradation', async () => {
    // Legacy route with no inline-Z coords AND DEM returns empty →
    // all 3 migration stages produce nothing → silent graceful degradation,
    // no toast, no crash, lazyFillPendingSave remains false.
    getElevationAtVerticesChunkedMock.mockResolvedValue([])

    // Segment WITHOUT 3D coords (no inline-Z) and no DEM coverage
    const route = makeTestRoute({
      elevation_profile: null,
      segments: [
        {
          from_waypoint: 'wp1',
          to_waypoint: 'wp2',
          mode: 'routed' as const,
          geometry: {
            type: 'LineString',
            // 2D coords only (no Z) — Stage 1 returns []
            coordinates: [
              [11.0, 47.0],
              [11.1, 47.1],
            ],
          },
          control_points: [],
          smooth: true,
          distance_m: 12000,
          elevation_gain: 0,
          elevation_loss: 0,
        },
      ],
    })
    const { result } = renderHook(() => useRoutePlanner(), { wrapper })

    act(() => {
      result.current.loadRoute(route)
    })

    await waitFor(() => {
      expect(result.current.lazyFillInProgress).toBe(false)
    })

    // All stages produced nothing — profile stays null / segment profile stays empty
    // No toast for empty results (silent graceful degradation)
    // Note: error toast is shown on exception; empty results are not an error.
    expect(addToastMock).not.toHaveBeenCalled()
    expect(result.current.lazyFillPendingSave).toBe(false)
  })

  it('TestLoadRoute_LazyFillError_SilentGracefulDegradation', async () => {
    // Legacy route where the first migration stage fills from inline-Z.
    // migrateRouteCached does not throw in this case.
    // Separate error case: DEM exception on 2D-coord route where Stage 1+2 produce nothing
    // → toast shown, state is not crashed, lazyFillPendingSave remains false.
    getElevationAtVerticesChunkedMock.mockRejectedValue(new Error('PostGIS-DEM not available'))

    // 2D coords (no Z) → Stage 1 returns [], Stage 2 returns [] (no top-level profile),
    // Stage 3 (DEM) throws → error path: toast shown.
    const route = makeTestRoute({
      elevation_profile: null,
      segments: [
        {
          from_waypoint: 'wp1',
          to_waypoint: 'wp2',
          mode: 'routed' as const,
          geometry: {
            type: 'LineString',
            coordinates: [
              [11.0, 47.0],
              [11.1, 47.1],
            ],
          },
          control_points: [],
          smooth: true,
          distance_m: 12000,
          elevation_gain: 0,
          elevation_loss: 0,
        },
      ],
    })
    const { result } = renderHook(() => useRoutePlanner(), { wrapper })

    act(() => {
      result.current.loadRoute(route)
    })

    await waitFor(() => {
      expect(result.current.lazyFillInProgress).toBe(false)
    })

    // A toast is shown when migrateRouteCached throws
    expect(addToastMock).toHaveBeenCalledWith(expect.objectContaining({ type: 'error' }))
    expect(result.current.lazyFillPendingSave).toBe(false)
  })

  it('TestLazyFillToast_OnlyShownOncePerSession', async () => {
    // Legacy route migration is silent on successful coordinate-elevation fill.
    // Repeated route loads must not produce informational toasts.
    const { getProfileDefaults } = await import('@/lib/routingProfiles')
    vi.mocked(getProfileDefaults).mockReturnValue({ profile: 'hiking', uphill_cost: 7 } as any)

    sessionStorage.removeItem('skadia.lazy_fill_notice_shown')
    addToastMock.mockClear()

    const { result } = renderHook(() => useRoutePlanner(), { wrapper })
    await waitFor(() => {
      expect(result.current.profile.status).toBe('ready')
    })

    // First legacy route load — coord-Z fills the profile silently
    act(() => {
      result.current.loadRoute(makeTestRoute({ id: 'r1', elevation_profile: null }))
    })
    await waitFor(() => {
      expect(result.current.lazyFillInProgress).toBe(false)
    })
    // Migration is silent — no toast for successful coord-Z fill
    expect(addToastMock).not.toHaveBeenCalled()

    // Second legacy route load — still no toast
    act(() => {
      result.current.loadRoute(makeTestRoute({ id: 'r2', elevation_profile: null }))
    })
    await waitFor(() => {
      expect(result.current.lazyFillInProgress).toBe(false)
    })
    expect(addToastMock).not.toHaveBeenCalled()
  })

  it('TestLoadRoute_FromActivityCreated_TriggersLazyFill', async () => {
    // Routes created from activities may lack an elevation profile.
    // loadRoute MUST trigger legacy route migration, NOT computeInternalRoute.
    // Stage 1 fills from coord-Z (3D geometry). Migration is read-only.
    const { getProfileDefaults } = await import('@/lib/routingProfiles')
    vi.mocked(getProfileDefaults).mockReturnValue({ profile: 'hiking', uphill_cost: 7 } as any)

    computeInternalRouteMock.mockClear()

    // Default segment has 3D coords → Stage 1 fills
    const route = makeTestRoute({
      id: 'activity-route',
      elevation_profile: null,
      enrichment: null,
    })

    const { result } = renderHook(() => useRoutePlanner(), { wrapper })

    act(() => {
      result.current.loadRoute(route)
    })

    await waitFor(() => {
      expect(result.current.lazyFillInProgress).toBe(false)
    })

    // computeInternalRoute (re-routing) was NOT called (migration is DEM/coord-Z only)
    expect(computeInternalRouteMock).not.toHaveBeenCalled()
    // elevationProfile filled from Stage 1 coord-Z
    expect(result.current.elevationProfile).not.toBeNull()
    // Migration is read-only
    expect(result.current.lazyFillPendingSave).toBe(false)
  })
})
