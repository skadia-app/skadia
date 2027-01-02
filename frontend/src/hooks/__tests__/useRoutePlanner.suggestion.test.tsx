import { act } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { PlannedRoute } from '@/api/routes'
import { readStoredProfile } from '@/hooks/routePlanner/profileNames'
import { suggestedLengthM, suggestedLine } from '@/hooks/routePlanner/suggestion'
import { makeFakeSuggestion } from '@/test-utils/routeFixtures'
import {
  computeInternalRouteMock,
  createCurrentStateFixture,
  type useRoutePlanner,
} from './useRoutePlanner.test-support'

const place = [12.0, 49.002]
const approachFrom = [place, [12.0, 49.001], [12.0, 49.0]]
const approachTo = [...approachFrom].reverse()
const line = [
  [12.0, 49.0, 500],
  [12.01, 49.0, 510],
  [12.01, 48.99, 510],
  [12.0, 49.0, 500],
]
// Loop of 2,957 m with an approach of 222 m at both ends.
const lengthM = 3401
const profile = [
  { dist_m: 0, ele_m: 520 },
  { dist_m: 222, ele_m: 500 },
  { dist_m: 1700, ele_m: 510 },
  { dist_m: 3179, ele_m: 500 },
  { dist_m: lengthM, ele_m: 520 },
]

const suggestionBesideWay = () =>
  makeFakeSuggestion({
    distance_m: 2957,
    geojson: {
      type: 'FeatureCollection',
      features: [
        {
          type: 'Feature',
          geometry: { type: 'LineString', coordinates: line },
          properties: {
            distance_m: 2957,
            total_distance_m: lengthM,
            approach_from: approachFrom,
            approach_to: approachTo,
            elevation_profile: profile,
          },
        },
      ],
    },
  })

describe('a suggested loop that starts beside the ways', () => {
  const { reset, renderReady } = createCurrentStateFixture()
  beforeEach(reset)

  const expectWholeLoop = (planner: ReturnType<typeof useRoutePlanner>) => {
    expect(planner.waypoints.map(w => w.latlng)).toEqual([
      [49.002, 12.0],
      [49.002, 12.0],
    ])
    expect(planner.segments[0]).toMatchObject({
      approach_from: approachFrom,
      approach_to: approachTo,
      total_distance_m: lengthM,
    })
    expect(planner.totals.distance_m).toBe(lengthM)
    expect(planner.elevationProfile).toEqual(profile)
  }

  it('starts and ends at the chosen place, also after undo and redo', async () => {
    const { result } = await renderReady()
    act(() => result.current.loadSuggestion(suggestionBesideWay()))
    expectWholeLoop(result.current)

    act(() => result.current.undo())
    expect(result.current.segments).not.toHaveLength(1)
    act(() => result.current.redo())
    expectWholeLoop(result.current)
  })

  it('ends at the chosen place when its line begins at a junction', async () => {
    const { result } = await renderReady()
    const suggestion = suggestionBesideWay()
    delete suggestion.geojson.features[0].properties!.approach_from
    act(() => result.current.loadSuggestion(suggestion))
    expect(result.current.waypoints.map(w => w.latlng)).toEqual([
      [49.0, 12.0],
      [49.002, 12.0],
    ])
    expect(result.current.segments[0].approach_to).toEqual(approachTo)
  })

  it('keeps the approaches when it is saved and opened again', async () => {
    const { createRoute } = await import('@/api/routes')
    const { result } = await renderReady()
    vi.mocked(createRoute).mockClear()
    act(() => result.current.loadSuggestion(suggestionBesideWay()))
    vi.mocked(createRoute).mockImplementationOnce(async route => ({ ...route, id: 'loop' }) as PlannedRoute)
    await act(async () => {
      await result.current.profile.saveRouteAsync({ name: 'Loop' })
    })
    const saved = vi.mocked(createRoute).mock.calls[0][0] as PlannedRoute
    expect(saved.total_distance_m).toBe(lengthM)

    act(() => result.current.loadRoute({ ...JSON.parse(JSON.stringify(saved)), id: 'loop', route_schema_version: 1 }))
    expectWholeLoop(result.current)
  })
})

describe('the routing profile of an accepted suggestion', () => {
  const { reset, renderReady } = createCurrentStateFixture()
  beforeEach(reset)
  const ride = () => ({ ...suggestionBesideWay(), profile: 'mtb' })

  it('replaces that of the planner until the step is undone', async () => {
    const { result } = await renderReady()
    act(() => result.current.profile.setAndRecalculate({ profile: 'hiking', uphill_cost: 9 }))
    act(() => result.current.loadSuggestion(ride()))
    expect(result.current.profile.config).toEqual({ profile: 'mtb' })
    expect(readStoredProfile()).toBe('mtb')

    act(() => result.current.undo())
    expect(result.current.profile.config).toEqual({ profile: 'hiking', uphill_cost: 9 })
    expect(readStoredProfile()).toBe('hiking')
    act(() => result.current.redo())
    expect(result.current.profile.name).toBe('mtb')
  })

  it('keeps the changed values of the same profile', async () => {
    const { result } = await renderReady()
    act(() => result.current.profile.setAndRecalculate({ profile: 'mtb', uphill_cost: 9 }))
    act(() => result.current.loadSuggestion(ride()))
    expect(result.current.profile.config).toEqual({ profile: 'mtb', uphill_cost: 9 })
  })

  it('keeps the actual suggestion settings over earlier settings with the same base', async () => {
    const { result } = await renderReady()
    act(() => result.current.profile.setAndRecalculate({ profile: 'mtb', max_mtb_scale: 3 }))
    const suggestion = {
      ...ride(),
      profile_id: 'own',
      profile_config: { profile: 'mtb', max_mtb_scale: 1, path_cost: 2 },
    }
    act(() => result.current.loadSuggestion(suggestion))
    expect(result.current.profile.config).toMatchObject({ ...suggestion.profile_config, profile_id: 'own' })
    await act(async () => result.current.addWaypoint([1, 2]))
    expect(computeInternalRouteMock.mock.lastCall?.[2]).toEqual(suggestion.profile_config)
  })

  it('is used for further legs and saved with the route', async () => {
    const { createRoute } = await import('@/api/routes')
    const { result } = await renderReady()
    vi.mocked(createRoute).mockClear()
    act(() => result.current.loadSuggestion(ride()))
    vi.mocked(createRoute).mockImplementationOnce(async route => ({ ...route, id: 'ride' }) as PlannedRoute)
    await act(async () => {
      await result.current.profile.saveRouteAsync({ name: 'Ride' })
    })
    expect(vi.mocked(createRoute).mock.calls[0][0]).toMatchObject({ profile: 'mtb', routing_engine: 'badrouter' })

    computeInternalRouteMock.mockClear()
    await act(async () => result.current.addWaypoint([49.01, 12.02]))
    expect(computeInternalRouteMock.mock.calls[0][2]).toMatchObject({ profile: 'mtb' })
  })

  it('stays as it is for an unknown profile', async () => {
    const { result } = await renderReady()
    act(() => result.current.loadSuggestion({ ...suggestionBesideWay(), profile: 'invented' }))
    expect(result.current.profile.name).toBe('hiking')
  })
})

describe('suggestedLengthM', () => {
  it('includes the approaches, like the planner', () => {
    expect(suggestedLengthM(suggestionBesideWay())).toBe(lengthM)
  })

  it('is the length of the ways without an approach', () => {
    expect(suggestedLengthM(makeFakeSuggestion())).toBe(11700)
  })
})

describe('suggestedLine', () => {
  it('runs from the chosen place and back to it', () => {
    const { coordinates } = suggestedLine(suggestionBesideWay())
    expect(coordinates).toEqual([...approachFrom.slice(0, -1), ...line, ...approachTo.slice(1)])
  })

  it('is empty without a line', () => {
    expect(suggestedLine(makeFakeSuggestion({ geojson: null })).coordinates).toEqual([])
  })
})
