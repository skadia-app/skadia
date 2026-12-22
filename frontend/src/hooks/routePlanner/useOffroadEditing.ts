import { useCallback } from 'react'
import type { RouteSegment, RouteWaypoint } from '@/api/routes'
import { getElevationAtVerticesChunked } from '@/api/elevation-chunked'
import { useToast } from '@/lib/toast'
import {
  densifyLineString,
  legEnds,
  rebuildOffroadGeometry,
  segmentsInWaypointOrder,
  withSampledElevations,
} from './geometry'
import { errorWithoutSegments, isSegment } from './routingErrors'
import type { PlannerActions, SegmentKey } from './state'

const OFFROAD_DENSIFY_STEP_M = 25

// Keep the dense geometry and the samples together so hover positions match
// the line. A new request supersedes only earlier fills of the same leg.
export function useOffroadElevation({ updateState }: PlannerActions) {
  const { addToast } = useToast()
  return useCallback(
    (segment: RouteSegment) => {
      void Promise.resolve().then(async () => {
        if (segment.mode !== 'offroad' || !segment.geometry) return
        const geometry = densifyLineString(segment.geometry, OFFROAD_DENSIFY_STEP_M)
        const profile = await getElevationAtVerticesChunked(geometry, addToast).catch(() => null)

        updateState(s => {
          // A new edit or a reload can replace a leg without changing its endpoints.
          const idx = s.segments.indexOf(segment)
          if (idx === -1) return s
          const segments = [...s.segments]
          segments[idx] = withSampledElevations({ ...segment, geometry }, profile)
          // Samples of an earlier line must not stay when the request fails.
          return { ...s, segments, effectiveProfile: profile?.length ? s.effectiveProfile : null }
        })
      })
    },
    [addToast, updateState],
  )
}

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

export function useOffroadEditing(
  { getState, updateState }: PlannerActions,
  calculateSegment: (from: RouteWaypoint, to: RouteWaypoint) => Promise<void>,
  scheduleFill: (segment: RouteSegment) => void,
) {
  // Also usable after a failed calculation, when the segment has no geometry yet.
  const makeSegmentOffroad = useCallback(
    (key: SegmentKey) => {
      const s = getState()
      const ends = legEnds(s.waypoints, key.from, key.to)
      if (!ends) return
      const isTarget = matches(key)
      const offroad = drawnSegment(s.segments.find(isTarget), ends)
      updateState(prev => ({
        ...prev,
        segments: segmentsInWaypointOrder([...prev.segments.filter(seg => !isTarget(seg)), offroad], prev.waypoints),
        // It holds the elevations of the replaced line.
        effectiveProfile: null,
        calculationError: errorWithoutSegments(prev.calculationError, isSegment(key.from, key.to)),
      }))
      scheduleFill(offroad)
    },
    [getState, updateState, scheduleFill],
  )

  const toggleOffroad = useCallback(
    (key: SegmentKey) => {
      const s = getState()
      const segment = s.segments.find(matches(key))
      const ends = legEnds(s.waypoints, key.from, key.to)
      if (!segment || !ends) return
      if (segment.mode === 'routed') return makeSegmentOffroad(key)
      const routed: RouteSegment = { ...segment, mode: 'routed', control_points: [] }
      updateState(prev => ({ ...prev, segments: prev.segments.map(x => (x === segment ? routed : x)) }))
      void calculateSegment(...ends)
    },
    [getState, updateState, calculateSegment, makeSegmentOffroad],
  )

  const editControlPoints = useCallback(
    (key: SegmentKey, edit: (points: ControlPoint[]) => boolean) => {
      const { segments } = getState()
      const idx = segments.findIndex(matches(key))
      if (idx < 0) return
      const points = [...(segments[idx].control_points ?? [])]
      if (!edit(points)) return
      const updated = rebuildOffroadGeometry({ ...segments[idx], control_points: points })
      const next = [...segments]
      next[idx] = updated
      updateState(s => ({ ...s, segments: next, effectiveProfile: null }))
      scheduleFill(updated)
    },
    [getState, updateState, scheduleFill],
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
