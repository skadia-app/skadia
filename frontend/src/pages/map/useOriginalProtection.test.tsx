import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, renderHook } from '@testing-library/react'
import type { ReactNode } from 'react'
import { describe, expect, it, vi } from 'vitest'
import type { RouteSegment, RouteWaypoint } from '@/api/routes'
import type { useRoutePlanner } from '@/hooks/useRoutePlanner'
import { originalLeg } from '@/hooks/routePlanner/gpxOriginal'
import { splitAtWaypoints } from '@/hooks/routePlanner/waypointLegs'
import { cumulativeDistancesM } from '@/lib/geoUtils'
import { makeFakeRoute } from '@/test-utils/routeFixtures'
import { useOriginalProtection } from './useOriginalProtection'

type PlannerStub = ReturnType<typeof useRoutePlanner>

function makePlannerStub(overrides: {
  waypoints: RouteWaypoint[]
  segments: RouteSegment[]
  loadedSegments: RouteSegment[]
  revision?: number
  serverVersion?: number
  canSave?: boolean
  editSession?: symbol
  saveRoute?: ReturnType<typeof vi.fn>
}): PlannerStub {
  const saveRoute = overrides.saveRoute ?? vi.fn()
  const loadedRoute = makeFakeRoute({
    id: 'gpx-route',
    version: overrides.serverVersion ?? 1,
    waypoints: overrides.waypoints,
    segments: overrides.loadedSegments,
  })
  return {
    waypoints: overrides.waypoints,
    segments: overrides.segments,
    loadedRoute,
    editSession: overrides.editSession ?? Symbol('edit'),
    revision: overrides.revision ?? 2,
    canSave: overrides.canSave ?? true,
    needsOriginalReplacementConfirmationOnSave: false,
    routingEngine: 'badrouter',
    brouterProfile: 'hiking-mountain',
    profile: {
      config: { profile: 'hiking' },
      name: 'hiking',
      setAndRecalculate: vi.fn(),
      saveRoute,
      saveRouteAsync: vi.fn(),
      prepareGpxSave: vi.fn(),
      gpxSave: {} as PlannerStub['profile']['gpxSave'],
      isSaving: false,
    },
    moveWaypoint: vi.fn(),
    removeWaypoint: vi.fn(),
    insertViaWaypoint: vi.fn(),
    reorderWaypoints: vi.fn(),
    makeSegmentOffroad: vi.fn(),
    setBrouterProfile: vi.fn(),
    setRoutingEngine: vi.fn(),
    wouldRecalculateEngine: vi.fn(() => false),
    clear: vi.fn(),
    loadSuggestion: vi.fn(),
  } as unknown as PlannerStub
}

function createWrapper() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return function Wrapper({ children }: { children: ReactNode }) {
    return <QueryClientProvider client={client}>{children}</QueryClientProvider>
  }
}

describe('useOriginalProtection shared save replacement decision', () => {
  const coords: [number, number][] = [
    [11.0, 47.0],
    [11.005, 47.0],
    [11.01, 47.0],
    [11.015, 47.0],
  ]
  const elevations: (number | null)[] = [500, 510, null, 530]
  const savedSeg = originalLeg(
    'a',
    'd',
    coords,
    cumulativeDistancesM(coords).map((dist_m, i) => ({ dist_m, ele_m: elevations[i] })),
  )
  const wpsSplitB: RouteWaypoint[] = [
    { id: 'a', type: 'start', latlng: [47.0, 11.0] },
    { id: 'b', type: 'via', latlng: [47.0, 11.005] },
    { id: 'd', type: 'end', latlng: [47.0, 11.015] },
  ]
  const [segAB, segBD] = splitAtWaypoints(savedSeg, wpsSplitB, [1])
  const replacedBD: RouteSegment = { ...segBD, gpx_original: undefined }

  it('uses the same partial replacement decision, count and highlight for normal save and save-before-switch', async () => {
    const saveRoute = vi.fn()
    const editSession = Symbol('session')
    const planner = makePlannerStub({
      waypoints: wpsSplitB,
      segments: [segAB, replacedBD],
      loadedSegments: [savedSeg],
      revision: 3,
      serverVersion: 4,
      editSession,
      saveRoute,
    })

    // 1. Normal save path (unpaused)
    const normal = renderHook(() => useOriginalProtection(planner, false), { wrapper: createWrapper() })
    act(() => normal.result.current.actions.saveExistingRoute())

    const normalPrompt = normal.result.current.prompt
    expect(normalPrompt).toMatchObject({
      kind: 'save',
      revision: 3,
      serverVersion: 4,
      affectedCount: 1,
      wholeRoute: false,
      highlightLines: [
        [
          [11.005, 47.0],
          [11.01, 47.0],
          [11.015, 47.0],
        ],
      ],
    })
    expect(normal.result.current.highlightLines).toEqual(normalPrompt?.highlightLines)
    expect(saveRoute).not.toHaveBeenCalled()

    act(() => normal.result.current.confirm())
    expect(saveRoute).toHaveBeenCalledWith({}, { replaceOriginal: true, expectedRevision: 3, expectedServerVersion: 4 })
    expect(normal.result.current.prompt).toBeNull()

    // 2. Save-before-switch path (paused while GPX preview is open)
    const sw = renderHook(() => useOriginalProtection(planner, true), { wrapper: createWrapper() })
    let decisionPromise!: Promise<boolean>
    act(() => {
      decisionPromise = sw.result.current.confirmSaveForSwitch()
    })

    const switchPrompt = sw.result.current.prompt
    expect(switchPrompt).toMatchObject({
      kind: 'save',
      beforeSwitch: true,
      revision: 3,
      serverVersion: 4,
      affectedCount: 1,
      wholeRoute: false,
      highlightLines: normalPrompt?.highlightLines,
    })
    expect(sw.result.current.highlightLines).toEqual(normalPrompt?.highlightLines)

    act(() => sw.result.current.confirm())
    await expect(decisionPromise).resolves.toBe(true)
    expect(sw.result.current.prompt).toBeNull()
  })

  it('reports multiple partial stretches consistently across both save paths', async () => {
    const wpsBC: RouteWaypoint[] = [
      { id: 'a', type: 'start', latlng: [47.0, 11.0] },
      { id: 'b', type: 'via', latlng: [47.0, 11.005] },
      { id: 'c', type: 'via', latlng: [47.0, 11.01] },
      { id: 'd', type: 'end', latlng: [47.0, 11.015] },
    ]
    const [first, middle, last] = splitAtWaypoints(savedSeg, wpsBC, [1, 2])
    const planner = makePlannerStub({
      waypoints: wpsBC,
      segments: [{ ...first, gpx_original: undefined }, middle, { ...last, gpx_original: undefined }],
      loadedSegments: [savedSeg],
    })

    const expectedLines = [
      [
        [11.0, 47.0],
        [11.005, 47.0],
      ],
      [
        [11.01, 47.0],
        [11.015, 47.0],
      ],
    ]

    const normal = renderHook(() => useOriginalProtection(planner, false), { wrapper: createWrapper() })
    act(() => normal.result.current.actions.saveExistingRoute())
    expect(normal.result.current.prompt).toMatchObject({
      kind: 'save',
      affectedCount: 2,
      wholeRoute: false,
      highlightLines: expectedLines,
    })

    const sw = renderHook(() => useOriginalProtection(planner, true), { wrapper: createWrapper() })
    let switchPromise!: Promise<boolean>
    act(() => {
      switchPromise = sw.result.current.confirmSaveForSwitch()
    })
    expect(sw.result.current.prompt).toMatchObject({
      kind: 'save',
      affectedCount: 2,
      wholeRoute: false,
      highlightLines: expectedLines,
    })

    act(() => sw.result.current.cancel())
    await expect(switchPromise).resolves.toBe(false)
  })

  it('skips confirmation on both save paths when a split preserves all original edges', async () => {
    const saveRoute = vi.fn()
    const planner = makePlannerStub({
      waypoints: wpsSplitB,
      segments: [segAB, segBD],
      loadedSegments: [savedSeg],
      saveRoute,
    })

    const { result } = renderHook(() => useOriginalProtection(planner, false), { wrapper: createWrapper() })
    act(() => result.current.actions.saveExistingRoute())
    expect(result.current.prompt).toBeNull()
    expect(saveRoute).toHaveBeenCalledTimes(1)

    await expect(result.current.confirmSaveForSwitch()).resolves.toBe(true)
    expect(result.current.prompt).toBeNull()
  })

  it('reports wholeRoute only when all original edges are replaced and cancels stale switch prompts on undo', async () => {
    const editSession = Symbol('session')
    const initialPlanner = makePlannerStub({
      waypoints: wpsSplitB,
      segments: [{ ...segAB, gpx_original: undefined }, replacedBD],
      loadedSegments: [savedSeg],
      revision: 2,
      serverVersion: 1,
      editSession,
    })

    const { result, rerender } = renderHook(({ planner, paused }) => useOriginalProtection(planner, paused), {
      initialProps: { planner: initialPlanner, paused: true },
      wrapper: createWrapper(),
    })

    let switchPromise!: Promise<boolean>
    act(() => {
      switchPromise = result.current.confirmSaveForSwitch()
    })
    expect(result.current.prompt).toMatchObject({
      kind: 'save',
      affectedCount: 1,
      wholeRoute: true,
      highlightLines: [coords],
    })

    // Undo restores all originals -> prompt becomes stale and resolves switch confirmation to false.
    const undonePlanner = makePlannerStub({
      waypoints: wpsSplitB,
      segments: [segAB, segBD],
      loadedSegments: [savedSeg],
      revision: 1,
      serverVersion: 1,
      editSession,
    })
    rerender({ planner: undonePlanner, paused: true })
    expect(result.current.prompt).toBeNull()
    await expect(switchPromise).resolves.toBe(false)
  })
})
