import { useCallback } from 'react'
import type { RouteSegment, RouteWaypoint } from '@/api/routes'
import { legEnds, rebuildOffroadGeometry } from './geometry'
import { legKey, withDrawnLeg, withPendingLegs } from './legWork'
import type { PlannerActions, SegmentKey } from './state'

/** A straight line between two waypoints that replaces a routed or missing one. */
function drawnSegment(existing: RouteSegment | undefined, [from, to]: [RouteWaypoint, RouteWaypoint]): RouteSegment {
  return rebuildOffroadGeometry({
    ...(existing ?? { smooth: true, distance_m: 0 }),
    from_waypoint: from.id,
    to_waypoint: to.id,
    mode: 'offroad',
    control_points: [from.latlng, to.latlng],
    // Way details and elevations belong to the replaced line.
    sub_segments: [],
    elevation_profile: undefined,
    elevation_gain: 0,
    elevation_loss: 0,
  })
}

const matches = (key: SegmentKey) => (seg: RouteSegment) => seg.from_waypoint === key.from && seg.to_waypoint === key.to

type ControlPoint = RouteWaypoint['latlng']

export function useOffroadEditing({ getState, updateState }: PlannerActions) {
  // Also usable after a failed calculation, when the segment has no geometry yet.
  const makeSegmentOffroad = useCallback(
    (key: SegmentKey) => {
      updateState(s => {
        const ends = legEnds(s.waypoints, key.from, key.to)
        if (!ends) return s
        const drawn = withDrawnLeg(s, drawnSegment(s.segments.find(matches(key)), ends))
        // The profile of the route holds the elevations of the replaced line.
        return { ...drawn, effectiveProfile: null }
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
      if (segment.mode === 'routed') return makeSegmentOffroad(key)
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
        const points = [...(segment?.control_points ?? [])]
        if (!segment || !edit(points)) return s
        const drawn = withDrawnLeg(s, rebuildOffroadGeometry({ ...segment, control_points: points }))
        return { ...drawn, effectiveProfile: null }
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
