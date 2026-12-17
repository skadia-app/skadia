import { describe, it, expect, beforeEach, vi } from 'vitest'
import { renderHook, waitFor, act } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import {
  ToastProvider,
  useRoutePlanner,
  clearMigrationCache,
  getElevationAtVerticesChunkedMock,
  addToastMock,
} from './useRoutePlanner.test-support'
import type { RouteSegment, PlannedRoute, RouteWaypoint } from '@/api/routes'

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
