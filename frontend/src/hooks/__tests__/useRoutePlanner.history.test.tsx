import { beforeEach, describe, expect, it, vi } from 'vitest'
import { act, renderHook, waitFor } from '@testing-library/react'
import type { Capabilities, PlannedRoute } from '@/api/routes'
import {
  createCurrentStateFixture,
  ends,
  failedLegs,
  getElevationAtVerticesChunkedMock,
  holdRequests,
  legs,
  makeProfileSeg,
  makeTestRoute,
  savedRoute,
  useRoutePlanner,
} from './useRoutePlanner.test-support'

const storedProfile = () => localStorage.getItem('skadia-routing-profile')
const place: [number, number] = [47.05, 11.05]

describe('useRoutePlanner undoes and redoes edits', () => {
  const { reset, wrapper, renderReady } = createCurrentStateFixture()

  beforeEach(async () => {
    await reset()
  })

  async function renderWith(route?: PlannedRoute) {
    const { result } = await renderReady()
    const requests = await holdRequests()
    if (route) await act(async () => result.current.loadRoute(route))
    const run = (action: (planner: typeof result.current) => unknown) =>
      act(async () => void (await action(result.current)))
    return { result, requests, run }
  }

  it('gives every state exactly its lines when undo comes before the answers', async () => {
    const { result, requests, run } = await renderWith()
    await act(async () => {
      for (const lat of [47, 47.1, 47.2]) result.current.addWaypoint([lat, 11])
    })
    expect(requests).toHaveLength(2)
    await run(planner => planner.undo())
    expect(requests.map(request => request.signal?.aborted)).toEqual([false, true])
    await requests[0].succeed()
    expect(ends(result)).toEqual([[11, 47.1]])
    expect(result.current).toMatchObject({ isCalculating: false, undoStep: 'addWaypoint', redoStep: 'addWaypoint' })

    await run(planner => planner.undo())
    expect(result.current.segments).toEqual([])
    expect(result.current.waypoints).toHaveLength(1)

    await run(planner => planner.redo())
    await run(planner => planner.redo())
    // The first line has arrived meanwhile, the cancelled one is requested again.
    expect(requests).toHaveLength(3)
    expect(requests[2]).toMatchObject({ from: [47.1, 11], to: [47.2, 11] })
    await requests[2].succeed()
    expect(ends(result)).toEqual([
      [11, 47.1],
      [11, 47.2],
    ])
    expect(result.current).toMatchObject({ isCalculating: false, canRedo: false })
  })

  it('returns to the old lines during a recalculation and completes it after redo', async () => {
    const { result, requests, run } = await renderWith(savedRoute(['a', 'b', 'c', 'd', 'e', 'f']))
    const { segments } = result.current
    await run(planner => planner.profile.setAndRecalculate({ profile: 'mtb' }))
    await requests[0].succeed()
    expect(requests).toHaveLength(3)

    await run(planner => planner.undo())
    expect(result.current.segments).toBe(segments)
    expect(result.current).toMatchObject({ isCalculating: false, profile: { name: 'hiking' } })
    expect(requests.slice(1).every(request => request.signal?.aborted)).toBe(true)
    expect(requests).toHaveLength(3)

    await run(planner => planner.redo())
    // Four legs are left, two at a time.
    for (let i = 3; i < 6; i++) await requests[i].succeed()
    await requests[6].fail()
    expect(requests).toHaveLength(7)
    expect(requests.slice(3).every(request => request.profile === 'mtb')).toBe(true)
    expect(failedLegs(result)).toEqual(['e-f'])
    expect(result.current.isCalculating).toBe(false)
  })

  it('does not take a cancelled elevation request for a line without elevations', async () => {
    const answers: ((profile: unknown) => void)[] = []
    getElevationAtVerticesChunkedMock.mockImplementation(
      (_line, _toast, signal: AbortSignal) =>
        new Promise((resolve, reject) => {
          answers.push(resolve)
          signal.addEventListener('abort', () => reject(new Error('aborted')))
        }),
    )
    const { result, requests, run } = await renderWith()
    await run(planner => planner.addWaypoint([47, 11]))
    await run(planner => planner.addWaypoint([47.1, 11]))
    await requests[0].succeed()
    expect(answers).toHaveLength(1)

    await run(planner => planner.undo())
    await run(planner => planner.redo())
    expect(result.current.canSave).toBe(false)
    expect(answers).toHaveLength(2)
    const profile = [
      { dist_m: 0, ele_m: 500 },
      { dist_m: 1000, ele_m: 520 },
    ]
    await act(async () => answers[1](profile))
    expect(result.current.segments[0].elevation_profile).toEqual(profile)
    expect(result.current.canSave).toBe(true)
  })

  it('loads the elevations of a line once for all states that contain it', async () => {
    const answers: ((profile: unknown) => void)[] = []
    getElevationAtVerticesChunkedMock.mockImplementation(() => new Promise(resolve => answers.push(resolve)))
    const { result, requests, run } = await renderWith()
    for (const lat of [47, 47.1, 47.2]) await run(planner => planner.addWaypoint([lat, 11]))
    await requests[0].succeed()
    await requests[1].succeed()
    const profile = [
      { dist_m: 0, ele_m: 500 },
      { dist_m: 1000, ele_m: 520 },
    ]
    for (const answer of answers) await act(async () => answer(profile))
    const loads = answers.length

    await run(planner => planner.undo())
    expect(result.current.segments.map(segment => segment.elevation_profile)).toEqual([profile])
    expect(result.current.canSave).toBe(true)
    expect(answers).toHaveLength(loads)
  })

  it('calculates a leg once for all states when the router is replaced', async () => {
    const { getCapabilities } = await import('@/api/routes')
    const { features, ...others } = await getCapabilities()
    const badrouter = { configured: true, available: false }
    let arrive!: () => void
    vi.mocked(getCapabilities).mockReturnValueOnce(
      new Promise<Capabilities>(resolve => {
        arrive = () => resolve({ ...others, badrouter: false, features: { ...features, badrouter } } as Capabilities)
      }),
    )
    const { result } = renderHook(() => useRoutePlanner(), { wrapper })
    const requests = await holdRequests()
    await act(async () => {
      for (const lat of [47, 47.1, 47.2]) result.current.addWaypoint([lat, 11])
    })
    expect(requests).toHaveLength(0)
    await act(async () => arrive())
    await waitFor(() => expect(requests).toHaveLength(2))
    expect(requests.map(request => request.profile)).toEqual(Array(2).fill('brouter:hiking-mountain'))
    for (const request of requests) await request.succeed()

    await act(async () => result.current.undo())
    expect(result.current).toMatchObject({ routingEngine: 'brouter', isCalculating: false })
    expect(ends(result)).toEqual([[11, 47.1]])
    expect(requests).toHaveLength(2)
  })

  it('inserts and places a waypoint in one step and calculates once', async () => {
    const { result, requests, run } = await renderWith(savedRoute(['a', 'b']))
    await run(planner => planner.insertViaWaypoint('a', place))
    expect(requests).toHaveLength(0)
    expect(result.current).toMatchObject({ undoStep: 'insertWaypoint', canSave: false })
    await run(planner => planner.moveWaypoint(planner.waypoints[1].id, [47.06, 11.06]))
    expect(requests.map(request => [request.from, request.to])).toEqual([
      [
        [47, 11],
        [47.06, 11.06],
      ],
      [
        [47.06, 11.06],
        [47.1, 11.1],
      ],
    ])

    await run(planner => planner.undo())
    expect(legs(result)).toEqual(['a-b'])
    expect(result.current).toMatchObject({ canUndo: false, hasUnsavedChanges: false, redoStep: 'insertWaypoint' })
  })

  it('drops a waypoint that is still being placed and keeps the history', async () => {
    const { result, requests, run } = await renderWith(savedRoute(['a', 'b', 'c']))
    await run(planner => planner.moveWaypoint('c', [47.3, 11.3]))
    await run(planner => planner.undo())
    await run(planner => planner.insertViaWaypoint('a', place))
    await run(planner => planner.cancelStep())
    expect(legs(result)).toEqual(['a-b', 'b-c'])
    expect(result.current).toMatchObject({ canUndo: false, redoStep: 'moveWaypoint', isCalculating: false })
    expect(requests).toHaveLength(1)
  })

  it('leaves no gap when another edit ends the insertion', async () => {
    const { result, requests, run } = await renderWith(savedRoute(['a', 'b', 'c']))
    await run(planner => planner.insertViaWaypoint('a', place))
    await run(planner => planner.removeWaypoint('c'))
    await run(planner => planner.undo())
    expect(result.current).toMatchObject({ undoStep: 'insertWaypoint', isCalculating: true })
    for (const request of requests.filter(({ signal }) => !signal?.aborted)) await request.succeed()
    const inserted = result.current.waypoints[1].id
    expect(legs(result)).toEqual([`a-${inserted}`, `${inserted}-b`, 'b-c'])
  })

  it('takes edits without an effect for no step', async () => {
    const { result, run } = await renderWith(savedRoute(['a', 'b']))
    const { waypoints } = result.current
    await run(planner => planner.reorderWaypoints(waypoints))
    await run(planner => planner.profile.setAndRecalculate({ profile: 'hiking' }))
    await run(planner => planner.setRoutingEngine('badrouter'))
    await run(planner => planner.setBrouterProfile(planner.brouterProfile))
    await run(planner => planner.removeWaypoint('unknown'))
    expect(result.current.insertViaWaypoint('b', place)).toBeNull()
    await run(planner => planner.retryFailedLegs())
    await run(planner => planner.clearError())
    expect(result.current).toMatchObject({ canUndo: false, hasUnsavedChanges: false })
  })

  it('names each step', async () => {
    const { result, requests, run } = await renderWith(savedRoute(['a', 'b', 'c']))
    const leg = { from: 'a', to: 'b' }
    const edits: [string, (planner: typeof result.current) => unknown][] = [
      ['drawLeg', planner => planner.makeSegmentOffroad(leg)],
      ['shapeLeg', planner => planner.insertControlPoint(leg, 0, [47.06, 11.04])],
      ['shapeLeg', planner => planner.updateControlPoint(leg, 1, [47.07, 11.04])],
      ['shapeLeg', planner => planner.removeControlPoint(leg, 1)],
      ['routeLeg', planner => planner.putSegmentOnWays(leg)],
      ['reorderWaypoints', planner => planner.reorderWaypoints([...planner.waypoints].reverse())],
      ['removeWaypoint', planner => planner.removeWaypoint('b')],
      ['changeEngine', planner => planner.setRoutingEngine('brouter')],
      ['changeProfile', planner => planner.setBrouterProfile('trekking')],
      ['clear', planner => planner.clear()],
    ]
    for (const [step, edit] of edits) {
      await run(edit)
      expect(result.current.undoStep).toBe(step)
    }
    const seen = [result.current.undoStep]
    while (result.current.canUndo) {
      await run(planner => planner.undo())
      seen.push(result.current.undoStep)
    }
    expect(seen).toEqual([...edits.map(([step]) => step).reverse(), null])
    expect(legs(result)).toEqual(['a-b', 'b-c'])
    expect(result.current.isCalculating).toBe(false)
    expect(requests.at(-1)?.signal?.aborted).toBe(true)
  })

  it('lets the profile of the browser follow, but not while loading a route', async () => {
    const { result, run } = await renderWith(savedRoute(['a', 'b']))
    expect(storedProfile()).toBeNull()
    await run(planner => planner.profile.setAndRecalculate({ profile: 'mtb' }))
    await run(planner => planner.undo())
    expect(result.current.profile.name).toBe('hiking')
    expect(storedProfile()).toBe('hiking')
    await run(planner => planner.redo())
    expect(storedProfile()).toBe('mtb')
  })

  it('keeps a closed failure notice closed, but only in the state that was shown', async () => {
    const { result, requests, run } = await renderWith(savedRoute(['a', 'b', 'c']))
    await run(planner => planner.moveWaypoint('a', [47.01, 11.01]))
    await requests[0].fail()
    await run(planner => planner.addWaypoint([47.4, 11.4]))
    await requests[1].succeed()
    await run(planner => planner.clearError())
    expect(failedLegs(result)).toEqual([])
    await run(planner => planner.undo())
    expect(failedLegs(result)).toEqual(['a-b'])
    await run(planner => planner.redo())
    expect(failedLegs(result)).toEqual([])
  })

  describe('and saving', () => {
    async function holdSave(method: 'createRoute' | 'updateRoute') {
      const routes = await import('@/api/routes')
      let release!: () => void
      vi.mocked(routes[method]).mockImplementationOnce(
        (...args: unknown[]) =>
          new Promise(resolve => {
            const payload = args.at(-1) as Partial<PlannedRoute>
            release = () => resolve({ ...makeTestRoute(), ...payload, id: 'created', name: 'Seerunde', version: 1 })
          }),
      )
      return () => act(async () => release())
    }

    it('knows the saved route in every state of the edit', async () => {
      const { result, run } = await renderWith()
      await run(planner => planner.loadRouteDraft(savedRoute(['a', 'b', 'c'])))
      expect(result.current.hasUnsavedChanges).toBe(false)
      await run(planner => planner.removeWaypoint('c'))
      expect(result.current.hasUnsavedChanges).toBe(true)
      const finish = await holdSave('createRoute')
      await run(planner => void planner.profile.saveRouteAsync({ sport_type: 'cycling' }))
      await finish()
      expect(result.current).toMatchObject({ hasUnsavedChanges: false, editingRouteId: 'created' })

      await run(planner => planner.undo())
      expect(result.current).toMatchObject({
        hasUnsavedChanges: true,
        editingRouteId: 'created',
        sportType: 'cycling',
      })
      await run(planner => planner.redo())
      expect(result.current.hasUnsavedChanges).toBe(false)
    })

    it.each(['undo', 'clear'] as const)(
      'marks the state that was sent as saved after %s during saving',
      async action => {
        const { result, run } = await renderWith(savedRoute(['a', 'b', 'c']))
        await run(planner => planner.removeWaypoint('c'))
        const finish = await holdSave('updateRoute')
        await run(planner => void planner.profile.saveRouteAsync({}))
        await run(planner => planner[action]())
        await finish()
        if (action === 'clear') {
          expect(result.current).toMatchObject({ editingRouteId: null, loadedRoute: null, hasUnsavedChanges: false })
          await run(planner => planner.undo())
        } else {
          expect(result.current).toMatchObject({ editingRouteId: 'created', hasUnsavedChanges: true })
          await run(planner => planner.redo())
        }
        expect(result.current).toMatchObject({ editingRouteId: 'created', hasUnsavedChanges: false })
      },
    )

    it.each(['before', 'after'])('counts a line that arrives %s the answer to saving as a change', async order => {
      const { result, requests, run } = await renderWith(savedRoute(['a', 'b', 'c']))
      await run(planner => planner.moveWaypoint('a', [47.01, 11.01]))
      await requests[0].fail()
      const finish = await holdSave('updateRoute')
      await run(planner => void planner.profile.saveRouteAsync({}))
      if (order === 'after') await finish()
      await run(planner => planner.retryFailedLegs())
      await requests[1].succeed()
      if (order === 'before') await finish()
      expect(legs(result)).toEqual(['a-b', 'b-c'])
      expect(result.current).toMatchObject({ editingRouteId: 'created', hasUnsavedChanges: true })
    })

    it('stays saved when the leg fails again', async () => {
      const { result, requests, run } = await renderWith(savedRoute(['a', 'b', 'c']))
      await run(planner => planner.moveWaypoint('a', [47.01, 11.01]))
      await requests[0].fail()
      const finish = await holdSave('updateRoute')
      await run(planner => void planner.profile.saveRouteAsync({}))
      await finish()
      await run(planner => planner.retryFailedLegs())
      await requests[1].fail()
      expect(failedLegs(result)).toEqual(['a-b'])
      expect(result.current.hasUnsavedChanges).toBe(false)
    })

    it('lets an earlier state be saved once its elevations were updated', async () => {
      const profile = [
        { dist_m: 0, ele_m: 500 },
        { dist_m: 1000, ele_m: 520 },
      ]
      // The request at loading stays open.
      getElevationAtVerticesChunkedMock.mockImplementationOnce(() => new Promise(() => {}))
      getElevationAtVerticesChunkedMock.mockResolvedValue(profile)
      const { result, run } = await renderWith({ ...savedRoute(['a', 'b']), route_schema_version: 0 })
      await run(planner => planner.addWaypoint([47.2, 11.2]))
      expect(result.current.lazyFillInProgress).toBe(true)
      await run(planner => void planner.forceMigrateAndSave())
      await run(planner => planner.undo())
      expect(result.current.segments[0].elevation_profile).toEqual(profile)
      expect(result.current).toMatchObject({ lazyFillInProgress: false, canSave: true })
    })

    it('does not count what the planner completes by itself as a change', async () => {
      let answer!: (profile: unknown) => void
      getElevationAtVerticesChunkedMock.mockImplementationOnce(() => new Promise(resolve => (answer = resolve)))
      const { result, run } = await renderWith(
        makeTestRoute({ route_schema_version: 0, segments: [makeProfileSeg('wp1', 'wp2', 12000)] }),
      )
      await act(async () =>
        answer([
          { dist_m: 0, ele_m: 500 },
          { dist_m: 12000, ele_m: 520 },
        ]),
      )
      expect(result.current).toMatchObject({ hasUnsavedChanges: false, canUndo: false })
      await run(planner => planner.removeWaypoint('wp2'))
      await run(planner => planner.undo())
      expect(result.current.segments[0].elevation_profile).toHaveLength(2)
      expect(result.current.hasUnsavedChanges).toBe(false)
    })
  })

  it('starts over when a route is loaded or the planner is closed', async () => {
    const { result, run } = await renderWith(savedRoute(['a', 'b', 'c']))
    await run(planner => planner.removeWaypoint('c'))
    await run(planner => planner.loadRoute(savedRoute(['a', 'b'])))
    expect(result.current).toMatchObject({ canUndo: false, hasUnsavedChanges: false })
    await run(planner => planner.removeWaypoint('b'))
    await run(planner => planner.close())
    expect(result.current).toMatchObject({ canUndo: false, hasUnsavedChanges: false, waypoints: [] })
  })
})
