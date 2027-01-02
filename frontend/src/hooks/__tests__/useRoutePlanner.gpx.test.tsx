import { beforeEach, describe, expect, it, vi } from 'vitest'
import { act } from '@testing-library/react'
import { getCachedETag } from '@/api/client'
import type { CreateGpxRouteRequest } from '@/api/routes'
import {
  addToastMock,
  createCurrentStateFixture,
  getElevationAtVerticesChunkedMock,
  holdRequests,
  savedRoute,
} from './useRoutePlanner.test-support'
import { migrateRoute, migrateRouteCached, needsMigration } from '../migrateRoute'
import { loadElevations } from '../routePlanner/legElevations'
import { withMissingElevations, withPendingElevations, withRetriedLegs } from '../routePlanner/legWork'
import { INITIAL_STATE } from '../routePlanner/state'
import { segmentKey } from '../routePlanner/stats'
import { cumulativeDistancesM } from '@/lib/geoUtils'

function gpxRoute(mixed = false) {
  const route = savedRoute(mixed ? ['a', 'b', 'c'] : ['a', 'b'])
  const original = route.segments[0]
  original.gpx_original = true
  original.smooth = false
  const distances = cumulativeDistancesM(original.geometry!.coordinates)
  original.distance_m = distances.at(-1)!
  original.elevation_profile = distances.map(dist_m => ({ dist_m, ele_m: null }))
  if (!mixed) route.elevation_profile = original.elevation_profile
  return route
}

describe('GPX originals in the route planner', () => {
  const { reset, renderReady } = createCurrentStateFixture()
  beforeEach(async () => {
    await reset()
    getElevationAtVerticesChunkedMock.mockClear()
    getElevationAtVerticesChunkedMock.mockImplementation(async (line: GeoJSON.LineString) =>
      cumulativeDistancesM(line.coordinates).map(dist_m => ({ dist_m, ele_m: 100 })),
    )
  })

  it.each([false, true])('preserves stored settings when renaming an original (mixed: %s)', async mixed => {
    const { updateRoute } = await import('@/api/routes')
    const { result } = await renderReady()
    const route = gpxRoute(mixed)
    if (mixed) {
      const leg = route.segments[1]
      const distances = cumulativeDistancesM(leg.geometry!.coordinates)
      leg.distance_m = distances.at(-1)!
      leg.elevation_profile = distances.map(dist_m => ({ dist_m, ele_m: 50 }))
    }
    const stored = { profile: route.profile, max_sac_scale: 1, future: true }
    route.enrichment = { enrichment_version: 1, routing_profile: stored }
    act(() => result.current.loadRoute(route))
    await act(async () => {
      await result.current.profile.saveRouteAsync({ name: 'Walk' })
    })
    expect(vi.mocked(updateRoute).mock.lastCall?.[1].enrichment?.routing_profile).toEqual(stored)
  })

  it.each(['loadRoute', 'loadRouteDraft'] as const)('keeps an all-null original idle on %s', async load => {
    const { result } = await renderReady()
    const requests = await holdRequests()
    const route = gpxRoute()
    expect(needsMigration(route)).toBe(false)
    act(() => result.current[load](route))
    expect(result.current.lazyFillInProgress).toBe(false)
    expect(result.current.routeSchemaVersion).not.toBe(0)
    await act(async () => result.current.setRoutingEngine('brouter'))
    expect(requests).toHaveLength(0)
    expect(getElevationAtVerticesChunkedMock).not.toHaveBeenCalled()
    expect(result.current.segments[0]).toBe(route.segments[0])
    expect(result.current.canSave).toBe(true)
    const prepared = result.current.profile.prepareGpxSave({ name: 'Test', sport_type: 'hiking' })
    expect(prepared.route?.elevation_profile).toEqual(route.elevation_profile)
    expect(prepared.route?.routing_engine).toBeUndefined()
    expect(result.current.elevationProfile).toEqual(route.elevation_profile)
    expect(result.current.totals.profileElevation).toBeNull()
  })

  it.each([
    { status: 201, copy: true },
    { status: 200, copy: true },
    { status: 200, copy: false },
  ])(
    'keeps the edited draft actionable after $status for an earlier revision (copy: $copy)',
    async ({ status, copy }) => {
      const { result } = await renderReady()
      const route = gpxRoute()
      const original = route.segments[0]
      original.geometry!.coordinates.splice(1, 0, [11.05, 47.05])
      const axis = cumulativeDistancesM(original.geometry!.coordinates)
      original.distance_m = axis.at(-1)!
      original.elevation_profile = axis.map(dist_m => ({ dist_m, ele_m: null }))
      route.elevation_profile = original.elevation_profile
      act(() => result.current.loadGpxDraft(route))
      const metadata = { name: 'Local', sport_type: 'hiking' }
      const server = { ...route, id: 'previous', version: 1 }
      const fetch = vi.spyOn(globalThis, 'fetch')
      try {
        const controller = () => result.current.profile.gpxSave
        const request = (index: number): CreateGpxRouteRequest => JSON.parse(fetch.mock.calls[index][1]!.body as string)
        const edit = () => result.current.insertViaWaypoint('a', [47.05, 11.05], { vertexIndex: 1 })
        if (status === 200) {
          fetch.mockRejectedValueOnce(new TypeError())
          await act(async () => {
            expect((await controller().save(metadata)).kind).toBe('uncertain')
          })
          act(edit)
        }
        fetch.mockResolvedValueOnce(Response.json(server, { status }))
        await act(async () => {
          const first = status === 201 ? controller().save(metadata) : controller().retry()
          if (status === 201) edit()
          expect(await first).toMatchObject({ kind: 'changed', status })
        })
        expect(controller().result).toMatchObject({ kind: 'changed', route: server })
        expect(result.current.hasUnsavedChanges).toBe(true)
        expect(result.current.editingRouteId).toBeNull()
        expect(getCachedETag('/routes/previous')).toBeUndefined()
        const next = fetch.mock.calls.length
        if (status === 200) expect(request(0)).toEqual(request(1))
        if (!copy) {
          act(() => result.current.undo())
          expect(controller().result).toBeUndefined()
        }
        fetch.mockResolvedValueOnce(
          Response.json(
            { ...server, id: 'new', segments: result.current.segments, waypoints: result.current.waypoints },
            { status: 201 },
          ),
        )
        await act(async () => {
          const saved = copy ? await controller().saveCopy(metadata) : await controller().save(metadata)
          expect(saved.kind).toBe('saved')
        })
        expect(request(next).operation_id).not.toBe(request(0).operation_id)
        expect(request(next).allow_copy).toBe(copy)
        expect(request(next).route.waypoints).toHaveLength(copy ? 3 : 2)
        expect(result.current.editingRouteId).toBe('new')
      } finally {
        fetch.mockRestore()
      }
    },
  )

  it('does not offer legacy migration for a file profile without a schema hint', async () => {
    const { result } = await renderReady()
    const route = gpxRoute()
    delete route.route_schema_version
    act(() => result.current.loadRoute(route))
    expect(result.current.routeSchemaVersion).toBeNull()
    expect(result.current.lazyFillInProgress).toBe(false)
    expect(getElevationAtVerticesChunkedMock).not.toHaveBeenCalled()
  })

  it('does not replace file gaps with coordinate or aggregate heights during forced migration', async () => {
    const route = gpxRoute()
    const original = route.segments[0]
    route.elevation_profile = original.elevation_profile!.map(p => ({ ...p, ele_m: 400 }))
    expect(await migrateRoute(route)).toBe(route.segments)
    for (const point of original.geometry!.coordinates) point.push(90)
    expect(await migrateRoute(route)).toBe(route.segments)
    expect(await loadElevations(original, null, new AbortController().signal)).toBe(original)
    expect(getElevationAtVerticesChunkedMock).not.toHaveBeenCalled()
  })

  it('samples only regular legs and leaves the original from each load intact on a cache hit', async () => {
    const route = gpxRoute(true)
    const [original, regular] = route.segments
    regular.elevation_profile = original.elevation_profile
    expect(needsMigration(route)).toBe(true)
    const first = await migrateRouteCached(route)
    expect(first[0]).toBe(original)
    expect(first[1].elevation_profile?.map(p => p.ele_m)).toEqual([100, 100])
    const again = gpxRoute(true)
    const second = await migrateRouteCached(again)
    expect(second[0]).toBe(again.segments[0])
    expect(second[1].elevation_profile).toEqual(first[1].elevation_profile)
    expect(getElevationAtVerticesChunkedMock).toHaveBeenCalledTimes(1)
    expect(getElevationAtVerticesChunkedMock.mock.calls[0][0]).toEqual(regular.geometry)
  })

  it('keeps the original during profile changes, a failed regular leg, retry and router switch', async () => {
    const { result } = await renderReady()
    const requests = await holdRequests()
    const route = gpxRoute(true)
    const [original, regular] = route.segments
    await act(async () => result.current.loadRouteDraft(route))
    await act(async () => result.current.profile.setAndRecalculate({ profile: 'mtb' }))
    expect(requests).toHaveLength(1)
    const prepare = result.current.profile.prepareGpxSave
    const metadata = { name: 'Test', sport_type: 'hiking' }
    expect(prepare(metadata)).toEqual({ error: 'incomplete' })
    await requests[0].fail()
    expect(prepare(metadata)).toEqual({ error: 'incomplete' })
    await act(() => result.current.retryFailedLegs())
    expect(requests).toHaveLength(2)
    await requests[1].succeed()
    await act(async () => result.current.setRoutingEngine('brouter'))
    expect(result.current.segments).toEqual([original])
    expect(requests).toHaveLength(3)
    await requests[2].succeed()
    for (const request of requests) expect(request.from).toEqual(route.waypoints[1].latlng)
    expect(result.current.segments[0]).toBe(original)
    expect(result.current.segments[1].elevation_profile?.map(p => p.ele_m)).toEqual([100, 100])
    for (const [line] of getElevationAtVerticesChunkedMock.mock.calls) expect(line).toEqual(regular.geometry)
  })

  it('excludes original legs from explicit elevation work, gap filling and retry queues', () => {
    const { segments, waypoints } = gpxRoute(true)
    const state = { ...INITIAL_STATE, segments, waypoints }
    const keys = segments.map(segmentKey)
    expect(Object.keys(withMissingElevations(state).pendingLegs)).toEqual([keys[1]])
    expect(Object.keys(withPendingElevations(state, keys).pendingLegs)).toEqual([keys[1]])
    const failedLegs = Object.fromEntries(
      keys.map(key => [
        key,
        { engine: state.routingEngine, status: 'timeout' as const, pointIndices: [], dismissed: false },
      ]),
    )
    expect(Object.keys(withRetriedLegs({ ...state, failedLegs }).pendingLegs)).toEqual([keys[1]])
  })

  it('explains why a split or join must wait for the replacement of the affected leg', async () => {
    const { result } = await renderReady()
    const requests = await holdRequests()
    const route = gpxRoute()
    const leg = route.segments[0]
    leg.geometry!.coordinates.splice(1, 0, [11.05, 47.05])
    const axis = cumulativeDistancesM(leg.geometry!.coordinates)
    leg.distance_m = axis.at(-1)!
    leg.elevation_profile = axis.map(dist_m => ({ dist_m, ele_m: null }))
    route.elevation_profile = leg.elevation_profile
    act(() => result.current.loadRoute(route))
    const split = () => result.current.insertViaWaypoint('a', [47.05, 11.05], { vertexIndex: 1 })
    await act(async () => result.current.profile.setAndRecalculate({ profile: 'mtb' }, { replaceOriginals: true }))
    addToastMock.mockClear()
    act(split)
    expect(result.current.waypoints).toHaveLength(2)
    expect(addToastMock).toHaveBeenCalledWith(expect.objectContaining({ type: 'info', title: expect.any(String) }))
    await requests[0].fail()
    act(split)
    expect(result.current.waypoints).toHaveLength(3)
    const remove = () => result.current.removeWaypoint(result.current.waypoints[1].id)
    await act(async () => result.current.profile.setAndRecalculate({ profile: 'hiking' }, { replaceOriginals: true }))
    addToastMock.mockClear()
    act(remove)
    expect(result.current.waypoints).toHaveLength(3)
    expect(addToastMock).toHaveBeenCalledWith(expect.objectContaining({ type: 'info', title: expect.any(String) }))
    for (const request of requests.slice(1)) await request.fail()
    act(remove)
    expect(result.current.waypoints).toHaveLength(2)
    expect(result.current.segments[0].gpx_original).toBe(true)
  })

  it('retires failure of the replaced leg when splitting the retained original at a vertex', async () => {
    const { result } = await renderReady()
    const requests = await holdRequests()
    const route = gpxRoute()
    const leg = route.segments[0]
    const [a, b] = [leg.geometry!.coordinates[0], leg.geometry!.coordinates.at(-1)!]
    const mid = [(a[0] + b[0]) / 2, (a[1] + b[1]) / 2]
    leg.geometry!.coordinates = [a, mid, b]
    leg.elevation_profile = cumulativeDistancesM(leg.geometry!.coordinates).map(dist_m => ({ dist_m, ele_m: null }))
    route.elevation_profile = leg.elevation_profile
    act(() => result.current.loadRoute(route))
    await act(async () => result.current.profile.setAndRecalculate({ profile: 'mtb' }, { replaceOriginals: true }))
    await requests[0].fail()
    expect(result.current.hasUnresolvedLine).toBe(true)
    act(() => result.current.insertViaWaypoint('a', [mid[1], mid[0]], { vertexIndex: 1 }))
    expect(result.current.segments).toHaveLength(2)
    expect(result.current.hasUnresolvedLine).toBe(false)
    act(() => result.current.undo())
    expect(result.current.hasUnresolvedLine).toBe(true)
  })

  it('splits at an existing vertex, rejoins on waypoint removal and extends without altering originals', async () => {
    const { updateRoute } = await import('@/api/routes')
    vi.mocked(updateRoute).mockClear()
    const { result } = await renderReady()
    const requests = await holdRequests()
    const coords: [number, number][] = [
      [11, 47],
      [11.0005, 47],
      [11.001, 47],
    ]
    const dist = cumulativeDistancesM(coords)
    const route = gpxRoute()
    route.waypoints[0].latlng = [47, 11]
    route.waypoints[1].latlng = [47, 11.001]
    route.segments[0].geometry = { type: 'LineString', coordinates: coords }
    route.segments[0].distance_m = dist.at(-1)!
    route.segments[0].elevation_profile = dist.map(dist_m => ({ dist_m, ele_m: null }))
    route.elevation_profile = route.segments[0].elevation_profile
    route.version = 1

    act(() => result.current.loadRoute(route))
    act(() => result.current.insertViaWaypoint('a', [47, 11.0005], { vertexIndex: 1 }))
    expect(requests).toHaveLength(0)
    expect(result.current.segments).toHaveLength(2)
    expect(result.current.segments.every(s => s.gpx_original)).toBe(true)
    expect(result.current.segments[1].elevation_profile?.[0].dist_m).toBe(0)

    // Saving split originals sends gpx_edit_version: 1 without replace_gpx_original.
    await act(async () => {
      await result.current.profile.saveRouteAsync({})
    })
    expect(updateRoute).toHaveBeenCalledWith(
      route.id,
      expect.objectContaining({ gpx_edit_version: 1, total_elevation_gain: null, total_elevation_loss: null }),
    )
    expect(vi.mocked(updateRoute).mock.calls[0][1]).not.toHaveProperty('replace_gpx_original')

    // Removing the interior split waypoint rejoins both originals with all-null heights intact.
    const midId = result.current.waypoints[1].id
    act(() => result.current.removeWaypoint(midId))
    expect(requests).toHaveLength(0)
    expect(result.current.segments).toHaveLength(1)
    expect(result.current.segments[0].gpx_original).toBe(true)
    expect(result.current.segments[0].geometry?.coordinates).toEqual(coords)
    expect(result.current.segments[0].elevation_profile?.every(p => p.ele_m === null)).toBe(true)
  })

  it('refuses silent destructive edits on originals without explicit replacement consent', async () => {
    const { result } = await renderReady()
    const requests = await holdRequests()
    const route = gpxRoute()
    const original = route.segments[0]
    act(() => result.current.loadRoute(route))

    act(() => result.current.moveWaypoint('b', [47.5, 11.5]))
    act(() => result.current.removeWaypoint('b'))
    act(() => result.current.reorderWaypoints([...route.waypoints].reverse()))
    act(() => result.current.insertViaWaypoint('a', [47.05, 11.05]))
    act(() => result.current.makeSegmentOffroad({ from: 'a', to: 'b' }))
    act(() => result.current.clear())

    expect(requests).toHaveLength(0)
    expect(result.current.segments).toEqual([original])
    expect(result.current.waypoints).toEqual(route.waypoints)
  })

  it('keeps the original recoverable when a confirmed replacement fails and blocks saving until fixed or undone', async () => {
    const { result } = await renderReady()
    const requests = await holdRequests()
    const route = gpxRoute()
    const original = route.segments[0]
    act(() => result.current.loadRoute(route))

    await act(async () => result.current.profile.setAndRecalculate({ profile: 'mtb' }, { replaceOriginals: true }))
    expect(requests).toHaveLength(1)
    expect(result.current.canSave).toBe(false)

    await requests[0].fail('timeout')
    // Previous original line remains in place and recoverable, yet saving is blocked even after dismissing the notice.
    expect(result.current.segments[0]).toBe(original)
    expect(result.current.canSave).toBe(false)
    act(() => result.current.clearError())
    expect(result.current.canSave).toBe(false)

    // Undo restores the clean original state with geometry, original flag and elevations.
    act(() => result.current.undo())
    expect(result.current.segments[0]).toBe(original)
    expect(result.current.canSave).toBe(true)
  })

  it('strips removed original markings from undo history after saving a confirmed replacement', async () => {
    const { updateRoute } = await import('@/api/routes')
    vi.mocked(updateRoute).mockClear()
    const { result } = await renderReady()
    const route = gpxRoute()
    route.version = 1
    const originalCoords = route.segments[0].geometry!.coordinates
    const originalProfile = route.segments[0].elevation_profile!

    vi.mocked(updateRoute).mockImplementationOnce(async (_id, patch) => ({
      ...route,
      ...(patch as Partial<typeof route>),
      version: 2,
    }))

    act(() => result.current.loadRoute(route))
    act(() => result.current.makeSegmentOffroad({ from: 'a', to: 'b' }, { replaceOriginals: true }))
    await act(async () => {
      // Wait for offroad elevation sampling mock to settle.
      await Promise.resolve()
    })
    expect(result.current.segments[0].gpx_original).toBeUndefined()
    expect(result.current.needsOriginalReplacementConfirmationOnSave).toBe(true)

    await act(async () => {
      await result.current.profile.saveRouteAsync({}, { replaceOriginal: true })
    })
    expect(updateRoute).toHaveBeenCalledWith(
      route.id,
      expect.objectContaining({ gpx_edit_version: 1, replace_gpx_original: true }),
    )

    // Undo after saved replacement restores geometry & elevations, but NEVER re-invents gpx_original: true.
    act(() => result.current.undo())
    expect(result.current.segments[0].geometry?.coordinates).toEqual(originalCoords)
    expect(result.current.segments[0].elevation_profile).toEqual(originalProfile)
    expect(result.current.segments[0].gpx_original).toBeUndefined()
  })
})
