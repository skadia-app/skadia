import { useCallback } from 'react'
import type { RouteWaypoint } from '@/api/routes'
import { isDrawn, type ControlPoint } from './geometry'
import {
  isRouting,
  legKey,
  legKeys,
  openLegs,
  withDrawnLeg,
  withJoinedDrawings,
  withMissingElevations,
  withPendingLegs,
  withWaypoints,
} from './legWork'
import type { Planner, RoutePlannerState } from './state'
import { mergeSegmentStatsForState, segmentKey } from './stats'
import { joinLegs } from './waypointLegs'

/**
 * Imported courses mark places along their line, most of them with a name.
 * Removing such a waypoint joins the legs around it, so the current line stays,
 * including a detour to a waypoint that was moved. Returns null for other
 * waypoints and for legs that cannot be joined.
 */
function withoutImportedMarker(s: RoutePlannerState, wpId: string): RoutePlannerState | null {
  const waypoint = s.waypoints.find(w => w.id === wpId)
  // Places picked in the planner have an ID, and the route leads there on purpose.
  const isMarker = !!(waypoint?.poi_name || waypoint?.poi_type) && waypoint.poi_id == null
  if (!isMarker) return null
  const into = s.segments.find(seg => seg.to_waypoint === wpId)
  const from = s.segments.find(seg => seg.from_waypoint === wpId)
  // A line that is being replaced is not the current one.
  if (!into || !from || isRouting(s, segmentKey(into)) || isRouting(s, segmentKey(from))) return null
  const joined = joinLegs(into, from)
  if (!joined) return null

  const { [segmentKey(into)]: intoStats, [segmentKey(from)]: fromStats, ...statsCache } = s.statsCache
  const stats = intoStats && fromStats ? mergeSegmentStatsForState([into, from], s.statsCache) : null
  if (stats) statsCache[segmentKey(joined)] = stats
  return {
    ...s,
    statsCache,
    segments: s.segments.flatMap(seg => (seg === into ? [joined] : seg === from ? [] : [seg])),
  }
}

/** Moves a waypoint. Drawn legs follow it, the others are calculated. */
function withMovedWaypoint(s: RoutePlannerState, wpId: string, latlng: ControlPoint): RoutePlannerState {
  const old = s.waypoints.find(w => w.id === wpId)
  if (!old) return s
  const waypoints = s.waypoints.map(w => (w === old ? { ...w, latlng } : w))
  const idx = s.waypoints.indexOf(old)
  const open = new Set(openLegs(s))
  let next: RoutePlannerState = { ...s, waypoints }
  for (const i of [idx - 1, idx]) {
    const [from, to] = [waypoints[i], waypoints[i + 1]]
    if (!from || !to) continue
    const key = legKey(from, to)
    const drawing = s.segments.find(segment => segmentKey(segment) === key && isDrawn(segment))
    if (drawing) {
      const points = drawing.control_points ?? []
      const moved = i === idx ? [latlng, ...points.slice(1)] : [...points.slice(0, -1), latlng]
      next = withDrawnLeg(next, [from, to], moved, drawing)
    }
    // The old line of a way stays visible until the new one arrives. A way that
    // was to replace the drawing is tried again from the new place.
    if (!drawing || open.has(key)) next = withPendingLegs(next, [key], !drawing)
  }
  return next
}

export function useWaypointEditing({ getState, commit, open, change, finish, isStepOpen }: Planner) {
  const addWaypoint = useCallback(
    (latlng: [number, number], poi?: { id: number; name: string; type: string }) => {
      const added: RouteWaypoint = {
        id: crypto.randomUUID(),
        latlng,
        type: 'end',
        poi_id: poi?.id,
        poi_name: poi?.name,
        poi_type: poi?.type,
      }
      commit('addWaypoint', s => {
        const last = s.waypoints.at(-1)
        const next = withWaypoints(s, [...s.waypoints, added])
        return last ? withPendingLegs(next, [legKey(last, added)]) : next
      })
    },
    [commit],
  )

  const removeWaypoint = useCallback(
    (wpId: string) => {
      commit('removeWaypoint', s => {
        const idx = s.waypoints.findIndex(w => w.id === wpId)
        if (idx < 0) return s
        const remaining = s.waypoints.filter((_, i) => i !== idx)
        const [before, after] = [s.waypoints[idx - 1], s.waypoints[idx + 1]]
        const gap = before && after ? [legKey(before, after)] : []
        const joined = withoutImportedMarker(s, wpId)
        if (joined) return withMissingElevations(withWaypoints(joined, remaining), gap)
        return withJoinedDrawings(s, idx) ?? withPendingLegs(withWaypoints(s, remaining), gap)
      })
    },
    [commit],
  )

  /** Moves a waypoint, or places the one that was just inserted. */
  const moveWaypoint = useCallback(
    (wpId: string, latlng: [number, number]) => {
      if (isStepOpen()) {
        change(withMovedWaypoint(getState(), wpId, latlng))
        finish()
      } else {
        commit('moveWaypoint', s => withMovedWaypoint(s, wpId, latlng))
      }
    },
    [getState, commit, change, finish, isStepOpen],
  )

  // Legs between waypoints that stay neighbours in the same direction keep their line.
  const reorderWaypoints = useCallback(
    (waypoints: RouteWaypoint[]) => {
      commit('reorderWaypoints', s => {
        if (waypoints.every((waypoint, i) => waypoint.id === s.waypoints[i]?.id)) return s
        const old = new Set(legKeys(s.waypoints))
        return withPendingLegs(
          withWaypoints(s, waypoints),
          legKeys(waypoints).filter(key => !old.has(key)),
        )
      })
    },
    [commit],
  )

  /**
   * Inserts a via waypoint after `afterId` and returns its ID, or null at the end of the route.
   * The step lasts until `moveWaypoint` places it, and nothing is calculated before.
   */
  const insertViaWaypoint = useCallback(
    (afterId: string, latlng: [number, number]) => {
      const s = getState()
      const idx = s.waypoints.findIndex(w => w.id === afterId)
      const [before, after] = [s.waypoints[idx], s.waypoints[idx + 1]]
      if (!before || !after) return null
      const added: RouteWaypoint = { id: crypto.randomUUID(), latlng, type: 'via' }
      const next = withWaypoints(s, [...s.waypoints.slice(0, idx + 1), added, ...s.waypoints.slice(idx + 1)])
      open('insertWaypoint', withPendingLegs(next, [legKey(before, added), legKey(added, after)]))
      return added.id
    },
    [getState, open],
  )

  return { addWaypoint, removeWaypoint, moveWaypoint, reorderWaypoints, insertViaWaypoint }
}
