import type { PlannedRoute, RouteWaypoint } from '@/api/routes'
import { splitAtWaypoints } from './waypointLegs'
import { originalBoundaryCuts, stripRemovedOriginals } from './gpxOriginal'
import type { RoutePlannerState } from './state'
import { newUuid } from '@/lib/uuid'

/** An undo step can predate a split. Keep the boundary between the
 * surviving original and an unprotected section even in that step. */
function separateOriginals(state: RoutePlannerState, saved: PlannedRoute) {
  const cuts = originalBoundaryCuts(state.segments, saved.segments)
  if (!cuts.size) return state
  const byId = new Map(state.waypoints.map(w => [w.id, w]))
  const additions = new Map<string, RouteWaypoint[]>()
  const segments = state.segments.flatMap(segment => {
    const indices = cuts.get(segment)
    const from = byId.get(segment.from_waypoint)
    const to = byId.get(segment.to_waypoint)
    if (!indices || !from || !to) return [segment]
    const via = indices.map((i): RouteWaypoint => {
      const [lng, lat] = segment.geometry!.coordinates[i]
      return { id: newUuid(), type: 'via', latlng: [lat, lng] }
    })
    additions.set(from.id, via)
    return splitAtWaypoints(segment, [from, ...via, to], indices)
  })
  const waypoints = state.waypoints.flatMap(w => [w, ...(additions.get(w.id) ?? [])])
  return { segments, waypoints }
}

/** Only this undo revision may create a new route with the earlier file samples.
 * The route bound to the server can never write a removed original marker back. */
export function geometryAfterSave(state: RoutePlannerState, revision: number, saved: PlannedRoute) {
  const { segments: parts, waypoints } = separateOriginals(state, saved)
  const segments = stripRemovedOriginals(parts, saved.segments)
  if (segments === state.segments) return {}
  const source = restoredGeometry(state, revision) ?? { segments: state.segments, waypoints: state.waypoints }
  return { segments, waypoints, undoCopy: { source, revision } }
}

export function restoredGeometry(state: RoutePlannerState, revision: number) {
  return state.undoCopy?.revision === revision ? state.undoCopy.source : null
}
