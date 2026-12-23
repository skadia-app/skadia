import { useCallback } from 'react'
import type { RouteWaypoint } from '@/api/routes'
import { isRouting, legKey, legKeys, withMissingElevations, withPendingLegs, withWaypoints } from './legWork'
import type { PlannerActions, RoutePlannerState } from './state'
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

/** The keys of the legs that end or start at a waypoint. */
function legsAt(waypoints: RouteWaypoint[], wpId: string): string[] {
  const idx = waypoints.findIndex(w => w.id === wpId)
  return idx < 0 ? [] : legKeys(waypoints.slice(Math.max(0, idx - 1), idx + 2))
}

export function useWaypointEditing({ updateState }: PlannerActions) {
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
      updateState(s => {
        const last = s.waypoints.at(-1)
        const next = withWaypoints(s, [...s.waypoints, added])
        return last ? withPendingLegs(next, [legKey(last, added)]) : next
      })
    },
    [updateState],
  )

  const removeWaypoint = useCallback(
    (wpId: string) => {
      updateState(s => {
        const idx = s.waypoints.findIndex(w => w.id === wpId)
        if (idx < 0) return s
        const remaining = s.waypoints.filter((_, i) => i !== idx)
        const [before, after] = [s.waypoints[idx - 1], s.waypoints[idx + 1]]
        const gap = before && after ? [legKey(before, after)] : []
        const joined = withoutImportedMarker(s, wpId)
        return joined
          ? withMissingElevations(withWaypoints(joined, remaining), gap)
          : withPendingLegs(withWaypoints(s, remaining), gap)
      })
    },
    [updateState],
  )

  const moveWaypoint = useCallback(
    (wpId: string, latlng: [number, number]) => {
      updateState(s => {
        const waypoints = s.waypoints.map(w => (w.id === wpId ? { ...w, latlng } : w))
        // The old lines stay visible until the new ones arrive.
        const legs = legsAt(waypoints, wpId)
        return legs.length > 0 ? withPendingLegs({ ...s, waypoints }, legs, true) : { ...s, waypoints }
      })
    },
    [updateState],
  )

  // Legs between waypoints that stay neighbours in the same direction keep their line.
  const reorderWaypoints = useCallback(
    (waypoints: RouteWaypoint[]) => {
      updateState(s => {
        if (waypoints.every((waypoint, i) => waypoint.id === s.waypoints[i]?.id)) return s
        const old = new Set(legKeys(s.waypoints))
        return withPendingLegs(
          withWaypoints(s, waypoints),
          legKeys(waypoints).filter(key => !old.has(key)),
        )
      })
    },
    [updateState],
  )

  /** Inserts a via waypoint after `afterId`. Placing it with `moveWaypoint` calculates the legs around it. */
  const insertViaWaypoint = useCallback(
    (afterId: string, newWp: RouteWaypoint) => {
      updateState(s => {
        const idx = s.waypoints.findIndex(w => w.id === afterId)
        if (idx < 0 || idx >= s.waypoints.length - 1) return s
        return withWaypoints(s, [...s.waypoints.slice(0, idx + 1), newWp, ...s.waypoints.slice(idx + 1)])
      })
    },
    [updateState],
  )

  return { addWaypoint, removeWaypoint, moveWaypoint, reorderWaypoints, insertViaWaypoint }
}
