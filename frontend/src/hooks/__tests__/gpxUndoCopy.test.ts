import { expect, it } from 'vitest'
import type { RouteWaypoint } from '@/api/routes'
import { cumulativeDistancesM } from '@/lib/geoUtils'
import { makeFakeRoute } from '@/test-utils/routeFixtures'
import { originalLeg, originalsPreserved } from '../routePlanner/gpxOriginal'
import { geometryAfterSave, restoredGeometry } from '../routePlanner/gpxUndoCopy'
import { INITIAL_STATE } from '../routePlanner/state'
import { splitAtWaypoints } from '../routePlanner/waypointLegs'

it('keeps the surviving part of a previously unsplit history leg protected after a partial replacement', () => {
  const waypoints: RouteWaypoint[] = [
    { id: 'a', type: 'start', latlng: [0, 0] },
    { id: 'c', type: 'end', latlng: [0, 2] },
  ]
  const via: RouteWaypoint = { id: 'b', type: 'via', latlng: [0, 1] }
  const coords = [
    [0, 0],
    [1, 0],
    [2, 0],
  ]
  const profile = cumulativeDistancesM(coords).map((dist_m, i) => ({ dist_m, ele_m: [0, null, 8][i] }))
  const original = originalLeg('a', 'c', coords, profile)
  const [first, second] = splitAtWaypoints(original, [waypoints[0], via, waypoints[1]], [1])
  const saved = makeFakeRoute({ segments: [first, { ...second, gpx_original: undefined }] })
  const previous = { ...INITIAL_STATE, waypoints, segments: [original] }
  const undo = { ...previous, ...geometryAfterSave(previous, 42, saved) }
  expect(undo.waypoints.map(w => w.latlng)).toEqual([
    [0, 0],
    [0, 1],
    [0, 2],
  ])
  expect(undo.segments.map(s => s.gpx_original)).toEqual([true, undefined])
  expect(originalsPreserved(saved.segments, undo.segments)).toBe('preserved')
  expect(restoredGeometry(undo, 42)).toEqual({ segments: [original], waypoints })
  expect(restoredGeometry(undo, 43)).toBeNull()
})
