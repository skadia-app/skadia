import { expect, vi } from 'vitest'
import { act, renderHook, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type { RouteSegment, PlannedRoute, RouteWaypoint } from '@/api/routes'
import type { RouteStats } from '../useRoutePlanner'
import { makeFakeRoute, makeFakeRouteStats } from '@/test-utils/routeFixtures'

// Keep the mock factories and their hoisted handles in this module. Tests import
// the hook and provider through it so neither is loaded before mocks register.
// Use imports followed by exports, not static re-exports: Vitest hoists mocks
// ahead of imports, whereas static re-exports can load the unmocked dependency.
import { ToastProvider } from '@/lib/toast'
import {
  useRoutePlanner,
  mergeSegmentStatsForState,
  buildCombinedProfileFromSegments,
  routingFailureOf,
} from '../useRoutePlanner'
import { clearMigrationCache } from '../migrateRoute'

export {
  ToastProvider,
  useRoutePlanner,
  mergeSegmentStatsForState,
  buildCombinedProfileFromSegments,
  routingFailureOf,
  clearMigrationCache,
}

const getElevationAtVerticesChunkedMock = vi.hoisted(() => vi.fn())

const addToastMock = vi.hoisted(() => vi.fn())

const computeInternalRouteMock = vi.hoisted(() => vi.fn())

export { getElevationAtVerticesChunkedMock, addToastMock, computeInternalRouteMock }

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

vi.mock('@/lib/toast', async () => {
  const actual = await vi.importActual<typeof import('@/lib/toast')>('@/lib/toast')
  return {
    ...actual,
    useToast: vi.fn().mockReturnValue({ addToast: addToastMock, clearGroup: vi.fn() }),
  }
})

vi.mock('@/api/elevation-chunked', () => ({
  getElevationAtVerticesChunked: getElevationAtVerticesChunkedMock,
}))

export function makeProfileSeg(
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

export function makeWpList(...ids: string[]): RouteWaypoint[] {
  return ids.map((id, i) => ({
    id,
    latlng: [47 + i * 0.1, 11 + i * 0.1] as [number, number],
    type: (i === 0 ? 'start' : i === ids.length - 1 ? 'end' : 'via') as RouteWaypoint['type'],
  }))
}

export function makeSegment(fromId: string, toId: string, distanceM: number, coords: number[][]): RouteSegment {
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

export function makeStats(overrides: Partial<RouteStats> = {}): RouteStats {
  return makeFakeRouteStats({
    coordinates: [],
    ...overrides,
  })
}

export function makeTestRoute(overrides: Partial<PlannedRoute> = {}): PlannedRoute {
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
  return makeFakeRoute({
    id: 'test-route-1',
    name: 'Test Route',
    waypoints: [wp1, wp2],
    segments: [defaultSegment],
    elevation_profile: null,
    enrichment: null,
    ...overrides,
  })
}

export function createPlannerFixture() {
  let qc: QueryClient

  async function reset() {
    qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    addToastMock.mockClear()
    localStorage.removeItem('skadia-routing-profile')

    return qc
  }

  const wrapper = ({ children }: { children: React.ReactNode }) => (
    <ToastProvider>
      <QueryClientProvider client={qc}>{children}</QueryClientProvider>
    </ToastProvider>
  )

  return { reset, wrapper }
}

export const okRoute = (coords: number[][]) => ({
  type: 'FeatureCollection',
  features: [
    {
      type: 'Feature',
      geometry: { type: 'LineString', coordinates: coords },
      properties: { distance_m: 1000, ascent_m: 10, descent_m: 5 },
    },
  ],
})

export function createCurrentStateFixture() {
  let qc: QueryClient

  async function reset() {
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
    return qc
  }

  const wrapper = ({ children }: { children: React.ReactNode }) => (
    <ToastProvider>
      <QueryClientProvider client={qc}>{children}</QueryClientProvider>
    </ToastProvider>
  )

  async function renderReady() {
    const hook = renderHook(() => useRoutePlanner(), { wrapper })
    await waitFor(() => {
      expect(hook.result.current.capabilities).not.toBeNull()
    })
    return hook
  }

  return { reset, wrapper, renderReady }
}

export type LatLng = [number, number]
type RenderedPlanner = { current: ReturnType<typeof useRoutePlanner> }

interface Request {
  from: LatLng
  to: LatLng
  /** The profile, of the built-in router or of BRouter. */
  profile: string
  signal?: AbortSignal
  succeed: (wayDetails?: object) => Promise<void>
  fail: (status?: string) => Promise<void>
}

export const lngLat = ([lat, lng]: LatLng) => [lng, lat]

/** Routers whose requests the test answers one by one, in any order. */
export async function holdRequests() {
  const requests: Request[] = []
  const hold = (from: LatLng, to: LatLng, profile: string, signal?: AbortSignal) =>
    new Promise<never>(resolve => {
      const answer = (value: unknown) => act(async () => resolve(value as never))
      requests.push({
        from,
        to,
        profile,
        signal,
        succeed: (wayDetails = {}) => {
          const route = okRoute([lngLat(from), lngLat(to)])
          Object.assign(route.features[0].properties, wayDetails)
          return answer(route)
        },
        fail: (status = 'timeout') => answer({ status }),
      })
    })
  computeInternalRouteMock.mockImplementation((from, to, config, _via, signal) =>
    hold(from, to, config.profile, signal),
  )
  const routes = await import('@/api/routes')
  const brouter = vi
    .spyOn(routes, 'computeRoute')
    .mockImplementation(([from, to], profile, signal) => hold(from, to, `brouter:${profile}`, signal))
  brouter.mockClear()
  return requests
}

/** A saved route through a, b, c, … with a straight line for every leg but `gaps`. */
export function savedRoute(ids: string[], gaps: string[] = []) {
  const waypoints = makeWpList(...ids)
  const segments = waypoints.slice(1).flatMap((to, i) => {
    const from = waypoints[i]
    const coordinates = [lngLat(from.latlng), lngLat(to.latlng)]
    return gaps.includes(`${from.id}-${to.id}`) ? [] : [makeSegment(from.id, to.id, 1000, coordinates)]
  })
  return makeTestRoute({ waypoints, segments, route_schema_version: 1 })
}

export const legs = (planner: RenderedPlanner) =>
  planner.current.segments.map(seg => `${seg.from_waypoint}-${seg.to_waypoint}`)
export const ends = (planner: RenderedPlanner) => planner.current.segments.map(seg => seg.geometry!.coordinates.at(-1))
export const failedLegs = ({ current: { calculationError: error } }: RenderedPlanner) =>
  error?.kind === 'routing' ? error.segments.map(seg => `${seg.fromWaypointId}-${seg.toWaypointId}`) : []
