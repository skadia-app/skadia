import { useCallback } from 'react'
import type { RouteWaypoint } from '@/api/routes'
import { assignWaypointTypes } from './geometry'
import { errorWithoutSegments, involvesWaypoint, isSegment } from './routingErrors'
import type { PlannerActions, RoutePlannerState } from './state'
import { mergeSegmentStatsForState, segmentKey } from './stats'
import type { useRouting } from './useRouting'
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
  if (!isMarker || s.isCalculating) return null
  const into = s.segments.find(seg => seg.to_waypoint === wpId)
  const from = s.segments.find(seg => seg.from_waypoint === wpId)
  const joined = into && from && joinLegs(into, from)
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

export function useWaypointEditing(
  { getState, updateState }: PlannerActions,
  { calculateSegment, routeWaypoints }: Pick<ReturnType<typeof useRouting>, 'calculateSegment' | 'routeWaypoints'>,
) {
  const addWaypoint = useCallback(
    async (latlng: [number, number], poi?: { id: number; name: string; type: string }) => {
      const newWp: RouteWaypoint = {
        id: crypto.randomUUID(),
        latlng,
        type: 'end', // will be reassigned below
        poi_id: poi?.id,
        poi_name: poi?.name,
        poi_type: poi?.type,
      }

      const s = getState()
      const updated = assignWaypointTypes([...s.waypoints, newWp])
      updateState(prev => ({ ...prev, waypoints: updated }))
      if (updated.length >= 2 && s.profileConfig) {
        void calculateSegment(updated[updated.length - 2], newWp)
      }
    },
    [calculateSegment, getState, updateState],
  )

  const removeWaypoint = useCallback(
    (wpId: string) => {
      updateState(s => ({
        // Without the legs of this waypoint when they cannot become one.
        ...(withoutImportedMarker(s, wpId) ?? {
          ...s,
          segments: s.segments.filter(seg => seg.from_waypoint !== wpId && seg.to_waypoint !== wpId),
          routeStats: null,
          statsCache: {},
        }),
        waypoints: assignWaypointTypes(s.waypoints.filter(w => w.id !== wpId)),
        // A failure of a segment that no longer exists is no longer shown.
        calculationError: errorWithoutSegments(s.calculationError, involvesWaypoint(wpId)),
      }))
    },
    [updateState],
  )

  const moveWaypoint = useCallback(
    async (wpId: string, newLatlng: [number, number]) => {
      const s = getState()
      const newWaypoints = s.waypoints.map(w => (w.id === wpId ? { ...w, latlng: newLatlng } : w))
      updateState(prev => ({ ...prev, waypoints: newWaypoints }))
      const idx = newWaypoints.findIndex(w => w.id === wpId)
      if (idx === -1 || !s.profileConfig) return
      // Return immediately while routing the two neighbours in order.
      const adjacent = newWaypoints.slice(Math.max(0, idx - 1), idx + 2)
      void routeWaypoints(adjacent, { endpointsMoved: true })
    },
    [routeWaypoints, getState, updateState],
  )

  const reorderWaypoints = useCallback(
    (newOrder: RouteWaypoint[]) => {
      updateState(s => {
        const retyped = assignWaypointTypes(newOrder)
        // The segments change, so a routing failure of the old order is stale.
        return {
          ...s,
          waypoints: retyped,
          segments: [],
          routeStats: null,
          statsCache: {},
          calculationError: s.calculationError?.kind === 'routing' ? null : s.calculationError,
        }
      })
    },
    [updateState],
  )

  /** Insert a via waypoint after `afterId`, removing only the affected segment. */
  const insertViaWaypoint = useCallback(
    (afterId: string, newWp: RouteWaypoint) => {
      updateState(s => {
        const idx = s.waypoints.findIndex(w => w.id === afterId)
        if (idx < 0 || idx >= s.waypoints.length - 1) return s
        const nextWp = s.waypoints[idx + 1]
        const newWaypoints = assignWaypointTypes([
          ...s.waypoints.slice(0, idx + 1),
          newWp,
          ...s.waypoints.slice(idx + 1),
        ])
        // Remove only the segment between afterId and nextWp (it will be replaced by two new ones)
        const newSegments = s.segments.filter(seg => !(seg.from_waypoint === afterId && seg.to_waypoint === nextWp.id))
        const newCache = { ...s.statsCache }
        delete newCache[`${afterId}:${nextWp.id}`]
        return {
          ...s,
          waypoints: newWaypoints,
          segments: newSegments,
          routeStats: null,
          statsCache: newCache,
          calculationError: errorWithoutSegments(s.calculationError, isSegment(afterId, nextWp.id)),
        }
      })
    },
    [updateState],
  )

  return { addWaypoint, removeWaypoint, moveWaypoint, reorderWaypoints, insertViaWaypoint }
}
