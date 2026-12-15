import { useCallback } from 'react'
import type { RouteSegment, RouteWaypoint } from '@/api/routes'
import { getElevationAtVerticesChunked } from '@/api/elevation-chunked'
import { useToast } from '@/lib/toast'
import { densifyLineString, rebuildOffroadGeometry, segmentsInWaypointOrder } from './geometry'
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
        const profile = await getElevationAtVerticesChunked(geometry, addToast)

        updateState(s => {
          // A new edit or a reload can replace a leg without changing its endpoints.
          const idx = s.segments.indexOf(segment)
          if (idx === -1) return s
          const segments = [...s.segments]
          segments[idx] = { ...segment, geometry, elevation_profile: profile }
          return { ...s, segments }
        })
      })
    },
    [addToast, updateState],
  )
}

const matches = (key: SegmentKey) => (seg: RouteSegment) => seg.from_waypoint === key.from && seg.to_waypoint === key.to

type ControlPoint = RouteWaypoint['latlng']

export function useOffroadEditing(
  { getState, updateState }: PlannerActions,
  calculateSegment: (from: RouteWaypoint, to: RouteWaypoint) => Promise<void>,
  scheduleFill: (segment: RouteSegment) => void,
) {
  const toggleOffroad = useCallback(
    (key: SegmentKey) => {
      const s = getState()
      const idx = s.segments.findIndex(matches(key))
      if (idx < 0) return
      const seg = s.segments[idx]
      const from = s.waypoints.find(w => w.id === key.from)
      const to = s.waypoints.find(w => w.id === key.to)
      const toggled: RouteSegment =
        seg.mode === 'routed'
          ? rebuildOffroadGeometry({
              ...seg,
              mode: 'offroad',
              control_points: from && to ? [from.latlng, to.latlng] : seg.control_points,
            })
          : { ...seg, mode: 'routed', control_points: [] }
      updateState(prev => ({
        ...prev,
        segments: prev.segments.map((x, i) => (i === idx ? toggled : x)),
      }))
      if (toggled.mode === 'routed' && from && to) void calculateSegment(from, to)
    },
    [getState, updateState, calculateSegment],
  )

  // Also usable after a failed calculation, when the segment has no geometry yet.
  const makeSegmentOffroad = useCallback(
    (key: SegmentKey) => {
      const s = getState()
      const fromIdx = s.waypoints.findIndex(w => w.id === key.from)
      const to = s.waypoints[fromIdx + 1]
      if (fromIdx < 0 || !to || to.id !== key.to) return
      const from = s.waypoints[fromIdx]
      const isTarget = matches(key)
      const existing = s.segments.find(isTarget)
      const offroad = rebuildOffroadGeometry({
        ...(existing ?? {
          from_waypoint: key.from,
          to_waypoint: key.to,
          smooth: true,
          distance_m: 0,
          elevation_gain: 0,
          elevation_loss: 0,
        }),
        mode: 'offroad',
        control_points: [from.latlng, to.latlng],
        sub_segments: [],
        elevation_profile: undefined,
      })
      updateState(prev => ({
        ...prev,
        segments: segmentsInWaypointOrder([...prev.segments.filter(seg => !isTarget(seg)), offroad], prev.waypoints),
        calculationError: errorWithoutSegments(prev.calculationError, isSegment(key.from, key.to)),
      }))
      scheduleFill(offroad)
    },
    [getState, updateState, scheduleFill],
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
      updateState(s => ({ ...s, segments: next }))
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
