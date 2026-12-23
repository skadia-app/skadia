import { act } from '@testing-library/react'
import { expect, it, vi } from 'vitest'
import type { PlannedRoute, RouteSegment } from '@/api/routes'
import { cumulativeDistancesM } from '@/lib/geoUtils'
import { makePlannedRoute, renderPlanner } from './planner.test-support'

const [, DEGREE_M] = cumulativeDistancesM([
  [11, 47],
  [11, 48],
])
/** A place so many metres north of the start. */
const place = (metres: number) => [11, 47 + metres / DEGREE_M]
const flat = (...metres: number[]) => metres.map(dist_m => ({ dist_m, ele_m: 500 + dist_m / 100 }))

/** 1 km with elevations, 4 km without, and 1 km with elevations. */
function routeWithGap(overrides: Partial<PlannedRoute> = {}) {
  const ends = [0, 1000, 5000, 6000]
  return makePlannedRoute({
    waypoints: ends.map((metres, i) => ({
      id: `wp${i}`,
      latlng: [place(metres)[1], place(metres)[0]],
      type: i === 0 ? 'start' : i === ends.length - 1 ? 'end' : 'via',
    })),
    segments: ends.slice(1).map((end, i): RouteSegment => {
      const lengthM = end - ends[i]
      return {
        from_waypoint: `wp${i}`,
        to_waypoint: `wp${i + 1}`,
        mode: 'routed',
        geometry: { type: 'LineString', coordinates: [place(ends[i]), place(end)] },
        control_points: [],
        smooth: false,
        distance_m: lengthM,
        elevation_gain: 0,
        elevation_loss: 0,
        elevation_profile: i === 1 ? null : flat(0, lengthM),
      }
    }),
    ...overrides,
  })
}

async function openChart(draft: PlannedRoute) {
  const { page } = await renderPlanner({ draft })
  return {
    /** Metres from the start to the marker for a distance in the chart. */
    async markerAt(distM: number) {
      const { profile, routePlannerMapRef } = page()
      const { setHoverPoint } = routePlannerMapRef.current!
      const lengthM = profile.planner.totals.distance_m
      await act(async () => profile.handleProfileHover(distM / lengthM))
      const { lat } = vi.mocked(setHoverPoint).mock.lastCall![0]!
      return Math.round((lat - 47) * DEGREE_M)
    },
    /** Metres from the start to both ends of the section shown for a range in the chart. */
    async shownFor(startM: number, endM: number) {
      const { profile, routePlannerMapRef } = page()
      const { fitBoundsToBBox } = routePlannerMapRef.current!
      await act(async () => profile.handleProfileBrushZoom(startM, endM))
      const [, south, , north] = vi.mocked(fitBoundsToBBox).mock.lastCall![0]
      return [south, north].map(lat => Math.round((lat - 47) * DEGREE_M))
    },
  }
}

it.each([
  ['the elevations of its legs', routeWithGap()],
  ['the elevations it was saved with', routeWithGap({ elevation_profile: flat(0, 6000) })],
])('marks the place at the same distance where a leg has no elevations, with %s', async (_, draft) => {
  const chart = await openChart(draft)
  for (const distM of [0, 990, 1010, 1400, 3000, 4600, 4990, 5010, 6000]) {
    expect(await chart.markerAt(distM)).toBe(distM)
  }
})

it('shows the selected range of the chart also where a leg has no elevations', async () => {
  const chart = await openChart(routeWithGap())
  expect(await chart.shownFor(1200, 4800)).toEqual([1200, 4800])
  expect(await chart.shownFor(800, 1400)).toEqual([800, 1400])
  expect(await chart.shownFor(4600, 5500)).toEqual([4600, 5500])
  expect(await chart.shownFor(2000, 2500)).toEqual([2000, 2500])
})
