import { useCallback } from 'react'
import type { RouteSegment } from '@/api/routes'
import { isDrawn, legEnds, type ControlPoint } from './geometry'
import { isRouting, legKey, withDrawnLeg, withKeptDrawing, withPendingLegs } from './legWork'
import type { PlannerActions, SegmentKey } from './state'

const matches = (key: SegmentKey) => (seg: RouteSegment) => seg.from_waypoint === key.from && seg.to_waypoint === key.to

export function useOffroadEditing({ updateState }: PlannerActions) {
  /** Draws a leg, also after a failed calculation without a line. An existing drawing stays, even if a way was to replace it. */
  const makeSegmentOffroad = useCallback(
    (key: SegmentKey) => {
      updateState(s => {
        const ends = legEnds(s.waypoints, key.from, key.to)
        if (!ends) return s
        const isKept = s.segments.some(segment => matches(key)(segment) && isDrawn(segment))
        return isKept ? withKeptDrawing(s, legKey(...ends)) : withDrawnLeg(s, ends)
      })
    },
    [updateState],
  )

  /** Lets a way replace a drawing, which stays until the way is there. */
  const putSegmentOnWays = useCallback(
    (key: SegmentKey) => {
      updateState(s => {
        const ends = legEnds(s.waypoints, key.from, key.to)
        const segment = s.segments.find(matches(key))
        if (!ends || !segment || !isDrawn(segment) || isRouting(s, legKey(...ends))) return s
        return withPendingLegs(s, [legKey(...ends)])
      })
    },
    [updateState],
  )

  const editControlPoints = useCallback(
    (key: SegmentKey, edit: (points: ControlPoint[]) => boolean) => {
      updateState(s => {
        const segment = s.segments.find(matches(key))
        const ends = legEnds(s.waypoints, key.from, key.to)
        const points = [...(segment?.control_points ?? [])]
        if (!segment || !isDrawn(segment) || !ends || !edit(points)) return s
        return withDrawnLeg(s, ends, points, segment)
      })
    },
    [updateState],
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
