import { useCallback } from 'react'
import type { RouteSegment } from '@/api/routes'
import { isDrawn, legEnds, type ControlPoint } from './geometry'
import { legKey, withDrawnLeg, withPendingLegs } from './legWork'
import type { PlannerActions, SegmentKey } from './state'

const matches = (key: SegmentKey) => (seg: RouteSegment) => seg.from_waypoint === key.from && seg.to_waypoint === key.to

export function useOffroadEditing({ getState, updateState }: PlannerActions) {
  // Also usable after a failed calculation, when the segment has no geometry yet.
  const makeSegmentOffroad = useCallback(
    (key: SegmentKey) => {
      updateState(s => {
        const ends = legEnds(s.waypoints, key.from, key.to)
        return ends ? withDrawnLeg(s, ends) : s
      })
    },
    [updateState],
  )

  const toggleOffroad = useCallback(
    (key: SegmentKey) => {
      const s = getState()
      const segment = s.segments.find(matches(key))
      const ends = legEnds(s.waypoints, key.from, key.to)
      if (!segment || !ends) return
      if (!isDrawn(segment)) return makeSegmentOffroad(key)
      const routed: RouteSegment = { ...segment, mode: 'routed', control_points: [] }
      updateState(prev =>
        withPendingLegs({ ...prev, segments: prev.segments.map(x => (x === segment ? routed : x)) }, [legKey(...ends)]),
      )
    },
    [getState, updateState, makeSegmentOffroad],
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

  return { toggleOffroad, makeSegmentOffroad, updateControlPoint, insertControlPoint, removeControlPoint }
}
