import { describe, it, expect, beforeEach, vi } from 'vitest'
import { waitFor, act } from '@testing-library/react'
import {
  createCurrentStateFixture,
  okRoute,
  computeInternalRouteMock,
  makeTestRoute,
} from './useRoutePlanner.test-support'

// ── Reading the current state in actions ─────────────────────────────────────
//
// React runs a state updater at call time only while no other update of the
// component is queued. Actions that start a calculation must therefore not read
// the route from inside a state updater: called in the same batch as another
// update, the updater runs during the next render and the action sees nothing.

describe('useRoutePlanner reads the current state in actions', () => {
  const { reset, renderReady } = createCurrentStateFixture()

  beforeEach(reset)

  it.each(['profile', 'engine'])('keeps a new segment pending after %s with just one waypoint', async mode => {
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
      const current = result.current.profile
      if (mode === 'profile') void current.setAndRecalculate({ profile: 'mtb' })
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
  })

  it('a new profile recomputes every segment of a loaded route', async () => {
    const route = makeTestRoute()
    const { result } = await renderReady()
    act(() => {
      result.current.loadRoute(route)
    })

    await act(async () => {
      result.current.profile.setAndRecalculate({ profile: 'mtb' })
    })

    expect(computeInternalRouteMock).toHaveBeenCalledTimes(1)
    expect(computeInternalRouteMock).toHaveBeenCalledWith(
      route.waypoints[0].latlng,
      route.waypoints[1].latlng,
      expect.objectContaining({ profile: 'mtb' }),
      undefined,
      expect.any(AbortSignal),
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
      result.current.profile.setAndRecalculate({ profile: 'mtb' })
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
    const profile = result.current.profile

    await act(async () => {
      result.current.loadRoute(route)
      await profile.setAndRecalculate({ profile: 'mtb', uphill_cost: 4 } as any)
    })

    expect(computeInternalRouteMock).toHaveBeenCalledTimes(1)
    expect(computeInternalRouteMock).toHaveBeenCalledWith(
      route.waypoints[0].latlng,
      route.waypoints[1].latlng,
      expect.objectContaining({ profile: 'mtb' }),
      undefined,
      expect.any(AbortSignal),
    )
  })

  it('putSegmentOnWays in the same batch as loading a route computes the segment', async () => {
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
      result.current.putSegmentOnWays({ from: 'wp1', to: 'wp2' })
    })

    await waitFor(() => {
      expect(computeInternalRouteMock).toHaveBeenCalledTimes(1)
    })
    await waitFor(() => {
      expect(result.current.isCalculating).toBe(false)
    })
    expect(result.current.segments[0].mode).toBe('routed')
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
        expect.any(AbortSignal),
      )
      expect(result.current.segments[0].distance_m).toBe(450)
    } finally {
      compute.mockRestore()
    }
  })
})

describe('path bans belong to one route', () => {
  const { reset, renderReady } = createCurrentStateFixture()
  beforeEach(reset)

  it('restores and copies the confirmed choice without a prompt or a new calculation', async () => {
    const { updateRoute } = await import('@/api/routes')
    const { result } = await renderReady()
    const route = makeTestRoute({ profile: 'mtb', routing_engine: 'badrouter' })
    const line = okRoute([
      [1, 1],
      [1.01, 1],
    ])
    Object.assign(line.features[0].properties, { ignored_path_bans_m: 32 })
    computeInternalRouteMock.mockResolvedValue(line)
    act(() => result.current.loadRoute(route))
    act(() => result.current.togglePathBans())
    await act(async () => result.current.pathBanPrompt!.confirm())
    await act(async () => {
      await result.current.profile.saveRouteAsync({})
    })
    const payload = vi.mocked(updateRoute).mock.calls.at(-1)![1]
    expect(payload.enrichment?.routing_profile).toMatchObject({
      profile: 'mtb',
      ignore_path_bans: true,
      ignored_path_bans_m: [32],
    })
    const saved = makeTestRoute({ ...route, enrichment: payload.enrichment })
    act(() => result.current.close())
    await act(async () => result.current.loadRoute(saved))
    expect(result.current.pathBanPrompt).toBeNull()
    expect(result.current.ignorePathBans).toBe(true)
    expect(computeInternalRouteMock).toHaveBeenCalledTimes(1)
    expect(result.current.ignoredPathBansM).toBe(32)
    expect(result.current.profile.config).toEqual({ profile: 'mtb' })
    await act(async () => result.current.profile.setAndRecalculate({ profile: 'hiking' }))
    expect(result.current.ignorePathBans).toBe(false)
    act(() => result.current.togglePathBans())
    expect(result.current.pathBanPrompt).toBeNull()
    computeInternalRouteMock.mockClear()
    await act(async () => result.current.loadRouteDraft(saved))
    expect(result.current.pathBanPrompt).toBeNull()
    expect(result.current.ignorePathBans).toBe(true)
    expect(result.current.ignoredPathBansM).toBe(32)
    expect(computeInternalRouteMock).not.toHaveBeenCalled()
  })

  it('keeps the existing line while enabling or changing bike profiles but drops it when disabling', async () => {
    const { result } = await renderReady()
    const route = makeTestRoute({ profile: 'mtb', routing_engine: 'badrouter' })
    act(() => result.current.loadRoute(route))
    computeInternalRouteMock.mockImplementation(() => new Promise(() => {}))
    act(() => result.current.togglePathBans())
    await act(async () => result.current.pathBanPrompt!.confirm())
    expect(result.current.segments[0].geometry).toEqual(route.segments[0].geometry)
    await act(async () => result.current.profile.setAndRecalculate({ profile: 'gravel' }))
    expect(result.current.segments[0].geometry).toEqual(route.segments[0].geometry)
    await act(async () => result.current.togglePathBans())
    expect(result.current.segments).toHaveLength(0)
  })

  it('renews a confirmed replacement already in flight when the access rules change', async () => {
    const { result } = await renderReady()
    const route = makeTestRoute({ profile: 'gravel', routing_engine: 'badrouter' })
    route.segments[0].gpx_original = true
    act(() => result.current.loadRoute(route))
    computeInternalRouteMock.mockReturnValueOnce(new Promise(() => {}))
    await act(async () => result.current.profile.setAndRecalculate({ profile: 'mtb' }, { replaceOriginals: true }))
    const request = computeInternalRouteMock.mock.calls.at(-1)!
    act(() => result.current.togglePathBans())
    await act(async () => result.current.pathBanPrompt!.confirm())
    expect(request[4].aborted).toBe(true)
    expect(computeInternalRouteMock.mock.calls.at(-1)?.[5]).toBe(true)
  })

  it('restores a confirmed choice on redo and keeps it when moving a point', async () => {
    const { result } = await renderReady()
    act(() => result.current.loadRoute(makeTestRoute({ profile: 'mtb', routing_engine: 'badrouter' })))
    act(() => result.current.togglePathBans())
    expect(result.current.ignorePathBans).toBe(false)
    act(() => result.current.pathBanPrompt!.cancel())
    expect(computeInternalRouteMock).not.toHaveBeenCalled()
    const line = okRoute([
      [1, 1],
      [1.01, 1],
    ])
    Object.assign(line.features[0].properties, { ignored_path_bans_m: 25 })
    computeInternalRouteMock.mockResolvedValue(line)
    act(() => result.current.togglePathBans())
    await act(async () => result.current.pathBanPrompt!.confirm())
    expect(result.current.ignoredPathBansM).toBe(25)
    await act(async () => result.current.moveWaypoint('wp1', [1, 1]))
    expect(computeInternalRouteMock.mock.calls.at(-1)?.[5]).toBe(true)
    expect(result.current.profile.config).toEqual({ profile: 'mtb' })
    act(() => result.current.undo())
    act(() => result.current.undo())
    expect(result.current.ignorePathBans).toBe(false)
    const calls = computeInternalRouteMock.mock.calls.length
    act(() => result.current.redo())
    expect(result.current.pathBanPrompt).toBeNull()
    expect(computeInternalRouteMock).toHaveBeenCalledTimes(calls)
    expect(result.current.ignorePathBans).toBe(true)
    await act(async () => result.current.togglePathBans())
    expect(result.current.pathBanPrompt).toBeNull()
    expect(result.current.ignorePathBans).toBe(false)
    expect(computeInternalRouteMock.mock.calls.at(-1)?.[5]).toBeUndefined()
  })
})
