/**
 * V6-Retrofit Tests für useRoutePlanner routeStats + mergeSegmentStatsForState.
 *
 * Testet:
 * 1. mergeSegmentStatsForState-Helper (Koordinaten-Offset-Shift, Dedup, BRouter-null)
 * 2. loadSuggestion setzt routeStats aus Suggestion-Feldern (Quelle 2)
 */
import { describe, it, expect, beforeEach, vi } from 'vitest'
import { renderHook, waitFor, act } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { ToastProvider } from '@/lib/toast'
import {
  useRoutePlanner,
  mergeSegmentStatsForState,
  buildCombinedProfileFromSegments,
  routingFailureOf,
} from '../useRoutePlanner'
import type { RouteCalculationError, RouteStats } from '../useRoutePlanner'
import type { RouteSegment, PlannedRoute, RouteWaypoint, ElevationPoint } from '@/api/routes'
import { makeFakeRouteStats, makeFakeSuggestion } from '@/test-utils/routeFixtures'
import { clearMigrationCache } from '../migrateRoute'

// Shared mock for pending elevation requests.
const getElevationAtVerticesChunkedMock = vi.hoisted(() => vi.fn())

// addToastMock must be hoisted so vi.mock factory can reference it
const addToastMock = vi.hoisted(() => vi.fn())

// Shared mock for computeInternalRoute — used in Quelle-1 integration test
const computeInternalRouteMock = vi.hoisted(() => vi.fn())

vi.mock('@/api/routes', async () => {
  const actual = await vi.importActual<typeof import('@/api/routes')>('@/api/routes')
  return {
    ...actual,
    getCapabilities: vi.fn().mockResolvedValue({
      routing: true,
      brouter: true,
      badrouter: true,
      offline_map: false,
      surface_enrichment: false,
      dem_correction: false,
      isochrone: false,
      route_suggestion: true,
      ml_service: false,
      import_path_enabled: false,
      features: {
        routing: { configured: true, available: true },
        brouter: { configured: true, available: true },
        badrouter: { configured: true, available: true },
        route_suggestion: { configured: true, available: true },
      },
    }),
    getProfileDefaults: vi.fn().mockResolvedValue({
      profile: 'hiking',
      uphill_cost: 7,
    }),
    computeInternalRoute: computeInternalRouteMock,
    createRoute: vi.fn(),
    // DEM endpoint — default: empty profile (no DEM available). Tests that need
    // a resolved profile override this via vi.mocked(getElevationProfile).mockResolvedValue(...)
    getElevationProfile: vi.fn().mockResolvedValue({ profile: [] }),
    // updateRoute — needed by forceMigrateAndSave tests; default returns a minimal PlannedRoute.
    updateRoute: vi.fn(async (id: string, payload: Partial<PlannedRoute>) => ({
      id,
      name: 'Gespeicherte Route',
      profile: payload.profile ?? 'hiking',
      sport_type: payload.sport_type ?? 'hiking',
      waypoints: payload.waypoints ?? [],
      segments: payload.segments ?? [],
      elevation_profile: payload.elevation_profile ?? null,
      time_override: false,
      auto_tag: false,
      route_schema_version: payload.route_schema_version ?? 1,
      photos: [],
      tags: [],
      created_at: '2026-04-27T00:00:00Z',
      updated_at: '2026-04-27T00:00:00Z',
    })),
  }
})

vi.mock('@/lib/routingProfiles', async () => {
  const actual = await vi.importActual<typeof import('@/lib/routingProfiles')>('@/lib/routingProfiles')
  return {
    ...actual,
    getProfileDefaults: vi.fn().mockReturnValue(null),
    cacheServerDefaults: vi.fn(),
  }
})

vi.mock('@/lib/toast', async () => {
  const actual = await vi.importActual<typeof import('@/lib/toast')>('@/lib/toast')
  return {
    ...actual,
    useToast: vi.fn().mockReturnValue({ addToast: addToastMock }),
  }
})

vi.mock('@/api/elevation-chunked', () => ({
  getElevationAtVerticesChunked: getElevationAtVerticesChunkedMock,
}))

// ── buildCombinedProfileFromSegments unit tests (Phase D.1) ──────────────────

/**
 * Minimal segment helper for buildCombinedProfileFromSegments tests.
 * Uses from/to waypoint IDs that match the waypoints array in each test.
 */
function makeProfileSeg(
  fromId: string,
  toId: string,
  distM: number,
  profile?: Array<{ dist_m: number; ele_m: number | null }>,
): RouteSegment {
  return {
    from_waypoint: fromId,
    to_waypoint: toId,
    mode: 'routed',
    geometry: {
      type: 'LineString',
      coordinates: [
        [11, 47],
        [11.1, 47.1],
      ],
    },
    control_points: [],
    smooth: true,
    distance_m: distM,
    elevation_gain: 0,
    elevation_loss: 0,
    elevation_profile: profile,
  }
}

function makeWpList(...ids: string[]): RouteWaypoint[] {
  return ids.map((id, i) => ({
    id,
    latlng: [47 + i * 0.1, 11 + i * 0.1] as [number, number],
    type: (i === 0 ? 'start' : i === ids.length - 1 ? 'end' : 'via') as RouteWaypoint['type'],
  }))
}

describe('buildCombinedProfileFromSegments (Phase D.1)', () => {
  it('concatenates with junction-dedup', () => {
    // Seg1: [0..100], Seg2: [0..100]. Junction-dedup drops seg2's point at dist_m=0.
    const segs = [
      makeProfileSeg('w1', 'w2', 100, [
        { dist_m: 0, ele_m: 100 },
        { dist_m: 100, ele_m: 110 },
      ]),
      makeProfileSeg('w2', 'w3', 100, [
        { dist_m: 0, ele_m: 110 }, // junction — deduped
        { dist_m: 100, ele_m: 120 },
      ]),
    ]
    const wps = makeWpList('w1', 'w2', 'w3')
    const out = buildCombinedProfileFromSegments(segs, wps)
    expect(out).not.toBeNull()
    // Output: 3 points (seg1[0], seg1[1], seg2[1])
    expect(out).toEqual([
      { dist_m: 0, ele_m: 100 },
      { dist_m: 100, ele_m: 110 },
      { dist_m: 200, ele_m: 120 },
    ])
  })

  it('preserves distAccum for empty-profile segments (M5 case)', () => {
    // Seg1: profile [0..100], seg2: NO profile (distance_m=200), seg3: [0..100]
    // seg3 must end at dist=400 (100 from seg1 + 200 gap fallback + 100 from seg3).
    //
    // Junction-dedup note: hadAny is true after seg1 emits points. When seg3 runs,
    // startIdx=1 → seg3's first point (dist_m=0) is junction-deduped. So the first
    // emitted point from seg3 is profile[1] at distAccum(300) + p[1].dist_m(100) = 400.
    const segs = [
      makeProfileSeg('w1', 'w2', 100, [
        { dist_m: 0, ele_m: 100 },
        { dist_m: 100, ele_m: 110 },
      ]),
      makeProfileSeg('w2', 'w3', 200, []), // M5: DEM gap — empty profile
      makeProfileSeg('w3', 'w4', 100, [
        { dist_m: 0, ele_m: 130 },
        { dist_m: 100, ele_m: 140 },
      ]),
    ]
    const wps = makeWpList('w1', 'w2', 'w3', 'w4')
    const out = buildCombinedProfileFromSegments(segs, wps)
    expect(out).not.toBeNull()
    // Output: seg1[0,1] + seg3[1] (seg3[0] junction-deduped by hadAny=true)
    expect(out).toHaveLength(3)
    // seg3's last point: distAccum(300) + p[1].dist_m(100) = 400
    const last = out![out!.length - 1]
    expect(last.dist_m).toBe(400)
    expect(last.ele_m).toBe(140)
    // seg3's first emitted point is at 400 (junction-deduped from seg3[0]=300).
    // Verify seg2 gap is correctly reflected: seg1 ends at 100, then 200 gap → next at 400.
    expect(out![0].dist_m).toBe(0)
    expect(out![1].dist_m).toBe(100)
    expect(out![2].dist_m).toBe(400)
  })

  it('handles null ele_m points (DEM gap — Phase A.0 nullable)', () => {
    // ele_m may be null for DEM coverage gaps; they must be passed through.
    const segs = [
      makeProfileSeg('w1', 'w2', 100, [
        { dist_m: 0, ele_m: null },
        { dist_m: 50, ele_m: null },
        { dist_m: 100, ele_m: 100 },
      ]),
    ]
    const wps = makeWpList('w1', 'w2')
    const out = buildCombinedProfileFromSegments(segs, wps)
    expect(out).not.toBeNull()
    expect(out).toHaveLength(3)
    expect(out![0].ele_m).toBeNull()
    expect(out![1].ele_m).toBeNull()
    expect(out![2].ele_m).toBe(100)
  })

  it('returns null when no segment has a profile', () => {
    const segs = [makeProfileSeg('w1', 'w2', 100)]
    const wps = makeWpList('w1', 'w2')
    expect(buildCombinedProfileFromSegments(segs, wps)).toBeNull()
  })
})

// ── mergeSegmentStatsForState unit tests ──────────────────────────────────────

/** Helper: build a minimal RouteSegment with geometry */
function makeSegment(fromId: string, toId: string, distanceM: number, coords: number[][]): RouteSegment {
  return {
    from_waypoint: fromId,
    to_waypoint: toId,
    mode: 'routed',
    geometry: { type: 'LineString', coordinates: coords },
    control_points: [],
    smooth: true,
    distance_m: distanceM,
    elevation_gain: 0,
    elevation_loss: 0,
  }
}

/**
 * Helper: build minimal RouteStats — Wrapper um makeFakeRouteStats-Factory.
 * Hook-Tests brauchen `coordinates: []` als Default (nicht das 3-Punkt-Array der
 * Chart-Tests), weil mergeSegmentStatsForState den coordinates-Array selbst
 * zusammenstellt und die Fixture nur Input-Stats liefert.
 *
 * forest_pct / protected_pct default null — kommt aus Factory (F4-Runde-3).
 */
function makeStats(overrides: Partial<RouteStats> = {}): RouteStats {
  return makeFakeRouteStats({
    coordinates: [],
    ...overrides,
  })
}

describe('mergeSegmentStatsForState', () => {
  it('single segment: merge liefert Stats unverändert', () => {
    const seg = makeSegment(
      'a',
      'b',
      1000,
      Array.from({ length: 10 }, (_, i) => [10 + i * 0.001, 47]),
    )
    const stats = makeStats({
      sac_ranges: { T3: [{ from: 2, to: 5 }] },
      forest_pct: 0.5,
      coordinates: seg.geometry!.coordinates as number[][],
    })
    const result = mergeSegmentStatsForState([seg], { 'a:b': stats })
    expect(result).not.toBeNull()
    expect(result!.sac_ranges!['T3']).toEqual([{ from: 2, to: 5 }])
    expect(result!.forest_pct).toBe(0.5)
  })

  it('two segments: Coord-Offset-Shift korrekt (T1 bleibt, T2 shiftet um offset)', () => {
    // Seg1: 10 coords (indices 0..9), T1 range {from:0, to:3}
    const coords1 = Array.from({ length: 10 }, (_, i) => [10 + i * 0.001, 47, 500])
    const seg1 = makeSegment('a', 'b', 1000, coords1)
    const stats1 = makeStats({
      sac_ranges: { T1: [{ from: 0, to: 3 }] },
      coordinates: coords1,
    })

    // Seg2: 8 coords, T2 range {from:0, to:2}
    const coords2 = Array.from({ length: 8 }, (_, i) => [10.009 + i * 0.001, 47, 510])
    const seg2 = makeSegment('b', 'c', 800, coords2)
    const stats2 = makeStats({
      sac_ranges: { T2: [{ from: 0, to: 2 }] },
      coordinates: coords2,
    })

    const result = mergeSegmentStatsForState([seg1, seg2], { 'a:b': stats1, 'b:c': stats2 })

    expect(result).not.toBeNull()
    // Merged coords: 10 (seg1) + 8-1 (seg2 without first) = 17
    expect(result!.coordinates.length).toBe(17)

    // T1 range unverändert (coordOffset für seg1 = 0)
    expect(result!.sac_ranges!['T1']).toEqual([{ from: 0, to: 3 }])

    // T2 range shifted by 9 (10 - 1 = offset after seg1)
    // coordOffset for seg2 = 10 (seg1 coords)
    // from: 0 + 9 = 9 — wait: offset when seg2 starts = 10 (seg1 length)
    // But shift happens BEFORE coordOffset is incremented for seg2.
    // At start of loop i=1: coordOffset = 10 (after seg1 added 10 coords).
    // But dedup: for i>0, seg2 first coord is skipped, so seg2 effectively starts
    // at merged index 10 (= coordOffset after seg1). Range {from:0, to:2} + 10 = {from:10, to:12}.
    expect(result!.sac_ranges!['T2']).toEqual([{ from: 10, to: 12 }])
  })

  it('two segments: Summit osm_id=42 in both → nur 1x im Ergebnis (Dedup)', () => {
    const coords1 = Array.from({ length: 5 }, (_, i) => [10 + i * 0.001, 47])
    const coords2 = Array.from({ length: 5 }, (_, i) => [10.004 + i * 0.001, 47])
    const seg1 = makeSegment('a', 'b', 500, coords1)
    const seg2 = makeSegment('b', 'c', 500, coords2)

    const summit = {
      osm_id: 42,
      name: 'Testgipfel',
      ele_m: 1200,
      category: 'summit' as const,
      lat: 47.0,
      lng: 10.003,
      dist_m: 5,
    }
    const stats1 = makeStats({ summits_passed: [summit], coordinates: coords1 })
    const stats2 = makeStats({ summits_passed: [summit], coordinates: coords2 })

    const result = mergeSegmentStatsForState([seg1, seg2], { 'a:b': stats1, 'b:c': stats2 })

    expect(result!.summits_passed).toHaveLength(1)
    expect(result!.summits_passed![0].osm_id).toBe(42)
  })

  it('two segments: summit node and summit way with the same osm_id stay separate', () => {
    const coords1 = Array.from({ length: 5 }, (_, i) => [10 + i * 0.001, 47])
    const coords2 = Array.from({ length: 5 }, (_, i) => [10.004 + i * 0.001, 47])
    const seg1 = makeSegment('a', 'b', 500, coords1)
    const seg2 = makeSegment('b', 'c', 500, coords2)

    const base = { osm_id: 42, ele_m: 1200, category: 'summit' as const, lat: 47.0, lng: 10.003, dist_m: 5 }
    const node = { ...base, osm_type: 'N', name: 'Synthetic Node Peak' }
    const way = { ...base, osm_type: 'W', name: 'Synthetic Way Peak', lng: 10.005 }
    const stats1 = makeStats({ summits_passed: [node], coordinates: coords1 })
    const stats2 = makeStats({ summits_passed: [node, way], coordinates: coords2 })

    const result = mergeSegmentStatsForState([seg1, seg2], { 'a:b': stats1, 'b:c': stats2 })

    expect(result!.summits_passed!.map(s => s.name)).toEqual(['Synthetic Node Peak', 'Synthetic Way Peak'])
  })

  it('alle Segments ohne Cache-Eintrag → null (BRouter-Gesamtroute)', () => {
    const coords = Array.from({ length: 5 }, (_, i) => [10 + i * 0.001, 47])
    const seg = makeSegment('a', 'b', 500, coords)
    // Cache leer → kein Segment hat Eintrag
    const result = mergeSegmentStatsForState([seg], {})
    expect(result).toBeNull()
  })

  it('leere Segments-Liste → null', () => {
    const result = mergeSegmentStatsForState([], {})
    expect(result).toBeNull()
  })

  it('extractRouteStatsFromFeature: extrahiert forest_ranges aus feature.properties', () => {
    // Import extractRouteStatsFromFeature indirectly via mergeSegmentStatsForState:
    // We verify extraction by building a segment whose stats come from a feature
    // with forest_ranges — done via direct cache injection.
    const coords = Array.from({ length: 6 }, (_, i) => [10 + i * 0.001, 47])
    const seg = makeSegment('a', 'b', 500, coords)
    const stats = makeStats({
      forest_ranges: [{ from: 0, to: 5 }],
      coordinates: coords,
    })
    const result = mergeSegmentStatsForState([seg], { 'a:b': stats })
    expect(result).not.toBeNull()
    expect(result!.forest_ranges).toEqual([{ from: 0, to: 5 }])
  })

  it('two segments: forest_ranges mergen mit korrektem Coord-Offset-Shift', () => {
    // Seg1: 5 coords (indices 0..4), forest_ranges [{from:0, to:2}]
    const coords1 = Array.from({ length: 5 }, (_, i) => [10 + i * 0.001, 47])
    const seg1 = makeSegment('a', 'b', 500, coords1)
    const stats1 = makeStats({
      forest_ranges: [{ from: 0, to: 2 }],
      coordinates: coords1,
    })

    // Seg2: 5 coords, forest_ranges [{from:0, to:2}]
    const coords2 = Array.from({ length: 5 }, (_, i) => [10.004 + i * 0.001, 47])
    const seg2 = makeSegment('b', 'c', 500, coords2)
    const stats2 = makeStats({
      forest_ranges: [{ from: 0, to: 2 }],
      coordinates: coords2,
    })

    const result = mergeSegmentStatsForState([seg1, seg2], { 'a:b': stats1, 'b:c': stats2 })

    expect(result).not.toBeNull()
    // Merged coords: 5 (seg1) + 4 (seg2 without first) = 9
    expect(result!.coordinates.length).toBe(9)

    // Seg1 ranges: coordOffset=0 at start → unchanged {from:0, to:2}
    // Seg2 ranges: coordOffset=5 at start of seg2 iteration → {from:0+5, to:2+5} = {from:5, to:7}
    expect(result!.forest_ranges).toEqual([
      { from: 0, to: 2 },
      { from: 5, to: 7 },
    ])
  })
})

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

// ── Lazy-Fill DEM-only (Spec Rev 2.3 §7.5) ───────────────────────────────────
//
// Tests cover three cases:
//   1. Route already has elevation_profile → no lazy-fill triggered
//   2. Route with null profile → DEM-only lazy-fill (getElevationProfile called,
//      computeInternalRoute NOT called, segments untouched, lazyFillPendingSave=true)
//   3. Stale lazy-fill result discarded when user moves a waypoint mid-flight
//      (reference-identity check: s.segments !== segmentsSnapshot → discard)
//
// Note on API function names: the plan references `calculateSegment` which does
// not exist in @/api/routes. The real equivalent that _calculateSegment uses
// internally is `computeInternalRoute` (verified via grep). Spies target that.

/** Build a minimal PlannedRoute with required fields, merging overrides. */
function makeTestRoute(overrides: Partial<PlannedRoute> = {}): PlannedRoute {
  const wp1: RouteWaypoint = { id: 'wp1', latlng: [47.0, 11.0], type: 'start' }
  const wp2: RouteWaypoint = { id: 'wp2', latlng: [47.1, 11.1], type: 'end' }
  const defaultSegment: RouteSegment = {
    from_waypoint: 'wp1',
    to_waypoint: 'wp2',
    mode: 'routed',
    geometry: {
      type: 'LineString',
      coordinates: [
        [11.0, 47.0, 500],
        [11.05, 47.05, 510],
        [11.1, 47.1, 520],
      ],
    },
    control_points: [],
    smooth: true,
    distance_m: 12000,
    elevation_gain: 200,
    elevation_loss: 50,
  }
  return {
    id: 'test-route-1',
    name: 'Test Route',
    sport_type: 'hiking',
    profile: 'hiking',
    waypoints: [wp1, wp2],
    segments: [defaultSegment],
    time_override: false,
    auto_tag: false,
    photos: [],
    tags: [],
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:00:00Z',
    elevation_profile: null,
    enrichment: null,
    ...overrides,
  }
}

describe('useRoutePlanner lazy-fill (DEM-only, Spec Rev 2.3 §7.5)', () => {
  let qc: QueryClient

  beforeEach(async () => {
    qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    addToastMock.mockClear()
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
    // T0 steady-state route (route_schema_version=1, all segments have profiles)
    // → neither getElevationProfile nor getElevationAtVerticesChunked called.
    const { getElevationProfile } = await import('@/api/routes')
    const getElevSpy = vi.mocked(getElevationProfile)
    getElevSpy.mockClear()
    getElevationAtVerticesChunkedMock.mockClear()

    // T0 route: version=1 AND per-segment profile present → needsMigration=false.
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

    // Neither DEM endpoint must have been called (T0 route — no migration)
    expect(getElevSpy).not.toHaveBeenCalled()
    expect(getElevationAtVerticesChunkedMock).not.toHaveBeenCalled()
    // No lazy-fill state active
    expect(result.current.lazyFillPendingSave).toBe(false)
    expect(result.current.lazyFillInProgress).toBe(false)
  })

  it('TestLoadRoute_LazyFillWhenProfileNull_DEMOnly', async () => {
    // Phase E / Spec §5.3: pre-T0 route (route_schema_version=0, segment without profile)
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

    // Migration is read-only (Spec §5.4): lazyFillPendingSave remains false
    expect(result.current.lazyFillPendingSave).toBe(false)
  })

  it('TestLoadRoute_LazyFillStaleResult_DiscardedWhenUserMoved', async () => {
    // Spec §R7 + Rev 2.3: stale-check via reference-identity (s.segments !== snapshot).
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
    // Phase E: pre-T0 route with no inline-Z coords AND DEM returns empty →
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
    // No toast (silent graceful degradation per Spec §5.4)
    // Note: error toast is shown on exception; empty results are not an error.
    expect(addToastMock).not.toHaveBeenCalled()
    expect(result.current.lazyFillPendingSave).toBe(false)
  })

  it('TestLoadRoute_LazyFillError_SilentGracefulDegradation', async () => {
    // Phase E: pre-T0 route where Stage 1 (coord-Z) fills from inline-Z.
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

    // Phase E error path: toast is shown when migrateRouteCached throws
    expect(addToastMock).toHaveBeenCalledWith(expect.objectContaining({ type: 'error' }))
    expect(result.current.lazyFillPendingSave).toBe(false)
  })

  it('TestLazyFillToast_OnlyShownOncePerSession', async () => {
    // Phase E: pre-T0 migration is silent (no toast on successful coord-Z fill).
    // The showLazyFillNoticeOncePerSession path is removed in Phase E.
    // This test verifies: multiple pre-T0 route loads → NO toast (migration is silent).
    const { getProfileDefaults } = await import('@/lib/routingProfiles')
    vi.mocked(getProfileDefaults).mockReturnValue({ profile: 'hiking', uphill_cost: 7 } as any)

    sessionStorage.removeItem('skadia.lazy_fill_notice_shown')
    addToastMock.mockClear()

    const { result } = renderHook(() => useRoutePlanner(), { wrapper })
    await waitFor(() => {
      expect(result.current.profile.status).toBe('ready')
    })

    // First pre-T0 load — coord-Z fills the profile silently
    act(() => {
      result.current.loadRoute(makeTestRoute({ id: 'r1', elevation_profile: null }))
    })
    await waitFor(() => {
      expect(result.current.lazyFillInProgress).toBe(false)
    })
    // Migration is silent — no toast for successful coord-Z fill
    expect(addToastMock).not.toHaveBeenCalled()

    // Second pre-T0 load — still no toast
    act(() => {
      result.current.loadRoute(makeTestRoute({ id: 'r2', elevation_profile: null }))
    })
    await waitFor(() => {
      expect(result.current.lazyFillInProgress).toBe(false)
    })
    expect(addToastMock).not.toHaveBeenCalled()
  })

  it('TestLoadRoute_FromActivityCreated_TriggersLazyFill', async () => {
    // Phase E: route_from_activity.go creates routes with elevation_profile=nil (pre-T0).
    // loadRoute MUST trigger pre-T0 migration, NOT computeInternalRoute.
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
    // Migration is read-only (Spec §5.4)
    expect(result.current.lazyFillPendingSave).toBe(false)
  })
})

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

// ── Critic finding #10 (MAJOR): Lazy-fill geometry-inclusive distance axis ───
//
// Plan §10 Q1 acknowledges: lazy-fill uses cumulativeHaversineMeters over the
// WHOLE geometry (approach-inclusive), while retrackUnified emits profiles that
// are approach-exclusive. This is a known Phase-1 acceptance: lazy-fill is
// best-effort for legacy routes where no per-segment profile_dist_m is available.
//
// This test PINS the current geometry-inclusive behavior so that Phase 4
// (Hover-Sync via per-segment profile_dist_m) introduces a deliberate, detectable
// change rather than a silent regression.

describe('useRoutePlanner lazy-fill distance-axis (Critic #10, §10 Q1 Phase-1)', () => {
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
    // Phase E version: pre-T0 migration fills per-segment profiles from coord-Z
    // (Stage 1). buildCombinedProfileFromSegments then produces the effective profile.
    //
    // For a route with a 2-segment geometry:
    //   Segment 1: coords [11.0,47.0,500], [11.05,47.05,510], [11.1,47.1,520] (3 pts)
    //   Segment 2: coords [11.1,47.1,520], [11.15,47.15,530]                  (2 pts)
    //
    // After migration: seg1 gets elevation_profile with 3 points (dist_m from Z),
    //   seg2 gets elevation_profile with 2 points.
    // buildCombinedProfileFromSegments: junction-dedup → 3 + 2 - 1 = 4 points total.
    //
    // Phase 4 (Hover-Sync) will change the axis to approach-exclusive.
    // When that happens, update the expected point count and dist_m values.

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
    // Phase E: coord-Z fills both segments → combined profile has
    // seg1 (3 pts) + seg2 (2 pts) - 1 junction dedup = 4 points.
    // Phase 4 will change the axis — when this test breaks, update intentionally.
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

describe('offroad elevation after segment edits', () => {
  let qc: QueryClient

  // Minimal offroad segment factory
  function makeOffroadSeg(fromId: string, toId: string): RouteSegment {
    return {
      from_waypoint: fromId,
      to_waypoint: toId,
      mode: 'offroad',
      geometry: {
        type: 'LineString',
        coordinates: [
          [11, 47],
          [11.05, 47.05],
          [11.1, 47.1],
        ],
      },
      control_points: [
        [47, 11],
        [47.05, 11.05],
        [47.1, 11.1],
      ],
      smooth: true,
      distance_m: 5000,
      elevation_gain: 50,
      elevation_loss: 10,
      // Pre-populate elevation_profile so needsMigration() returns false for these
      // test routes, keeping background migration out of the segment tests.
      elevation_profile: [
        { dist_m: 0, ele_m: 500 },
        { dist_m: 5000, ele_m: 510 },
      ],
    }
  }

  // Minimal routed-segment-based PlannedRoute with one offroad segment
  function makeOffroadRoute(fromId: string, toId: string): PlannedRoute {
    const wp1: RouteWaypoint = { id: fromId, latlng: [47, 11], type: 'start' }
    const wp2: RouteWaypoint = { id: toId, latlng: [47.1, 11.1], type: 'end' }
    return {
      id: 'offroad-route',
      name: 'Offroad Route',
      sport_type: 'hiking',
      profile: 'hiking',
      waypoints: [wp1, wp2],
      segments: [makeOffroadSeg(fromId, toId)],
      time_override: false,
      auto_tag: false,
      photos: [],
      tags: [],
      created_at: '2026-01-01T00:00:00Z',
      updated_at: '2026-01-01T00:00:00Z',
      elevation_profile: null,
      enrichment: null,
      // route_schema_version=1: both conditions in needsMigration() are false
      // (version gate passes; segments already have elevation_profile via makeOffroadSeg).
      route_schema_version: 1,
    }
  }

  beforeEach(async () => {
    qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    addToastMock.mockClear()
    localStorage.removeItem('skadia-routing-profile')
    getElevationAtVerticesChunkedMock.mockClear()
    // Prevent cross-test cache hits in migrateRouteCached (module-level Map).
    clearMigrationCache()

    const { getProfileDefaults, cacheServerDefaults } = await import('@/lib/routingProfiles')
    vi.mocked(getProfileDefaults).mockReturnValue({ profile: 'hiking', uphill_cost: 7 } as any)
    vi.mocked(cacheServerDefaults).mockReset()

    const { getProfileDefaults: fetchProfileDefaults } = await import('@/api/routes')
    vi.mocked(fetchProfileDefaults).mockResolvedValue({ profile: 'hiking', uphill_cost: 7 } as any)

    // Default: returns a simple 3-point profile
    getElevationAtVerticesChunkedMock.mockResolvedValue([
      { dist_m: 0, ele_m: 500 },
      { dist_m: 2500, ele_m: 520 },
      { dist_m: 5000, ele_m: 510 },
    ])
  })

  const wrapper = ({ children }: { children: React.ReactNode }) => (
    <ToastProvider>
      <QueryClientProvider client={qc}>{children}</QueryClientProvider>
    </ToastProvider>
  )

  it('applies the profile to the edited segment', async () => {
    const { result } = renderHook(() => useRoutePlanner(), { wrapper })
    await waitFor(() => expect(result.current.profile.status).toBe('ready'))

    const route = makeOffroadRoute('wp1', 'wp2')
    act(() => {
      result.current.loadRoute(route)
    })

    // Trigger: update a control point on the offroad segment
    await act(async () => {
      result.current.updateControlPoint({ from: 'wp1', to: 'wp2' }, 0, [47.02, 11.02])
    })

    // Wait for the DEM fill to complete
    await waitFor(() => {
      const seg = result.current.segments.find(s => s.from_waypoint === 'wp1' && s.to_waypoint === 'wp2')
      return seg?.elevation_profile != null && seg.elevation_profile.length > 0
    })

    const seg = result.current.segments.find(s => s.from_waypoint === 'wp1' && s.to_waypoint === 'wp2')
    expect(seg?.elevation_profile).not.toBeNull()
    expect(seg?.elevation_profile).toHaveLength(3)
    expect(seg?.elevation_profile![0].ele_m).toBe(500)
    expect(getElevationAtVerticesChunkedMock).toHaveBeenCalled()
  })

  it('keeps the latest control point while its elevation request is pending', async () => {
    const { result } = renderHook(() => useRoutePlanner(), { wrapper })
    await waitFor(() => expect(result.current.profile.status).toBe('ready'))
    const key = { from: 'wp1', to: 'wp2' }
    let finishFirst!: () => void
    let finishSecond!: () => void
    getElevationAtVerticesChunkedMock
      .mockReturnValueOnce(
        new Promise(resolve => {
          finishFirst = () => resolve([{ dist_m: 0, ele_m: 999 }])
        }),
      )
      .mockReturnValueOnce(
        new Promise(resolve => {
          finishSecond = () => resolve([{ dist_m: 0, ele_m: 300 }])
        }),
      )
    await act(async () => {
      result.current.loadRoute(makeOffroadRoute(key.from, key.to))
      result.current.updateControlPoint(key, 1, [47.03, 11.03])
    })
    await act(async () => {
      finishFirst()
      result.current.updateControlPoint(key, 1, [47.04, 11.04])
    })
    expect(getElevationAtVerticesChunkedMock).toHaveBeenCalledTimes(2)
    expect(result.current.segments[0].control_points[1]).toEqual([47.04, 11.04])
    expect(result.current.segments[0].elevation_profile?.[0].ele_m).not.toBe(999)

    await act(async () => finishSecond())
    expect(result.current.segments[0].elevation_profile?.[0].ele_m).toBe(300)
  })

  it('discards samples after reloading the same waypoint pair', async () => {
    const { result } = renderHook(() => useRoutePlanner(), { wrapper })
    await waitFor(() => expect(result.current.profile.status).toBe('ready'))
    const route = makeOffroadRoute('wp1', 'wp2')
    let finish!: () => void
    getElevationAtVerticesChunkedMock.mockReturnValueOnce(
      new Promise(resolve => {
        finish = () => resolve([{ dist_m: 0, ele_m: 999 }])
      }),
    )
    await act(async () => {
      result.current.loadRoute(route)
      result.current.updateControlPoint({ from: 'wp1', to: 'wp2' }, 1, [47.02, 11.02])
    })
    act(() => result.current.loadRoute(route))
    await act(async () => finish())
    expect(result.current.segments[0]).toBe(route.segments[0])
  })

  it('applies consecutive control point edits to the latest line and ignores invalid removals', async () => {
    const { result } = renderHook(() => useRoutePlanner(), { wrapper })
    await waitFor(() => expect(result.current.profile.status).toBe('ready'))
    const route = makeOffroadRoute('a', 'b')
    const key = { from: 'a', to: 'b' }
    const original = route.segments[0].control_points

    await act(async () => {
      result.current.loadRoute(route)
      result.current.insertControlPoint(key, 0, [47.01, 11.01])
      result.current.updateControlPoint(key, 1, [47.02, 11.04])
      result.current.removeControlPoint(key, 2)
      result.current.removeControlPoint(key, -1)
    })

    expect(result.current.segments[0].control_points).toEqual([original[0], [47.02, 11.04], original[2]])
    expect(result.current.segments[0].geometry?.coordinates).toContainEqual([
      expect.closeTo(11.04, 8),
      expect.closeTo(47.02, 8),
    ])
    expect(original[1]).toEqual([47.05, 11.05])
    expect(getElevationAtVerticesChunkedMock).toHaveBeenCalledTimes(3)
  })

  it('applies elevation results for different segments independently', async () => {
    let resolveA!: (v: Array<{ dist_m: number; ele_m: number }>) => void
    let resolveB!: (v: Array<{ dist_m: number; ele_m: number }>) => void
    let callCount = 0
    getElevationAtVerticesChunkedMock.mockImplementation(() => {
      callCount += 1
      if (callCount === 1)
        return new Promise(res => {
          resolveA = res
        })
      return new Promise(res => {
        resolveB = res
      })
    })

    const { result } = renderHook(() => useRoutePlanner(), { wrapper })
    await waitFor(() => expect(result.current.profile.status).toBe('ready'))

    // Two-segment offroad route (w1→w2, w2→w3).
    // elevation_profile: non-null, non-empty → needsLazyFill=false.
    const segAB = makeOffroadSeg('w1', 'w2')
    const segBC = makeOffroadSeg('w2', 'w3')
    const twoSegRoute: PlannedRoute = {
      id: 'two-seg-offroad',
      name: 'Two-segment offroad',
      sport_type: 'hiking',
      profile: 'hiking',
      waypoints: [
        { id: 'w1', latlng: [47, 11], type: 'start' },
        { id: 'w2', latlng: [47.1, 11.1], type: 'via' },
        { id: 'w3', latlng: [47.2, 11.2], type: 'end' },
      ],
      segments: [segAB, segBC],
      time_override: false,
      auto_tag: false,
      photos: [],
      tags: [],
      created_at: '2026-01-01T00:00:00Z',
      updated_at: '2026-01-01T00:00:00Z',
      elevation_profile: [{ dist_m: 0, ele_m: 0 }],
      enrichment: null,
      // route_schema_version=1 + segments with elevation_profile → needsMigration()=false.
      route_schema_version: 1,
    }

    await act(async () => {
      result.current.loadRoute(twoSegRoute)
    })

    // Fill for segment A (w1→w2) — in-flight call 1 (hanging).
    await act(async () => {
      result.current.updateControlPoint({ from: 'w1', to: 'w2' }, 0, [47.01, 11.01])
    })

    // Wait until DEM call 1 has started (fill A in-flight).
    await waitFor(() => {
      expect(getElevationAtVerticesChunkedMock).toHaveBeenCalledTimes(1)
    })

    // Fill for segment B (w2→w3) — in-flight call 2 (hanging).
    // At this point fill A is still in-flight; both fills are concurrent.
    await act(async () => {
      result.current.updateControlPoint({ from: 'w2', to: 'w3' }, 0, [47.11, 11.11])
    })

    // Wait until DEM call 2 has also started.
    await waitFor(() => {
      expect(getElevationAtVerticesChunkedMock).toHaveBeenCalledTimes(2)
    })

    // Resolve both fills: A → ele_m=100, B → ele_m=200.
    await act(async () => {
      resolveA([
        { dist_m: 0, ele_m: 100 },
        { dist_m: 5000, ele_m: 110 },
      ])
      resolveB([
        { dist_m: 0, ele_m: 200 },
        { dist_m: 5000, ele_m: 210 },
      ])
    })

    await waitFor(() => {
      const segA = result.current.segments.find(s => s.from_waypoint === 'w1' && s.to_waypoint === 'w2')
      const segB = result.current.segments.find(s => s.from_waypoint === 'w2' && s.to_waypoint === 'w3')
      expect(segA?.elevation_profile?.[0]?.ele_m).toBe(100)
      expect(segB?.elevation_profile?.[0]?.ele_m).toBe(200)
    })
  })

  it('discards an earlier result when the same segment is edited again', async () => {
    let resolveCall1!: (v: Array<{ dist_m: number; ele_m: number }>) => void
    let callCount = 0
    getElevationAtVerticesChunkedMock.mockImplementation(() => {
      callCount += 1
      if (callCount === 1)
        return new Promise(res => {
          resolveCall1 = res
        })
      // Call 2 resolves immediately with ele=777
      return Promise.resolve([
        { dist_m: 0, ele_m: 777 },
        { dist_m: 5000, ele_m: 780 },
      ])
    })

    const { result } = renderHook(() => useRoutePlanner(), { wrapper })
    await waitFor(() => expect(result.current.profile.status).toBe('ready'))

    const route = makeOffroadRoute('wp1', 'wp2')
    act(() => {
      result.current.loadRoute(route)
    })

    // First edit: triggers call 1 (in-flight, stale)
    act(() => {
      result.current.updateControlPoint({ from: 'wp1', to: 'wp2' }, 0, [47.01, 11.01])
    })

    // Second edit: triggers call 2 (resolves immediately with 777)
    act(() => {
      result.current.updateControlPoint({ from: 'wp1', to: 'wp2' }, 1, [47.09, 11.09])
    })

    // Wait for call 2 to land (ele=777)
    await waitFor(() => {
      const seg = result.current.segments.find(s => s.from_waypoint === 'wp1' && s.to_waypoint === 'wp2')
      return seg?.elevation_profile != null && seg.elevation_profile[0].ele_m === 777
    })

    // Now resolve the stale call 1 with ele=999
    act(() => {
      resolveCall1([
        { dist_m: 0, ele_m: 999 },
        { dist_m: 5000, ele_m: 999 },
      ])
    })

    // Allow microtasks to flush
    await act(async () => {
      await Promise.resolve()
    })

    const seg = result.current.segments.find(s => s.from_waypoint === 'wp1' && s.to_waypoint === 'wp2')
    expect(seg?.elevation_profile![0].ele_m).toBe(777)
    expect(seg?.elevation_profile![0].ele_m).not.toBe(999)
  })

  it('fillOffroadProfile segment-identity-check: segment replaced during fetch is skipped', async () => {
    // Edit seg (triggers DEM fetch, in-flight). While in-flight, loadRoute() replaces
    // all segments with new identities. When fetch resolves, identity check finds no
    // segment with the original from/to keys → result silently discarded.

    let resolveElev!: (v: Array<{ dist_m: number; ele_m: number }>) => void
    getElevationAtVerticesChunkedMock.mockImplementation(
      () =>
        new Promise(res => {
          resolveElev = res
        }),
    )

    const { result } = renderHook(() => useRoutePlanner(), { wrapper })
    await waitFor(() => expect(result.current.profile.status).toBe('ready'))

    const route = makeOffroadRoute('wp1', 'wp2')
    act(() => {
      result.current.loadRoute(route)
    })

    // Trigger in-flight DEM fetch
    act(() => {
      result.current.updateControlPoint({ from: 'wp1', to: 'wp2' }, 0, [47.01, 11.01])
    })

    // Wait until the DEM call has been initiated (resolver set)
    await waitFor(() => {
      expect(getElevationAtVerticesChunkedMock).toHaveBeenCalledTimes(1)
    })

    // Replace segments with a fresh loadRoute that uses different waypoint IDs
    const freshRoute = makeOffroadRoute('x1', 'x2')
    act(() => {
      result.current.loadRoute(freshRoute)
    })

    // Now resolve the stale DEM fetch
    act(() => {
      resolveElev([
        { dist_m: 0, ele_m: 888 },
        { dist_m: 5000, ele_m: 890 },
      ])
    })

    // Allow microtasks to flush
    await act(async () => {
      await Promise.resolve()
    })

    // The new route's segment (x1→x2) must not have been touched by the stale result.
    const seg = result.current.segments.find(s => s.from_waypoint === 'x1' && s.to_waypoint === 'x2')
    // elevation_profile may be null or already filled by its own DEM call.
    // The key assertion: the old segment (wp1→wp2) must not exist.
    const oldSeg = result.current.segments.find(s => s.from_waypoint === 'wp1' && s.to_waypoint === 'wp2')
    expect(oldSeg).toBeUndefined()
    // The new segment was not written with the stale ele_m=888
    if (seg?.elevation_profile != null && seg.elevation_profile.length > 0) {
      expect(seg.elevation_profile[0].ele_m).not.toBe(888)
    }
  })
})

// ── P6 null-initial-state + profile lifecycle tests ───────────────────────────
// Migrated from the flat hooks/useRoutePlanner.test.tsx (P6 block).

describe('useRoutePlanner (P6 null-initial-state)', () => {
  let qc: QueryClient

  beforeEach(async () => {
    qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    addToastMock.mockClear()
    localStorage.removeItem('skadia-routing-profile')

    const { getProfileDefaults, cacheServerDefaults } = await import('@/lib/routingProfiles')
    vi.mocked(getProfileDefaults).mockReturnValue(null)
    vi.mocked(cacheServerDefaults).mockReset()

    const { getProfileDefaults: fetchProfileDefaults } = await import('@/api/routes')
    // Loading a route can leave a one-shot mount response unconsumed.
    vi.mocked(fetchProfileDefaults).mockReset()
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

  it('starts with profile.status === loading before server fetch', () => {
    const { result } = renderHook(() => useRoutePlanner(), { wrapper })
    expect(result.current.profile.status).toBe('loading')
  })

  it('populates profile to ready after server fetch resolves', async () => {
    const { getProfileDefaults } = await import('@/lib/routingProfiles')
    const hikingProfile = { profile: 'hiking', uphill_cost: 7 } as any
    vi.mocked(getProfileDefaults).mockReturnValue(hikingProfile)

    const { result } = renderHook(() => useRoutePlanner(), { wrapper })
    await waitFor(() => {
      expect(result.current.profile.status).toBe('ready')
    })
    if (result.current.profile.status === 'ready') {
      expect(result.current.profile.name).toBe('hiking')
    }
  })

  it('shows error toast when mount-fetch fails; profile.status stays loading', async () => {
    const { getProfileDefaults: fetchProfileDefaults } = await import('@/api/routes')
    vi.mocked(fetchProfileDefaults).mockRejectedValueOnce(new Error('network'))

    const { result } = renderHook(() => useRoutePlanner(), { wrapper })

    await waitFor(() => {
      expect(addToastMock).toHaveBeenCalledWith(
        expect.objectContaining({
          type: 'error',
          title: expect.stringContaining('Profil-Defaults'),
        }),
      )
    })
    expect(result.current.profile.status).toBe('loading')
  })

  it('addWaypoint before mount-fetch resolves does not crash (profile still loading)', async () => {
    let resolveMount: (v: any) => void
    const mountPromise = new Promise<any>(r => {
      resolveMount = r
    })
    const { getProfileDefaults: fetchProfileDefaults } = await import('@/api/routes')
    vi.mocked(fetchProfileDefaults).mockImplementationOnce(() => mountPromise)

    const { result } = renderHook(() => useRoutePlanner(), { wrapper })
    expect(result.current.profile.status).toBe('loading')

    await act(async () => {
      await result.current.addWaypoint([47.0, 11.0])
    })

    expect(result.current.waypoints.length).toBeGreaterThan(0)

    await act(async () => {
      resolveMount({ profile: 'hiking', uphill_cost: 7 })
      await new Promise(r => setTimeout(r, 0))
    })
  })

  it('loadSuggestion setzt 2 Waypoints + 1 Segment mit voller Geometrie', async () => {
    const { getProfileDefaults } = await import('@/lib/routingProfiles')
    const hikingProfile = { profile: 'hiking', uphill_cost: 7 } as any
    vi.mocked(getProfileDefaults).mockReturnValue(hikingProfile)

    const { result } = renderHook(() => useRoutePlanner(), { wrapper })

    await waitFor(() => {
      expect(result.current.profile.status).toBe('ready')
    })

    const fakeSuggestion = makeFakeSuggestion({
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
                [12.02, 49.0, 505],
                [12.0, 49.0, 500],
              ],
            },
            properties: {},
          },
        ],
      },
    })

    act(() => {
      result.current.loadSuggestion(fakeSuggestion)
    })

    expect(result.current.waypoints).toHaveLength(2)
    expect(result.current.waypoints[0].latlng[0]).toBeCloseTo(49.0)
    expect(result.current.waypoints[0].latlng[1]).toBeCloseTo(12.0)
    expect(result.current.waypoints[1].latlng[0]).toBeCloseTo(49.0)
    expect(result.current.waypoints[1].latlng[1]).toBeCloseTo(12.0)

    expect(result.current.segments).toHaveLength(1)
    expect(result.current.segments[0].distance_m).toBe(11700)
    expect(result.current.segments[0].elevation_gain).toBe(208)
    expect(result.current.segments[0].elevation_loss).toBe(208)
    expect(result.current.segments[0].geometry?.coordinates).toHaveLength(4)
  })

  it('loadRouteDraft uebernimmt volle Segment-Geometrie ohne gespeicherte Route zu binden', async () => {
    const { getProfileDefaults } = await import('@/lib/routingProfiles')
    vi.mocked(getProfileDefaults).mockReturnValue({ profile: 'hiking', uphill_cost: 7 } as any)

    const { result } = renderHook(() => useRoutePlanner(), { wrapper })

    await waitFor(() => {
      expect(result.current.profile.status).toBe('ready')
    })

    const coords = [
      [12.0, 49.0, 500],
      [12.01, 49.01, 510],
      [12.02, 49.0, 505],
      [12.0, 49.0, 500],
    ]
    const draft = makeTestRoute({
      id: 'activity-draft',
      waypoints: [
        { id: 'start', latlng: [49.0, 12.0], type: 'start' },
        { id: 'end', latlng: [49.0, 12.0], type: 'end' },
      ],
      segments: [
        {
          from_waypoint: 'start',
          to_waypoint: 'end',
          mode: 'routed',
          geometry: { type: 'LineString', coordinates: coords },
          control_points: [],
          smooth: false,
          distance_m: 1234,
          elevation_gain: 56,
          elevation_loss: 34,
        },
      ],
      total_distance_m: 1234,
      total_elevation_gain: 56,
      total_elevation_loss: 34,
    })

    act(() => {
      result.current.loadRouteDraft(draft)
    })

    expect(result.current.editingRouteId).toBeNull()
    expect(result.current.waypoints).toHaveLength(2)
    expect(result.current.segments).toHaveLength(1)
    expect(result.current.segments[0].geometry?.coordinates).toEqual(coords)
    expect(result.current.totals.distance_m).toBe(1234)
  })

  it('loadRoute rekonstruiert alte GeoJSON-only Routen fuer den Planer', async () => {
    const { getProfileDefaults } = await import('@/lib/routingProfiles')
    vi.mocked(getProfileDefaults).mockReturnValue({ profile: 'hiking', uphill_cost: 7 } as any)
    computeInternalRouteMock.mockResolvedValueOnce({
      type: 'FeatureCollection',
      features: [
        {
          type: 'Feature',
          geometry: {
            type: 'LineString',
            coordinates: [
              [12.0, 49.0, 500],
              [12.02, 49.01, 530],
              [12.04, 49.0, 510],
            ],
          },
          properties: {
            distance_m: 4321,
            ascent_m: 123,
            descent_m: 45,
            forest_pct: 0.4,
            protected_pct: 0.1,
            sac_ranges: { T2: [{ from: 0, to: 2 }] },
            segments: [{ from_idx: 0, to_idx: 2, highway: 'track', surface: 'gravel' }],
            elevation_profile: [
              { dist_m: 0, ele_m: 500 },
              { dist_m: 4321, ele_m: 510 },
            ],
          },
        },
      ],
    })

    const { result } = renderHook(() => useRoutePlanner(), { wrapper })

    await waitFor(() => {
      expect(result.current.profile.status).toBe('ready')
    })

    const coords = [
      [12.0, 49.0, 500],
      [12.02, 49.01, 530],
      [12.04, 49.0, 510],
    ]
    const legacyRoute = makeTestRoute({
      id: 'legacy-geojson-route',
      waypoints: [],
      segments: [],
      geometry_geojson: JSON.stringify({ type: 'LineString', coordinates: coords }),
      total_distance_m: 4321,
      total_elevation_gain: 123,
      total_elevation_loss: 45,
      route_schema_version: 1,
    })

    act(() => {
      result.current.loadRoute(legacyRoute)
    })

    expect(result.current.editingRouteId).toBe('legacy-geojson-route')
    expect(result.current.waypoints).toHaveLength(2)
    expect(result.current.waypoints[0].type).toBe('start')
    expect(result.current.waypoints[0].latlng).toEqual([49.0, 12.0])
    expect(result.current.waypoints[1].type).toBe('end')
    expect(result.current.waypoints[1].latlng).toEqual([49.0, 12.04])
    expect(result.current.segments).toHaveLength(1)
    expect(result.current.segments[0]).toMatchObject({
      mode: 'routed',
      distance_m: 4321,
      elevation_gain: 123,
      elevation_loss: 45,
    })
    expect(result.current.segments[0].geometry?.coordinates).toEqual(coords)

    await waitFor(() => {
      expect(result.current.routeStats?.forest_pct).toBe(0.4)
    })
    expect(computeInternalRouteMock).toHaveBeenCalledWith(
      [49.0, 12.0],
      [49.0, 12.04],
      expect.objectContaining({ profile: 'hiking' }),
      [[49.01, 12.02]],
    )
    expect(result.current.segments[0].sub_segments).toEqual([
      { from_idx: 0, to_idx: 2, highway: 'track', surface: 'gravel' },
    ])
    expect(result.current.routeStats?.sac_ranges).toEqual({ T2: [{ from: 0, to: 2 }] })
    expect(result.current.lazyFillPendingSave).toBe(true)
  })

  it('Profilwechsel behaelt geladene Route sichtbar waehrend Neuberechnung laeuft', async () => {
    const { getProfileDefaults } = await import('@/lib/routingProfiles')
    vi.mocked(getProfileDefaults).mockReturnValue({ profile: 'hiking', uphill_cost: 7 } as any)

    let resolveRoute!: (value: GeoJSON.FeatureCollection) => void
    computeInternalRouteMock.mockImplementationOnce(
      () =>
        new Promise(resolve => {
          resolveRoute = resolve
        }),
    )

    const route = makeTestRoute()
    const { result } = renderHook(() => useRoutePlanner(), { wrapper })

    await waitFor(() => {
      expect(result.current.profile.status).toBe('ready')
    })

    act(() => {
      result.current.loadRoute(route)
    })
    expect(result.current.segments).toHaveLength(1)

    const readyProfile = result.current.profile
    if (readyProfile.status !== 'ready') {
      throw new Error('profile defaults not ready')
    }
    await act(async () => {
      void readyProfile.setAndRecalculate({ profile: 'mtb', uphill_cost: 4 } as any)
    })

    expect(result.current.isCalculating).toBe(true)
    expect(result.current.segments).toHaveLength(1)
    expect(result.current.segments[0].geometry?.coordinates).toEqual(route.segments[0].geometry?.coordinates)

    await act(async () => {
      resolveRoute({
        type: 'FeatureCollection',
        features: [
          {
            type: 'Feature',
            geometry: {
              type: 'LineString',
              coordinates: [
                [11, 47, 500],
                [11.2, 47.2, 520],
              ],
            },
            properties: { distance_m: 5000, ascent_m: 100, descent_m: 20 },
          },
        ],
      })
    })

    await waitFor(() => {
      expect(result.current.isCalculating).toBe(false)
    })
    expect(result.current.segments).toHaveLength(1)
    expect(result.current.segments[0].distance_m).toBe(5000)
  })

  it('mount-fetch does not overwrite profileConfig set by loadRoute', async () => {
    let resolveMountFetch!: (v: any) => void
    const mountFetchPromise = new Promise<any>(r => {
      resolveMountFetch = r
    })

    const { getProfileDefaults: fetchProfileDefaults } = await import('@/api/routes')
    vi.mocked(fetchProfileDefaults).mockReturnValueOnce(mountFetchPromise)

    const mtbProfileConfig = { profile: 'mtb', uphill_cost: 5 } as any
    const { getProfileDefaults } = await import('@/lib/routingProfiles')
    vi.mocked(getProfileDefaults).mockImplementation((name: string) => {
      if (name === 'mtb') return mtbProfileConfig
      return null
    })

    const { result } = renderHook(() => useRoutePlanner(), { wrapper })
    expect(result.current.profile.status).toBe('loading')

    act(() => {
      result.current.loadRoute({
        id: 'route-1',
        profile: 'mtb',
        sport_type: 'mountain_biking',
        waypoints: [],
        segments: [],
        total_distance_m: 0,
        total_elevation_gain: 0,
        total_elevation_loss: 0,
        name: 'Test Route',
        created_at: '',
        updated_at: '',
      } as any)
    })

    expect(result.current.profile.status).toBe('ready')
    if (result.current.profile.status === 'ready') {
      expect(result.current.profile.name).toBe('mtb')
    }

    await act(async () => {
      resolveMountFetch({ profile: 'hiking', uphill_cost: 7 })
      await new Promise(r => setTimeout(r, 0))
    })

    expect(result.current.profile.status).toBe('ready')
    if (result.current.profile.status === 'ready') {
      expect(result.current.profile.name).toBe('mtb')
    }
  })

  it('loadSuggestion setzt scalePin auf null zurück (I3-Invariant)', async () => {
    const { getProfileDefaults } = await import('@/lib/routingProfiles')
    vi.mocked(getProfileDefaults).mockReturnValue({ profile: 'hiking', uphill_cost: 7 } as any)

    const { result } = renderHook(() => useRoutePlanner(), { wrapper })
    await waitFor(() => {
      expect(result.current.profile.status).toBe('ready')
    })

    act(() => {
      result.current.togglePin('sac')
    })
    expect(result.current.scalePin).toBe('sac')

    act(() => {
      result.current.loadSuggestion(makeFakeSuggestion())
    })
    expect(result.current.scalePin).toBeNull()
  })

  it('recalculateAll setzt scalePin auf null zurück', async () => {
    const { getProfileDefaults } = await import('@/lib/routingProfiles')
    vi.mocked(getProfileDefaults).mockReturnValue({ profile: 'hiking', uphill_cost: 7 } as any)

    const { result } = renderHook(() => useRoutePlanner(), { wrapper })
    await waitFor(() => {
      expect(result.current.profile.status).toBe('ready')
    })

    act(() => {
      result.current.togglePin('mtb')
    })
    expect(result.current.scalePin).toBe('mtb')

    await act(async () => {
      if (result.current.profile.status === 'ready') {
        await result.current.profile.recalculate()
      }
    })
    expect(result.current.scalePin).toBeNull()
  })

  it('loadRoute (cache-hit) setzt scalePin auf null zurück', async () => {
    const { getProfileDefaults } = await import('@/lib/routingProfiles')
    const hikingProfile = { profile: 'hiking', uphill_cost: 7 } as any
    vi.mocked(getProfileDefaults).mockReturnValue(hikingProfile)

    const { result } = renderHook(() => useRoutePlanner(), { wrapper })
    await waitFor(() => {
      expect(result.current.profile.status).toBe('ready')
    })

    act(() => {
      result.current.togglePin('vf')
    })
    expect(result.current.scalePin).toBe('vf')

    act(() => {
      result.current.loadRoute({
        id: 'route-cache-hit',
        profile: 'hiking',
        sport_type: 'hiking',
        waypoints: [],
        segments: [],
        total_distance_m: 0,
        total_elevation_gain: 0,
        total_elevation_loss: 0,
        name: 'Cache-Hit Route',
        created_at: '',
        updated_at: '',
      } as any)
    })
    expect(result.current.scalePin).toBeNull()
  })

  it('loadRoute (cache-miss) setzt scalePin auf null zurück', async () => {
    const { getProfileDefaults } = await import('@/lib/routingProfiles')
    vi.mocked(getProfileDefaults).mockReturnValue(null)

    const { getProfileDefaults: fetchProfileDefaults } = await import('@/api/routes')
    vi.mocked(fetchProfileDefaults).mockResolvedValue({ profile: 'hiking', uphill_cost: 7 } as any)

    const { result } = renderHook(() => useRoutePlanner(), { wrapper })

    act(() => {
      result.current.togglePin('sac')
    })
    expect(result.current.scalePin).toBe('sac')

    act(() => {
      result.current.loadRoute({
        id: 'route-cache-miss',
        profile: 'hiking',
        sport_type: 'hiking',
        waypoints: [],
        segments: [],
        total_distance_m: 0,
        total_elevation_gain: 0,
        total_elevation_loss: 0,
        name: 'Cache-Miss Route',
        created_at: '',
        updated_at: '',
      } as any)
    })
    expect(result.current.scalePin).toBeNull()
  })

  it('loadRoute leitet heutige Defaults fuer Legacy-Profil outdoor aus der Sportart ab', async () => {
    const { getProfileDefaults, cacheServerDefaults } = await import('@/lib/routingProfiles')
    vi.mocked(getProfileDefaults).mockImplementation((profile: string) => ({ profile, uphill_cost: 7 }) as any)

    const { getProfileDefaults: fetchProfileDefaults } = await import('@/api/routes')
    vi.mocked(fetchProfileDefaults).mockResolvedValue({ profile: 'mtb', uphill_cost: 5 } as any)

    const { result } = renderHook(() => useRoutePlanner(), { wrapper })
    await waitFor(() => {
      expect(result.current.profile.status).toBe('ready')
    })

    vi.mocked(fetchProfileDefaults).mockClear()
    vi.mocked(cacheServerDefaults).mockClear()
    vi.mocked(getProfileDefaults).mockReturnValue(null)

    act(() => {
      result.current.loadRoute({
        id: 'legacy-outdoor-route',
        profile: 'outdoor',
        sport_type: 'cycling',
        sub_type: 'mountain',
        waypoints: [],
        segments: [],
        total_distance_m: 0,
        total_elevation_gain: 0,
        total_elevation_loss: 0,
        name: 'Legacy Outdoor Route',
        route_schema_version: 1,
        created_at: '',
        updated_at: '',
      } as any)
    })

    await waitFor(() => {
      expect(fetchProfileDefaults).toHaveBeenCalledWith('mtb')
    })
    expect(fetchProfileDefaults).not.toHaveBeenCalledWith('outdoor')
    expect(cacheServerDefaults).toHaveBeenCalledWith('mtb', expect.objectContaining({ profile: 'mtb' }))
    expect(addToastMock).not.toHaveBeenCalledWith(
      expect.objectContaining({
        title: 'Profil-Defaults konnten nicht geladen werden',
      }),
    )
  })

  it('forceMigrateAndSave saves a loaded pre-T0 route with schema version 1', async () => {
    const { getProfileDefaults } = await import('@/lib/routingProfiles')
    vi.mocked(getProfileDefaults).mockReturnValue({ profile: 'hiking', uphill_cost: 7 } as any)
    const { updateRoute } = await import('@/api/routes')

    const { result } = renderHook(() => useRoutePlanner(), { wrapper })
    await waitFor(() => {
      expect(result.current.profile.status).toBe('ready')
    })

    const route: PlannedRoute = {
      id: 'route-pre-t0',
      name: 'Alte Route',
      profile: 'hiking',
      sport_type: 'hiking',
      waypoints: [
        { id: 'a', latlng: [47, 11] as [number, number], type: 'start' as const },
        { id: 'b', latlng: [47.1, 11.1] as [number, number], type: 'end' as const },
      ],
      segments: [
        {
          from_waypoint: 'a',
          to_waypoint: 'b',
          mode: 'routed' as const,
          geometry: {
            type: 'LineString' as const,
            coordinates: [
              [11, 47],
              [11.1, 47.1],
            ],
          },
          control_points: [],
          smooth: true,
          distance_m: 100,
          elevation_gain: 10,
          elevation_loss: 0,
          elevation_profile: [
            { dist_m: 0, ele_m: 100 },
            { dist_m: 100, ele_m: 110 },
          ],
        },
      ],
      elevation_profile: [
        { dist_m: 0, ele_m: 100 },
        { dist_m: 100, ele_m: 110 },
      ],
      time_override: false,
      auto_tag: false,
      route_schema_version: 0,
      photos: [],
      tags: [],
      created_at: '2026-04-27T00:00:00Z',
      updated_at: '2026-04-27T00:00:00Z',
    }

    act(() => {
      result.current.loadRoute(route)
    })
    expect(result.current.routeSchemaVersion).toBe(0)

    await act(async () => {
      await result.current.forceMigrateAndSave()
    })

    expect(updateRoute).toHaveBeenCalledWith(
      'route-pre-t0',
      expect.objectContaining({
        route_schema_version: 1,
      }),
    )
    await waitFor(() => {
      expect(result.current.routeSchemaVersion).toBe(1)
    })
  })

  it('skips profile-defaults hydration, suppresses error toast, and keeps BRouter planning/saving operational when badrouter is unavailable', async () => {
    const routesMod = await import('@/api/routes')
    const { getCapabilities, getProfileDefaults: fetchProfileDefaults } = routesMod
    vi.mocked(fetchProfileDefaults).mockClear()
    const computeRouteSpy = vi.spyOn(routesMod, 'computeRoute').mockResolvedValue({
      type: 'FeatureCollection',
      features: [
        {
          type: 'Feature',
          geometry: {
            type: 'LineString',
            coordinates: [
              [11.0, 47.0],
              [11.1, 47.1],
            ],
          },
          properties: { distance_m: 1200, elevation_gain: 50, elevation_loss: 20 },
        },
      ],
    } as any)
    const createRouteSpy = vi.spyOn(routesMod, 'createRoute').mockResolvedValue({
      id: 'brouter-saved-1',
      name: 'BRouter Route',
      profile: 'hiking',
      sport_type: 'hiking',
      waypoints: [],
      segments: [],
      routing_engine: 'brouter',
      created_at: '',
      updated_at: '',
    } as any)
    vi.mocked(getCapabilities).mockResolvedValueOnce({
      routing: true,
      brouter: true,
      badrouter: false,
      offline_map: false,
      surface_enrichment: false,
      dem_correction: false,
      isochrone: false,
      route_suggestion: false,
      ml_service: false,
      import_path_enabled: false,
      features: {
        routing: { configured: true, available: true },
        brouter: { configured: true, available: true },
        badrouter: { configured: true, available: false, reason: 'missing_artifacts' },
        route_suggestion: { configured: true, available: false, reason: 'missing_artifacts' },
      },
    } as any)

    try {
      const { result } = renderHook(() => useRoutePlanner(), { wrapper })

      await waitFor(() => {
        expect(result.current.routingEngine).toBe('brouter')
        expect(result.current.profile.status).toBe('ready')
      })

      // BRouter waypoint planning + saving must work without BadRouter profile defaults.
      await act(async () => {
        result.current.addWaypoint([47.0, 11.0])
        result.current.addWaypoint([47.1, 11.1])
      })
      await waitFor(() => {
        expect(computeRouteSpy).toHaveBeenCalled()
        expect(result.current.segments).toHaveLength(1)
      })

      const readyProfile = result.current.profile
      expect(readyProfile.status).toBe('ready')
      if (readyProfile.status === 'ready') {
        await act(async () => {
          await readyProfile.saveRouteAsync({ name: 'BRouter Route' })
        })
      }
      expect(createRouteSpy).toHaveBeenCalledWith(
        expect.objectContaining({
          name: 'BRouter Route',
          routing_engine: 'brouter',
        }),
      )

      // Also verify loadRoute and loadRouteDraft preserve loaded profile name and skip BadRouter fetch.
      act(() => {
        result.current.loadRoute({
          id: 'route-core-1',
          profile: 'mtb',
          sport_type: 'mountain_biking',
          waypoints: [],
          segments: [],
          total_distance_m: 0,
          total_elevation_gain: 0,
          total_elevation_loss: 0,
          name: 'Core Route',
          created_at: '',
          updated_at: '',
        } as any)
      })
      expect(result.current.profile.status).toBe('ready')
      if (result.current.profile.status === 'ready') {
        expect(result.current.profile.name).toBe('mtb')
      }

      act(() => {
        result.current.loadRouteDraft({
          id: 'route-core-2',
          profile: 'road',
          sport_type: 'cycling',
          waypoints: [],
          segments: [],
          total_distance_m: 0,
          total_elevation_gain: 0,
          total_elevation_loss: 0,
          name: 'Core Draft Route',
          created_at: '',
          updated_at: '',
        } as any)
      })
      if (result.current.profile.status === 'ready') {
        expect(result.current.profile.name).toBe('road')
      }

      expect(fetchProfileDefaults).not.toHaveBeenCalled()
      expect(addToastMock).not.toHaveBeenCalled()
    } finally {
      computeRouteSpy.mockRestore()
      createRouteSpy.mockRestore()
    }
  })

  it('does not overwrite loaded route profile or trigger recalculateAll when badrouter transitions false -> true', async () => {
    const { getCapabilities, getProfileDefaults: fetchProfileDefaults } = await import('@/api/routes')
    localStorage.setItem('skadia-routing-profile', 'hiking')
    vi.mocked(fetchProfileDefaults).mockClear()
    computeInternalRouteMock.mockClear()
    vi.mocked(getCapabilities)
      .mockResolvedValueOnce({
        routing: true,
        brouter: true,
        badrouter: false,
        features: {
          routing: { configured: true, available: true },
          brouter: { configured: true, available: true },
          badrouter: { configured: true, available: false, reason: 'missing_artifacts' },
        },
      } as any)
      .mockResolvedValueOnce({
        routing: true,
        brouter: true,
        badrouter: true,
        features: {
          routing: { configured: true, available: true },
          brouter: { configured: true, available: true },
          badrouter: { configured: true, available: true },
        },
      } as any)

    const { result } = renderHook(() => useRoutePlanner(), { wrapper })

    await waitFor(() => {
      expect(result.current.routingEngine).toBe('brouter')
    })

    act(() => {
      result.current.loadRoute({
        id: 'route-mtb-saved',
        profile: 'mtb',
        sport_type: 'mountain_biking',
        routing_engine: 'badrouter',
        waypoints: [
          { id: 'w1', latlng: [47.0, 11.0], type: 'start' },
          { id: 'w2', latlng: [47.1, 11.1], type: 'end' },
        ],
        segments: [
          {
            from_waypoint: 'w1',
            to_waypoint: 'w2',
            mode: 'routed',
            geometry: {
              type: 'LineString',
              coordinates: [
                [11.0, 47.0],
                [11.1, 47.1],
              ],
            },
            control_points: [],
            smooth: true,
            distance_m: 1500,
            elevation_gain: 80,
            elevation_loss: 20,
          },
        ],
        total_distance_m: 1500,
        total_elevation_gain: 80,
        total_elevation_loss: 20,
        name: 'Saved MTB Route',
        created_at: '',
        updated_at: '',
      } as any)
    })

    // Simulate capabilities refetch transitioning badrouter false -> true
    await act(async () => {
      await qc.invalidateQueries({ queryKey: ['capabilities'] })
    })

    await waitFor(() => {
      expect(getCapabilities).toHaveBeenCalledTimes(2)
    })

    expect(result.current.profile.status).toBe('ready')
    if (result.current.profile.status === 'ready') {
      expect(result.current.profile.name).toBe('mtb')
    }
    expect(fetchProfileDefaults).not.toHaveBeenCalled()
    expect(computeInternalRouteMock).not.toHaveBeenCalled()
  })

  it('treats 503 feature_unavailable from profile-defaults gracefully without error toast or clearing stored profile', async () => {
    const { ApiError } = await import('@/api/client')
    const { getProfileDefaults: fetchProfileDefaults } = await import('@/api/routes')
    localStorage.setItem('skadia-routing-profile', 'mtb')
    vi.mocked(fetchProfileDefaults).mockClear()
    const unavailableErr = new ApiError(503, '{"code":"feature_unavailable"}', {
      status: 503,
      code: 'feature_unavailable',
      detail: 'feature badrouter is unavailable: missing_artifacts',
    })
    vi.mocked(fetchProfileDefaults).mockRejectedValueOnce(unavailableErr).mockRejectedValueOnce(unavailableErr)

    try {
      const { result } = renderHook(() => useRoutePlanner(), { wrapper })

      await waitFor(() => {
        expect(fetchProfileDefaults).toHaveBeenCalledWith('mtb')
        expect(result.current.profile.status).toBe('ready')
      })

      act(() => {
        result.current.loadRoute({
          id: 'route-503-race',
          profile: 'hiking',
          sport_type: 'hiking',
          waypoints: [],
          segments: [],
          total_distance_m: 0,
          total_elevation_gain: 0,
          total_elevation_loss: 0,
          name: 'Race Route',
          created_at: '',
          updated_at: '',
        } as any)
      })

      await waitFor(() => {
        expect(fetchProfileDefaults).toHaveBeenCalledWith('hiking')
      })

      expect(addToastMock).not.toHaveBeenCalled()
      expect(localStorage.getItem('skadia-routing-profile')).toBe('mtb')
    } finally {
      localStorage.removeItem('skadia-routing-profile')
      vi.mocked(fetchProfileDefaults).mockResolvedValue({
        profile: 'hiking',
        uphill_cost: 7,
      } as any)
    }
  })
})

// ── Routing failures: top-level status of both routing endpoints ─────────────

describe('routingFailureOf', () => {
  const line = {
    type: 'FeatureCollection',
    features: [
      {
        type: 'Feature',
        geometry: {
          type: 'LineString',
          coordinates: [
            [11.0, 47.0],
            [11.1, 47.1],
          ],
        },
        properties: {},
      },
    ],
  }

  it('returns null for a route with a line', () => {
    expect(routingFailureOf(line)).toBeNull()
  })

  it.each(['no_route', 'brouter_unavailable', 'timeout', 'error'] as const)('reads top-level status %s', status => {
    expect(routingFailureOf({ status, error: 'diagnostic text' })).toEqual({ status, pointIndices: [] })
  })

  it('reads no_data with the request indices of the points without data', () => {
    expect(routingFailureOf({ status: 'no_data', error: 'x', waypoints: [0, 2] })).toEqual({
      status: 'no_data',
      pointIndices: [0, 2],
    })
  })

  it('drops indices that are not non-negative integers', () => {
    expect(routingFailureOf({ status: 'no_data', waypoints: [1, -1, 1.5, '2', null] })).toEqual({
      status: 'no_data',
      pointIndices: [1],
    })
  })

  it('ignores waypoints on other statuses', () => {
    expect(routingFailureOf({ status: 'no_route', waypoints: [0] })).toEqual({ status: 'no_route', pointIndices: [] })
  })

  it('treats an unknown status as error', () => {
    expect(routingFailureOf({ status: 'something_new' })).toEqual({ status: 'error', pointIndices: [] })
  })

  it('reads a status on the first feature', () => {
    expect(routingFailureOf({ type: 'FeatureCollection', features: [{ properties: { status: 'no_route' } }] })).toEqual(
      { status: 'no_route', pointIndices: [] },
    )
  })

  it('treats an answer without a usable line as error', () => {
    expect(routingFailureOf({ type: 'FeatureCollection', features: [] })).toEqual({ status: 'error', pointIndices: [] })
    expect(routingFailureOf({})).toEqual({ status: 'error', pointIndices: [] })
    expect(routingFailureOf(null)).toEqual({ status: 'error', pointIndices: [] })
    expect(
      routingFailureOf({
        type: 'FeatureCollection',
        features: [{ type: 'Feature', geometry: { type: 'LineString', coordinates: [[11, 47]] }, properties: {} }],
      }),
    ).toEqual({ status: 'error', pointIndices: [] })
  })
})

describe('useRoutePlanner routing failures', () => {
  let qc: QueryClient

  const okRoute = (coords: number[][]) => ({
    type: 'FeatureCollection',
    features: [
      {
        type: 'Feature',
        geometry: { type: 'LineString', coordinates: coords },
        properties: { distance_m: 1000, ascent_m: 10, descent_m: 5 },
      },
    ],
  })

  beforeEach(async () => {
    qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    addToastMock.mockClear()
    localStorage.removeItem('skadia-routing-profile')
    clearMigrationCache()
    getElevationAtVerticesChunkedMock.mockResolvedValue([])
    computeInternalRouteMock.mockReset()

    const { getProfileDefaults, cacheServerDefaults } = await import('@/lib/routingProfiles')
    vi.mocked(getProfileDefaults).mockReturnValue({ profile: 'hiking', uphill_cost: 7 } as any)
    vi.mocked(cacheServerDefaults).mockReset()

    const { getProfileDefaults: fetchProfileDefaults } = await import('@/api/routes')
    vi.mocked(fetchProfileDefaults).mockResolvedValue({ profile: 'hiking', uphill_cost: 7 } as any)
  })

  const wrapper = ({ children }: { children: React.ReactNode }) => (
    <ToastProvider>
      <QueryClientProvider client={qc}>{children}</QueryClientProvider>
    </ToastProvider>
  )

  async function renderReady() {
    const hook = renderHook(() => useRoutePlanner(), { wrapper })
    await waitFor(() => {
      expect(hook.result.current.profile.status).toBe('ready')
    })
    return hook
  }

  async function addTwoWaypoints(result: { current: ReturnType<typeof useRoutePlanner> }) {
    await act(async () => {
      await result.current.addWaypoint([47.0, 11.0])
    })
    await act(async () => {
      await result.current.addWaypoint([47.1, 11.1])
    })
    await waitFor(() => {
      expect(result.current.isCalculating).toBe(false)
      expect(result.current.calculationError).not.toBeNull()
    })
  }

  it.each(['no_route', 'timeout', 'error'] as const)(
    'built-in router: top-level %s stores no segment and reports the failed segment',
    async status => {
      computeInternalRouteMock.mockResolvedValue({ status, error: 'diagnostic text' })
      const { result } = await renderReady()
      await addTwoWaypoints(result)

      const [a, b] = result.current.waypoints
      expect(result.current.segments).toHaveLength(0)
      expect(result.current.calculationError).toEqual<RouteCalculationError>({
        kind: 'routing',
        status,
        engine: 'badrouter',
        source: 'segment',
        fromWaypointId: a.id,
        toWaypointId: b.id,
        noDataWaypointIds: [],
        noDataPoints: [],
        segments: [{ fromWaypointId: a.id, toWaypointId: b.id, noDataWaypointIds: [], noDataPoints: [] }],
      })
    },
  )

  it('built-in router: no_data names the waypoints without routing data', async () => {
    computeInternalRouteMock.mockResolvedValue({ status: 'no_data', error: 'x', waypoints: [1] })
    const { result } = await renderReady()
    await addTwoWaypoints(result)

    const [, b] = result.current.waypoints
    expect(result.current.segments).toHaveLength(0)
    expect(result.current.calculationError).toMatchObject({
      kind: 'routing',
      status: 'no_data',
      noDataWaypointIds: [b.id],
      noDataPoints: [[47.1, 11.1]],
    })
  })

  describe('several segments without routing data', () => {
    // A → B and C → D find no data (at B and at C, far apart); B → C routes.
    async function recalculateWithTwoGaps() {
      const { result } = await renderReady()
      computeInternalRouteMock.mockResolvedValue(
        okRoute([
          [11.0, 47.0],
          [11.1, 47.1],
        ]),
      )
      for (const point of [
        [47.0, 11.0],
        [47.1, 11.1],
        [-30.0, 150.0],
        [-30.1, 150.1],
      ] as [number, number][]) {
        await act(async () => {
          await result.current.addWaypoint(point)
        })
      }
      await waitFor(() => {
        expect(result.current.segments).toHaveLength(3)
        expect(result.current.isCalculating).toBe(false)
      })
      const waypoints = result.current.waypoints

      computeInternalRouteMock.mockReset()
      computeInternalRouteMock.mockImplementation(async (from: [number, number]) => {
        if (from[0] === 47.0) return { status: 'no_data', error: 'x', waypoints: [1] }
        if (from[0] === -30.0) return { status: 'no_data', error: 'x', waypoints: [0] }
        return okRoute([
          [11.1, 47.1],
          [150.0, -30.0],
        ])
      })
      const profile = result.current.profile
      if (profile.status !== 'ready') throw new Error('profile not ready')
      await act(async () => {
        await profile.recalculate()
      })
      return { result, waypoints }
    }

    it('names the places of every failed segment of one calculation', async () => {
      const { result, waypoints } = await recalculateWithTwoGaps()
      const [, b, c, d] = waypoints

      const error = result.current.calculationError
      expect(error).toMatchObject({
        kind: 'routing',
        status: 'no_data',
        // The latest failed segment names the error, the points are all of them.
        fromWaypointId: c.id,
        toWaypointId: d.id,
        noDataWaypointIds: [b.id, c.id],
        noDataPoints: [
          [47.1, 11.1],
          [-30.0, 150.0],
        ],
      })
      expect(error?.kind === 'routing' ? error.segments : []).toHaveLength(2)
    })

    it('drops the places of a segment whose waypoint was removed', async () => {
      const { result, waypoints } = await recalculateWithTwoGaps()
      const [a, , c, d] = waypoints

      act(() => {
        result.current.removeWaypoint(a.id)
      })

      expect(result.current.calculationError).toMatchObject({
        status: 'no_data',
        fromWaypointId: c.id,
        toWaypointId: d.id,
        noDataPoints: [[-30.0, 150.0]],
      })
    })
  })

  it('built-in router: a thrown request reports a general error', async () => {
    computeInternalRouteMock.mockRejectedValue(new Error('HTTP 500'))
    const { result } = await renderReady()
    await addTwoWaypoints(result)

    expect(result.current.segments).toHaveLength(0)
    expect(result.current.calculationError).toMatchObject({ kind: 'routing', status: 'error', source: 'segment' })
  })

  it.each([
    [{ status: 'brouter_unavailable', error: 'x' }, 'brouter_unavailable', []],
    [{ status: 'no_route', error: 'x' }, 'no_route', []],
    [{ status: 'no_data', error: 'x', waypoints: [0, 1] }, 'no_data', [0, 1]],
  ] as const)('BRouter: top-level %j is a failure', async (answer, status, noDataIdx) => {
    const routesMod = await import('@/api/routes')
    const computeRouteSpy = vi.spyOn(routesMod, 'computeRoute').mockResolvedValue(answer as any)
    try {
      const { result } = await renderReady()
      await act(async () => {
        await result.current.setRoutingEngine('brouter')
      })
      await addTwoWaypoints(result)

      expect(computeRouteSpy).toHaveBeenCalledWith(
        [
          [47.0, 11.0],
          [47.1, 11.1],
        ],
        expect.any(String),
      )
      const wps = result.current.waypoints
      expect(result.current.segments).toHaveLength(0)
      expect(result.current.calculationError).toMatchObject({
        kind: 'routing',
        status,
        engine: 'brouter',
        source: 'segment',
        noDataWaypointIds: noDataIdx.map(i => wps[i].id),
        noDataPoints: noDataIdx.map(i => wps[i].latlng),
      })
    } finally {
      computeRouteSpy.mockRestore()
    }
  })

  it('removes the old line when a moved waypoint cannot be routed and keeps the failure while computing the next', async () => {
    const { result } = await renderReady()
    computeInternalRouteMock.mockResolvedValue(
      okRoute([
        [11.0, 47.0],
        [11.1, 47.1],
      ]),
    )
    await act(async () => {
      await result.current.addWaypoint([47.0, 11.0])
    })
    await act(async () => {
      await result.current.addWaypoint([47.1, 11.1])
    })
    await act(async () => {
      await result.current.addWaypoint([47.2, 11.2])
    })
    await waitFor(() => {
      expect(result.current.segments).toHaveLength(2)
    })
    const [a, b, c] = result.current.waypoints
    const before = result.current.segments

    // Moving the middle waypoint: the first segment fails, the second succeeds.
    computeInternalRouteMock.mockReset()
    computeInternalRouteMock.mockResolvedValueOnce({ status: 'no_route', error: 'x' }).mockResolvedValueOnce(
      okRoute([
        [11.15, 47.15],
        [11.2, 47.2],
      ]),
    )
    await act(async () => {
      await result.current.moveWaypoint(b.id, [47.15, 11.15])
    })
    await waitFor(() => {
      expect(computeInternalRouteMock).toHaveBeenCalledTimes(2)
      expect(result.current.isCalculating).toBe(false)
    })

    expect(result.current.calculationError).toMatchObject({
      status: 'no_route',
      fromWaypointId: a.id,
      toWaypointId: b.id,
    })
    // The old line ended at the old position of b: it is removed, not kept
    // and not replaced by an empty segment. The panel offers offroad for it.
    expect(before[0].from_waypoint).toBe(a.id)
    expect(result.current.segments).toHaveLength(1)
    expect(result.current.segments).not.toContain(before[0])
    expect(result.current.segments[0].from_waypoint).toBe(b.id)
    expect(result.current.segments[0].to_waypoint).toBe(c.id)
  })

  it('removes the old line when a moved waypoint hits a transport error', async () => {
    const { result } = await renderReady()
    computeInternalRouteMock.mockResolvedValue(
      okRoute([
        [11.0, 47.0],
        [11.1, 47.1],
      ]),
    )
    await act(async () => {
      await result.current.addWaypoint([47.0, 11.0])
    })
    await act(async () => {
      await result.current.addWaypoint([47.1, 11.1])
    })
    await waitFor(() => {
      expect(result.current.segments).toHaveLength(1)
      expect(result.current.isCalculating).toBe(false)
    })
    const [, b] = result.current.waypoints

    computeInternalRouteMock.mockReset()
    computeInternalRouteMock.mockRejectedValue(new Error('HTTP 500'))
    await act(async () => {
      await result.current.moveWaypoint(b.id, [47.15, 11.15])
    })
    await waitFor(() => {
      expect(result.current.calculationError).toMatchObject({ kind: 'routing', status: 'error', source: 'segment' })
    })
    expect(result.current.segments).toHaveLength(0)
  })

  it('keeps an existing line when recomputing it for a new profile fails', async () => {
    const route = makeTestRoute()
    const { result } = await renderReady()
    act(() => {
      result.current.loadRoute(route)
    })
    expect(result.current.segments).toHaveLength(1)
    const before = result.current.segments[0]

    computeInternalRouteMock.mockResolvedValue({ status: 'no_route', error: 'x' })
    const profile = result.current.profile
    if (profile.status !== 'ready') throw new Error('profile not ready')
    await act(async () => {
      await profile.setAndRecalculate({ profile: 'mtb', uphill_cost: 4 } as any)
    })
    expect(computeInternalRouteMock).toHaveBeenCalledTimes(1)

    // The waypoints did not move: the old line still ends on them.
    expect(result.current.calculationError).toMatchObject({ kind: 'routing', status: 'no_route' })
    expect(result.current.segments).toHaveLength(1)
    expect(result.current.segments[0]).toMatchObject({
      from_waypoint: before.from_waypoint,
      to_waypoint: before.to_waypoint,
      geometry: before.geometry,
    })
  })

  it('makeSegmentOffroad draws the failed segment offroad and clears the failure', async () => {
    computeInternalRouteMock.mockResolvedValue({ status: 'no_route', error: 'x' })
    const { result } = await renderReady()
    await addTwoWaypoints(result)
    const [a, b] = result.current.waypoints

    act(() => {
      result.current.makeSegmentOffroad({ from: a.id, to: b.id })
    })

    expect(result.current.calculationError).toBeNull()
    expect(result.current.segments).toHaveLength(1)
    expect(result.current.segments[0]).toMatchObject({
      from_waypoint: a.id,
      to_waypoint: b.id,
      mode: 'offroad',
      control_points: [a.latlng, b.latlng],
    })
    expect(result.current.segments[0].geometry?.coordinates.length).toBeGreaterThanOrEqual(2)
    expect(result.current.segments[0].distance_m).toBeGreaterThan(0)
  })

  it('makeSegmentOffroad ignores waypoints that are not neighbours', async () => {
    computeInternalRouteMock.mockResolvedValue({ status: 'no_route', error: 'x' })
    const { result } = await renderReady()
    await addTwoWaypoints(result)
    const [a, b] = result.current.waypoints

    act(() => {
      result.current.makeSegmentOffroad({ from: b.id, to: a.id })
    })
    expect(result.current.segments).toHaveLength(0)
    expect(result.current.calculationError).not.toBeNull()
  })

  it('removing a waypoint of the failed segment clears the failure', async () => {
    computeInternalRouteMock.mockResolvedValue({ status: 'no_route', error: 'x' })
    const { result } = await renderReady()
    await addTwoWaypoints(result)

    act(() => {
      result.current.removeWaypoint(result.current.waypoints[1].id)
    })
    expect(result.current.calculationError).toBeNull()
  })

  describe('lazy fill of a saved line', () => {
    const coords = [
      [12.0, 49.0, 500],
      [12.02, 49.01, 530],
      [12.04, 49.0, 510],
    ]
    const legacyRoute = () =>
      makeTestRoute({
        id: 'legacy-geojson-route',
        waypoints: [],
        segments: [],
        geometry_geojson: JSON.stringify({ type: 'LineString', coordinates: coords }),
        total_distance_m: 4321,
        route_schema_version: 1,
      })

    async function loadLegacy() {
      const hook = await renderReady()
      act(() => {
        hook.result.current.loadRoute(legacyRoute())
      })
      await waitFor(() => {
        expect(hook.result.current.lazyFillInProgress).toBe(false)
      })
      return hook
    }

    it.each(['no_route', 'timeout', 'error'] as const)('keeps the saved line and reports %s', async status => {
      computeInternalRouteMock.mockResolvedValueOnce({ status, error: 'x' })
      const { result } = await loadLegacy()

      const [a, b] = result.current.waypoints
      expect(result.current.segments).toHaveLength(1)
      expect(result.current.segments[0].geometry?.coordinates).toEqual(coords)
      expect(result.current.lazyFillPendingSave).toBe(false)
      expect(result.current.calculationError).toEqual<RouteCalculationError>({
        kind: 'routing',
        status,
        engine: 'badrouter',
        source: 'saved_route',
        fromWaypointId: a.id,
        toWaypointId: b.id,
        noDataWaypointIds: [],
        noDataPoints: [],
        segments: [{ fromWaypointId: a.id, toWaypointId: b.id, noDataWaypointIds: [], noDataPoints: [] }],
      })
    })

    it('maps no_data indices over from, sampled vias and to', async () => {
      // Request: from = 0, the one sampled via = 1, to = 2.
      computeInternalRouteMock.mockResolvedValueOnce({ status: 'no_data', error: 'x', waypoints: [1, 2] })
      const { result } = await loadLegacy()

      const [, b] = result.current.waypoints
      expect(result.current.segments[0].geometry?.coordinates).toEqual(coords)
      expect(result.current.calculationError).toMatchObject({
        status: 'no_data',
        source: 'saved_route',
        noDataWaypointIds: [b.id],
        noDataPoints: [
          [49.01, 12.02],
          [49.0, 12.04],
        ],
      })
    })

    it('reports a thrown request as a general error', async () => {
      computeInternalRouteMock.mockRejectedValueOnce(new Error('HTTP 502'))
      const { result } = await loadLegacy()

      expect(result.current.segments[0].geometry?.coordinates).toEqual(coords)
      expect(result.current.calculationError).toMatchObject({ status: 'error', source: 'saved_route' })
    })
  })
})

// ── Reading the current state in actions ─────────────────────────────────────
//
// React runs a state updater at call time only while no other update of the
// component is queued. Actions that start a calculation must therefore not read
// the route from inside a state updater: called in the same batch as another
// update, the updater runs during the next render and the action sees nothing.

describe('useRoutePlanner reads the current state in actions', () => {
  let qc: QueryClient

  const okRoute = (coords: number[][]) => ({
    type: 'FeatureCollection',
    features: [
      {
        type: 'Feature',
        geometry: { type: 'LineString', coordinates: coords },
        properties: { distance_m: 1000, ascent_m: 10, descent_m: 5 },
      },
    ],
  })

  beforeEach(async () => {
    qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    addToastMock.mockClear()
    localStorage.removeItem('skadia-routing-profile')
    clearMigrationCache()
    getElevationAtVerticesChunkedMock.mockResolvedValue([])
    computeInternalRouteMock.mockReset()
    computeInternalRouteMock.mockResolvedValue(
      okRoute([
        [11.0, 47.0],
        [11.1, 47.1],
      ]),
    )

    const { getProfileDefaults, cacheServerDefaults } = await import('@/lib/routingProfiles')
    vi.mocked(getProfileDefaults).mockReturnValue({ profile: 'hiking', uphill_cost: 7 } as any)
    vi.mocked(cacheServerDefaults).mockReset()

    const { getProfileDefaults: fetchProfileDefaults } = await import('@/api/routes')
    vi.mocked(fetchProfileDefaults).mockResolvedValue({ profile: 'hiking', uphill_cost: 7 } as any)
  })

  const wrapper = ({ children }: { children: React.ReactNode }) => (
    <ToastProvider>
      <QueryClientProvider client={qc}>{children}</QueryClientProvider>
    </ToastProvider>
  )

  async function renderReady() {
    const hook = renderHook(() => useRoutePlanner(), { wrapper })
    await waitFor(() => {
      expect(hook.result.current.profile.status).toBe('ready')
    })
    return hook
  }

  function readyProfile(result: { current: ReturnType<typeof useRoutePlanner> }) {
    const profile = result.current.profile
    if (profile.status !== 'ready') throw new Error('profile not ready')
    return profile
  }

  it.each(['recalculate', 'profile', 'engine'])(
    'keeps a new segment pending after %s with just one waypoint',
    async mode => {
      const { result } = await renderReady()
      if (mode === 'engine') {
        await act(async () => {
          await result.current.setRoutingEngine('brouter')
        })
      }
      await act(async () => {
        await result.current.addWaypoint([40, 10])
      })
      let finish!: () => void
      computeInternalRouteMock.mockReturnValueOnce(
        new Promise(resolve => {
          finish = () =>
            resolve(
              okRoute([
                [10, 40],
                [11, 41],
              ]),
            )
        }),
      )
      await act(async () => {
        const current = readyProfile(result)
        if (mode === 'recalculate') void current.recalculate()
        if (mode === 'profile') void current.setAndRecalculate({ profile: 'hiking' })
        if (mode === 'engine') void result.current.setRoutingEngine('badrouter')
        await result.current.addWaypoint([41, 11])
      })
      expect(computeInternalRouteMock).toHaveBeenCalledTimes(1)
      expect(result.current.isCalculating).toBe(true)
      expect(result.current.canSave).toBe(false)
      await act(async () => {
        finish()
      })
      expect(result.current.isCalculating).toBe(false)
    },
  )

  it('recalculate recomputes every segment of a loaded route', async () => {
    const route = makeTestRoute()
    const { result } = await renderReady()
    act(() => {
      result.current.loadRoute(route)
    })

    await act(async () => {
      await readyProfile(result).recalculate()
    })

    expect(computeInternalRouteMock).toHaveBeenCalledTimes(1)
    expect(computeInternalRouteMock).toHaveBeenCalledWith(
      route.waypoints[0].latlng,
      route.waypoints[1].latlng,
      expect.objectContaining({ profile: 'hiking' }),
    )
    expect(result.current.isCalculating).toBe(false)
  })

  it('recalculate in the same batch as loading a route computes the loaded route', async () => {
    const route = makeTestRoute()
    const { result } = await renderReady()
    const profile = readyProfile(result)

    await act(async () => {
      result.current.loadRoute(route)
      await profile.recalculate()
    })

    expect(computeInternalRouteMock).toHaveBeenCalledTimes(1)
    expect(computeInternalRouteMock).toHaveBeenCalledWith(
      route.waypoints[0].latlng,
      route.waypoints[1].latlng,
      expect.objectContaining({ profile: 'hiking' }),
    )
    expect(result.current.isCalculating).toBe(false)
  })

  it('keeps an existing line when recalculating it fails', async () => {
    const route = makeTestRoute()
    const { result } = await renderReady()
    act(() => {
      result.current.loadRoute(route)
    })
    const before = result.current.segments[0]

    computeInternalRouteMock.mockResolvedValue({ status: 'no_route', error: 'x' })
    await act(async () => {
      await readyProfile(result).recalculate()
    })
    expect(computeInternalRouteMock).toHaveBeenCalledTimes(1)

    // The waypoints did not move: the old line still ends on them.
    expect(result.current.calculationError).toMatchObject({ kind: 'routing', status: 'no_route' })
    expect(result.current.segments).toHaveLength(1)
    expect(result.current.segments[0]).toMatchObject({
      from_waypoint: before.from_waypoint,
      to_waypoint: before.to_waypoint,
      geometry: before.geometry,
    })
  })

  it('setAndRecalculate in the same batch as loading a route computes the loaded route', async () => {
    const route = makeTestRoute()
    const { result } = await renderReady()
    const profile = readyProfile(result)

    await act(async () => {
      result.current.loadRoute(route)
      await profile.setAndRecalculate({ profile: 'mtb', uphill_cost: 4 } as any)
    })

    expect(computeInternalRouteMock).toHaveBeenCalledTimes(1)
    expect(computeInternalRouteMock).toHaveBeenCalledWith(
      route.waypoints[0].latlng,
      route.waypoints[1].latlng,
      expect.objectContaining({ profile: 'mtb' }),
    )
  })

  it('toggleOffroad back to routed in the same batch as loading a route computes the segment', async () => {
    const route = makeTestRoute({
      segments: [
        {
          from_waypoint: 'wp1',
          to_waypoint: 'wp2',
          mode: 'offroad',
          geometry: {
            type: 'LineString',
            coordinates: [
              [11.0, 47.0],
              [11.1, 47.1],
            ],
          },
          control_points: [
            [47.0, 11.0],
            [47.1, 11.1],
          ],
          smooth: false,
          distance_m: 14000,
          elevation_gain: 0,
          elevation_loss: 0,
        },
      ],
    })
    const { result } = await renderReady()

    await act(async () => {
      result.current.loadRoute(route)
      result.current.toggleOffroad({ from: 'wp1', to: 'wp2' })
    })

    await waitFor(() => {
      expect(computeInternalRouteMock).toHaveBeenCalledTimes(1)
    })
    await waitFor(() => {
      expect(result.current.isCalculating).toBe(false)
    })
    expect(result.current.segments[0].mode).toBe('routed')
  })

  it('routes waypoints set before the profile defaults arrive once they arrive', async () => {
    let resolveMount!: (v: any) => void
    const { getProfileDefaults: fetchProfileDefaults } = await import('@/api/routes')
    vi.mocked(fetchProfileDefaults).mockImplementationOnce(
      () =>
        new Promise<any>(r => {
          resolveMount = r
        }),
    )

    const { result } = renderHook(() => useRoutePlanner(), { wrapper })
    await waitFor(() => {
      expect(vi.mocked(fetchProfileDefaults)).toHaveBeenCalled()
    })
    expect(result.current.profile.status).toBe('loading')

    await act(async () => {
      await result.current.addWaypoint([47.0, 11.0])
    })
    await act(async () => {
      await result.current.addWaypoint([47.1, 11.1])
    })
    expect(computeInternalRouteMock).not.toHaveBeenCalled()

    await act(async () => {
      resolveMount({ profile: 'hiking', uphill_cost: 7 })
    })

    await waitFor(() => {
      expect(computeInternalRouteMock).toHaveBeenCalledTimes(1)
    })
    await waitFor(() => {
      expect(result.current.segments).toHaveLength(1)
      expect(result.current.isCalculating).toBe(false)
    })
  })

  it.each(['clear', 'new draft'])('ignores a late create response after %s', async action => {
    const { result } = await renderReady()
    const { createRoute } = await import('@/api/routes')
    const draft = makeTestRoute()
    let finish!: () => void
    vi.mocked(createRoute).mockImplementationOnce(
      () =>
        new Promise(resolve => {
          finish = () => resolve({ ...draft, id: 'created', version: 1 })
        }),
    )
    let saving!: Promise<PlannedRoute>
    await act(async () => {
      result.current.loadRouteDraft(draft)
      saving = readyProfile(result).saveRouteAsync({})
    })
    act(() => {
      if (action === 'clear') result.current.clear()
      else result.current.loadRouteDraft(makeTestRoute({ id: 'next' }))
    })
    await act(async () => {
      finish()
      await saving
    })
    expect(result.current.editingRouteId).toBeNull()
    expect(result.current.editingRouteVersion).toBeNull()
  })

  it('abandons a forced migration when the same object is loaded again', async () => {
    const { result } = await renderReady()
    const { updateRoute } = await import('@/api/routes')
    vi.mocked(updateRoute).mockClear()
    const route = makeTestRoute({ segments: [makeProfileSeg('wp1', 'wp2', 200)] })
    const finish: (() => void)[] = []
    const sample = () =>
      new Promise(resolve => {
        finish.push(() =>
          resolve([
            { dist_m: 0, ele_m: 42 },
            { dist_m: 200, ele_m: 55 },
          ]),
        )
      })
    getElevationAtVerticesChunkedMock
      .mockImplementationOnce(sample)
      .mockImplementationOnce(sample)
      .mockImplementationOnce(sample)
    let forced!: Promise<PlannedRoute | null>
    act(() => {
      result.current.loadRoute(route)
      forced = result.current.forceMigrateAndSave()
      result.current.loadRoute(route)
    })
    expect(finish).toHaveLength(3)
    await act(async () => {
      finish[0]()
      finish[1]()
      expect(await forced).toBeNull()
    })
    expect(updateRoute).not.toHaveBeenCalled()
    expect(result.current.lazyFillInProgress).toBe(true)
    await act(async () => finish[2]())
    expect(result.current.lazyFillInProgress).toBe(false)
    expect(result.current.segments[0].elevation_profile?.[1].ele_m).toBe(55)
  })

  it('keeps the save hint when a line is rebuilt while the original is being saved', async () => {
    const { result } = await renderReady()
    const { updateRoute } = await import('@/api/routes')
    const route = makeTestRoute()
    let finishSave!: () => void
    let finishLine!: () => void
    vi.mocked(updateRoute).mockImplementationOnce(
      () =>
        new Promise(resolve => {
          finishSave = () => resolve(route)
        }),
    )
    computeInternalRouteMock.mockReturnValueOnce(
      new Promise(resolve => {
        finishLine = () =>
          resolve(
            okRoute([
              [10, 40],
              [11, 41],
            ]),
          )
      }),
    )
    let saving!: Promise<PlannedRoute>
    await act(async () => {
      result.current.loadRoute({ ...route, segments: [], geometry_geojson: JSON.stringify(route.segments[0].geometry) })
      saving = readyProfile(result).saveRouteAsync({})
    })
    await act(async () => finishLine())
    expect(result.current.lazyFillPendingSave).toBe(true)
    await act(async () => {
      finishSave()
      await saving
    })
    expect(result.current.lazyFillPendingSave).toBe(true)
    await act(async () => {
      await readyProfile(result).saveRouteAsync({})
    })
    expect(result.current.lazyFillPendingSave).toBe(false)
  })

  it('keeps a reloaded line pending when an earlier save of the same route finishes', async () => {
    const { result } = await renderReady()
    const { updateRoute } = await import('@/api/routes')
    const route = makeTestRoute()
    let finishSave!: () => void
    let finishLine!: () => void
    vi.mocked(updateRoute).mockImplementationOnce(
      () =>
        new Promise(resolve => {
          finishSave = () => resolve(route)
        }),
    )
    const coords = [
      [10, 40],
      [11, 41],
    ]
    computeInternalRouteMock.mockReturnValueOnce(
      new Promise(resolve => {
        finishLine = () => resolve(okRoute(coords))
      }),
    )

    let saving!: Promise<PlannedRoute>
    await act(async () => {
      result.current.loadRoute(route)
      saving = readyProfile(result).saveRouteAsync({})
    })
    act(() => {
      result.current.loadRoute({ ...route, segments: [], geometry_geojson: JSON.stringify(route.segments[0].geometry) })
    })
    await act(async () => {
      finishSave()
      await saving
    })
    expect(result.current.lazyFillInProgress).toBe(true)
    await act(async () => finishLine())
    expect(result.current.lazyFillInProgress).toBe(false)
    expect(result.current.segments[0].geometry?.coordinates).toEqual(coords)
    expect(result.current.lazyFillPendingSave).toBe(true)
  })

  it.each(['migration', 'saved line'])('keeps the newer load pending after a late %s result', async source => {
    const { result } = await renderReady()
    const first = makeTestRoute({ id: 'first', segments: [makeProfileSeg('wp1', 'wp2', 100)] })
    const second = makeTestRoute({ id: 'second', segments: [makeProfileSeg('wp1', 'wp2', 200)] })
    let finishFirst!: () => void
    let finishSecond!: () => void
    if (source === 'saved line') {
      first.geometry_geojson = JSON.stringify(first.segments[0].geometry)
      first.segments = []
      computeInternalRouteMock.mockReturnValueOnce(
        new Promise(resolve => {
          finishFirst = () =>
            resolve(
              okRoute([
                [10, 40],
                [11, 41],
              ]),
            )
        }),
      )
    } else {
      getElevationAtVerticesChunkedMock.mockReturnValueOnce(
        new Promise(resolve => {
          finishFirst = () => resolve([])
        }),
      )
    }
    const profile = [
      { dist_m: 0, ele_m: 42 },
      { dist_m: 200, ele_m: 55 },
    ]
    getElevationAtVerticesChunkedMock.mockReturnValueOnce(
      new Promise(resolve => {
        finishSecond = () => resolve(profile)
      }),
    )

    act(() => {
      result.current.loadRoute(first)
      result.current.loadRoute(second)
    })
    expect(result.current.lazyFillInProgress).toBe(true)
    await act(async () => finishFirst())
    expect(result.current.editingRouteId).toBe(second.id)
    expect(result.current.segments).toBe(second.segments)
    expect(result.current.lazyFillInProgress).toBe(true)

    await act(async () => finishSecond())
    expect(result.current.lazyFillInProgress).toBe(false)
    expect(result.current.segments[0].elevation_profile).toEqual(profile)
  })

  it('discards late profile defaults when the same draft object is reloaded with new segments', async () => {
    const { result } = await renderReady()
    const { getProfileDefaults: fetchDefaults } = await import('@/api/routes')
    const { getProfileDefaults, cacheServerDefaults } = await import('@/lib/routingProfiles')
    const response = { ...(await fetchDefaults('mtb')), profile: 'mtb' }
    let finish!: () => void
    vi.mocked(fetchDefaults).mockReturnValueOnce(
      new Promise(resolve => {
        finish = () => resolve(response)
      }),
    )
    vi.mocked(getProfileDefaults)
      .mockReturnValueOnce(null)
      .mockImplementation(profile => ({ profile }))
    const draft = makeTestRoute({ profile: 'mtb' })
    const newSegments = makeTestRoute().segments

    await act(async () => {
      result.current.loadRouteDraft(draft)
      draft.profile = 'road'
      draft.segments = newSegments
      result.current.loadRouteDraft(draft)
      finish()
    })

    expect(cacheServerDefaults).toHaveBeenCalledWith('mtb', response)
    expect(readyProfile(result).name).toBe('road')
    expect(result.current.segments).toBe(newSegments)
    expect(result.current.editingRouteId).toBeNull()
    expect(result.current.routeSchemaVersion).toBeNull()
    expect(computeInternalRouteMock).not.toHaveBeenCalled()
  })

  it('keeps saved geometry on engine switches until the target profile changes', async () => {
    const routes = await import('@/api/routes')
    const route = makeTestRoute({ route_schema_version: 1, routing_engine: 'badrouter' })
    route.segments[0].elevation_profile = [{ dist_m: 0, ele_m: 100 }]
    const { result } = await renderReady()
    const compute = vi.spyOn(routes, 'computeRoute').mockResolvedValue({
      type: 'FeatureCollection',
      features: [{ type: 'Feature', geometry: route.segments[0].geometry!, properties: { 'track-length': 450 } }],
    })
    try {
      await act(async () => {
        result.current.loadRoute(route)
        await result.current.setRoutingEngine('brouter')
        await result.current.setRoutingEngine('badrouter')
        await result.current.setBrouterProfile('cycling')
      })
      expect(result.current.segments).toBe(route.segments)
      expect(compute).not.toHaveBeenCalled()
      expect(computeInternalRouteMock).not.toHaveBeenCalled()

      await act(async () => {
        await result.current.setRoutingEngine('brouter')
      })
      expect(compute).toHaveBeenCalledExactlyOnceWith(
        route.waypoints.map(w => w.latlng),
        'cycling',
      )
      expect(result.current.totals.distance_m).toBe(450)
    } finally {
      compute.mockRestore()
    }
  })

  it('orders geometry for saving and drops duplicate junctions only in the stats index', async () => {
    const { updateRoute } = await import('@/api/routes')
    vi.mocked(updateRoute).mockClear()
    const first = makeProfileSeg('a', 'b', 100, [{ dist_m: 0, ele_m: 1 }])
    const second = makeProfileSeg('b', 'c', 200, [{ dist_m: 0, ele_m: 2 }])
    const [a, b, c] = [
      [10, 40],
      [11, 41],
      [12, 42],
    ]
    first.geometry = { type: 'LineString', coordinates: [a, b] }
    second.geometry = { type: 'LineString', coordinates: [b, c] }
    first.total_distance_m = 120
    const route = makeTestRoute({
      route_schema_version: 1,
      waypoints: makeWpList('a', 'b', 'c'),
      segments: [second, first],
      enrichment: { enrichment_version: 1, forest_pct: 0.5 },
    })
    const { result } = await renderReady()
    await act(async () => {
      result.current.loadRoute(route)
      await readyProfile(result).saveRouteAsync({})
    })

    expect(result.current.routeStats?.coordinates).toEqual([a, b, c])
    const payload = vi.mocked(updateRoute).mock.calls[0][1]
    expect(JSON.parse(payload.geometry_geojson!)).toEqual({ type: 'LineString', coordinates: [a, b, b, c] })
    expect(payload.total_distance_m).toBe(320)
    expect(payload.enrichment).toMatchObject({ enrichment_version: 1, forest_pct: 0.5 })
    expect(payload.enrichment).not.toHaveProperty('coordinates')
    expect(route.segments).toEqual([second, first])
  })

  it('saving in the same batch as loading a route saves the loaded route', async () => {
    const { updateRoute } = await import('@/api/routes')
    vi.mocked(updateRoute).mockClear()
    const route = makeTestRoute()
    const { result } = await renderReady()
    const profile = readyProfile(result)

    await act(async () => {
      result.current.loadRoute(route)
      await profile.saveRouteAsync({})
    })

    expect(updateRoute).toHaveBeenCalledTimes(1)
    expect(updateRoute).toHaveBeenCalledWith(
      route.id,
      expect.objectContaining({
        waypoints: route.waypoints,
        segments: route.segments,
        total_distance_m: 12000,
        total_elevation_gain: 200,
      }),
    )
  })

  it('forceMigrateAndSave in the same batch as loading a route migrates and saves the loaded route', async () => {
    const { updateRoute } = await import('@/api/routes')
    vi.mocked(updateRoute).mockClear()
    const route = makeTestRoute({ route_schema_version: 0 })
    const { result } = await renderReady()

    await act(async () => {
      result.current.loadRoute(route)
      await result.current.forceMigrateAndSave()
    })

    expect(updateRoute).toHaveBeenCalledTimes(1)
    const payload = vi.mocked(updateRoute).mock.calls[0][1]
    expect(payload.route_schema_version).toBe(1)
    expect(payload.waypoints).toEqual(route.waypoints)
    expect(payload.segments).toHaveLength(1)
    expect(payload.segments?.[0].elevation_profile?.length ?? 0).toBeGreaterThanOrEqual(2)
  })

  it('applies the elevation migration of a pre-T0 route also when it comes from the session cache', async () => {
    const route = makeTestRoute()
    const { result } = await renderReady()

    act(() => {
      result.current.loadRoute(route)
    })
    await waitFor(() => {
      expect(result.current.lazyFillInProgress).toBe(false)
    })
    expect(result.current.segments[0].elevation_profile?.length ?? 0).toBeGreaterThanOrEqual(2)

    // Loading it again takes the migration from the session cache, so the
    // result arrives before React renders the load.
    act(() => {
      result.current.loadRoute(makeTestRoute({ id: 'other-route' }))
    })
    await waitFor(() => {
      expect(result.current.lazyFillInProgress).toBe(false)
    })
    // Outside act: React renders in a later task, as in the browser.
    result.current.loadRoute(route)
    await waitFor(() => {
      expect(result.current.editingRouteId).toBe(route.id)
      expect(result.current.lazyFillInProgress).toBe(false)
    })
    expect(result.current.segments[0].elevation_profile?.length ?? 0).toBeGreaterThanOrEqual(2)
  })
})
