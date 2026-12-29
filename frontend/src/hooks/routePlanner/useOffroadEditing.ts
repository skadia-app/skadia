import { useCallback } from 'react'
import type { RouteSegment } from '@/api/routes'
import { isDrawn, legEnds, type ControlPoint } from './geometry'
import { isRouting, legKey, withDrawnLeg, withKeptDrawing, withPendingLegs } from './legWork'
import { isGpxOriginal } from './routeAxis'
import type { Planner, SegmentKey } from './state'
import type { EditOriginalOptions } from './useWaypointEditing'

const matches = (key: SegmentKey) => (seg: RouteSegment) => seg.from_waypoint === key.from && seg.to_waypoint === key.to

export function useOffroadEditing({ getState, commit, patchCurrent }: Planner) {
  /** Draws a leg, also after a failed calculation without a line. An existing drawing stays, even if a way was to replace it. */
  const makeSegmentOffroad = useCallback(
    (key: SegmentKey, options?: EditOriginalOptions) => {
      const { waypoints, segments } = getState()
      const ends = legEnds(waypoints, key.from, key.to)
      if (!ends) return
      const existing = segments.find(matches(key))
      if (existing && isGpxOriginal(existing) && !options?.replaceOriginals) return
      const isKept = existing ? isDrawn(existing) : false
      if (!isKept) commit('drawLeg', s => withDrawnLeg(s, ends))
      else if (isRouting(getState(), legKey(...ends))) commit('drawLeg', s => withKeptDrawing(s, legKey(...ends)))
      // Only the message about the way that was not found goes.
      else patchCurrent(s => withKeptDrawing(s, legKey(...ends)))
    },
    [getState, commit, patchCurrent],
  )

  /** Lets a way replace a drawing, which stays until the way is there. */
  const putSegmentOnWays = useCallback(
    (key: SegmentKey) => {
      commit('routeLeg', s => {
        const ends = legEnds(s.waypoints, key.from, key.to)
        const segment = s.segments.find(matches(key))
        if (!ends || !segment || !isDrawn(segment) || isRouting(s, legKey(...ends))) return s
        return withPendingLegs(s, [legKey(...ends)])
      })
    },
    [commit],
  )

  const editControlPoints = useCallback(
    (key: SegmentKey, edit: (points: ControlPoint[]) => boolean) => {
      commit('shapeLeg', s => {
        const segment = s.segments.find(matches(key))
        const ends = legEnds(s.waypoints, key.from, key.to)
        const points = [...(segment?.control_points ?? [])]
        if (!segment || !isDrawn(segment) || !ends || !edit(points)) return s
        return withDrawnLeg(s, ends, points, segment)
      })
    },
    [commit],
  )

  const updateControlPoint = useCallback(
    (key: SegmentKey, index: number, latlng: ControlPoint) => {
      editControlPoints(key, points => {
        if (index < 0 || index >= points.length) return false
        points[index] = latlng
        return true
      })
    },
    [editControlPoints],
  )

  const insertControlPoint = useCallback(
    (key: SegmentKey, afterIndex: number, latlng: ControlPoint) => {
      editControlPoints(key, points => {
        points.splice(afterIndex + 1, 0, latlng)
        return true
      })
    },
    [editControlPoints],
  )

  const removeControlPoint = useCallback(
    (key: SegmentKey, index: number) => {
      editControlPoints(key, points => {
        if (index < 0 || index >= points.length) return false
        points.splice(index, 1)
        return true
      })
    },
    [editControlPoints],
  )

  return { putSegmentOnWays, makeSegmentOffroad, updateControlPoint, insertControlPoint, removeControlPoint }
}
