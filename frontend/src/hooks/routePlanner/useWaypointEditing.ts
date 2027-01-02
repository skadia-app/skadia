import { useCallback } from 'react'
import { useTranslation } from 'react-i18next'
import type { RouteSegment, RouteWaypoint } from '@/api/routes'
import { useToast } from '@/lib/toast'
import { isDrawn, type ControlPoint } from './geometry'
import { adjacentOriginals, findOriginalVertexAt } from './gpxOriginal'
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
import { ignoredPathBansM } from './pathBans'
import { isGpxOriginal } from './routeAxis'
import type { Planner, RoutePlannerState } from './state'
import { mergeSegmentStatsForState, segmentKey } from './stats'
import { joinLegs, splitAtWaypoints } from './waypointLegs'
import { newUuid } from '@/lib/uuid'

export interface EditOriginalOptions {
  /** Must be true when the user explicitly confirmed replacing or removing affected original GPX legs. */
  replaceOriginals?: boolean
}

export interface InsertWaypointOptions extends EditOriginalOptions {
  /** Exact interior vertex index of an original GPX segment to split without replacement. */
  vertexIndex?: number
}

function linesReady(state: RoutePlannerState, legs: RouteSegment[]) {
  return legs.every(leg => !isRouting(state, segmentKey(leg)))
}

/** Join a file split or an imported marker without losing the underlying line. */
function withoutLineMarker(s: RoutePlannerState, wpId: string): RoutePlannerState | null {
  const waypoint = s.waypoints.find(w => w.id === wpId)
  // Places picked in the planner have an ID, and the route leads there on purpose.
  const isMarker = !!(waypoint?.poi_name || waypoint?.poi_type) && waypoint.poi_id == null
  const into = s.segments.find(seg => seg.to_waypoint === wpId)
  const from = s.segments.find(seg => seg.from_waypoint === wpId)
  // A line that is being replaced is not the current one.
  if (!into || !from || !linesReady(s, [into, from])) return null
  if (!isMarker && !isGpxOriginal(into)) return null
  const joined = joinLegs(into, from)
  if (!joined) return null

  const { [segmentKey(into)]: intoStats, [segmentKey(from)]: fromStats, ...statsCache } = s.statsCache
  const stats = intoStats && fromStats ? mergeSegmentStatsForState([into, from], s.statsCache) : null
  if (stats) statsCache[segmentKey(joined)] = stats
  return {
    ...s,
    statsCache,
    pathBans: s.pathBans && {
      ...s.pathBans,
      [segmentKey(joined)]: ignoredPathBansM({ pathBans: s.pathBans, segments: [into, from] }),
    },
    segments: s.segments.flatMap(seg => (seg === into ? [joined] : seg === from ? [] : [seg])),
  }
}

function moveDrawingEnd(points: ControlPoint[] = [], latlng: ControlPoint, start: boolean) {
  return start ? [latlng, ...points.slice(1)] : [...points.slice(0, -1), latlng]
}

/** Moves a waypoint. Drawn legs follow it, the others are calculated. */
function withMovedWaypoint(
  s: RoutePlannerState,
  wpId: string,
  latlng: ControlPoint,
  replaceOriginals = false,
): RoutePlannerState {
  const old = s.waypoints.find(w => w.id === wpId)
  if (!old || (!replaceOriginals && adjacentOriginals(s.segments, wpId).length)) return s
  const idx = s.waypoints.indexOf(old)

  const waypoints = s.waypoints.map(w => (w === old ? { ...w, latlng } : w))
  const open = new Set(openLegs(s))
  let next: RoutePlannerState = { ...s, waypoints }
  for (const i of [idx - 1, idx]) {
    const [from, to] = [waypoints[i], waypoints[i + 1]]
    if (!from || !to) continue
    const key = legKey(from, to)
    const segment = s.segments.find(seg => segmentKey(seg) === key)
    const drawing = segment && isDrawn(segment)
    if (drawing) {
      const moved = moveDrawingEnd(segment.control_points, latlng, i === idx)
      next = withDrawnLeg(next, [from, to], moved, segment)
    }
    // The old line of a way stays visible until the new one arrives. A way that
    // was to replace the drawing is tried again from the new place.
    if (!drawing || open.has(key)) {
      next = withPendingLegs(next, [key], !drawing, replaceOriginals)
    }
  }
  return next
}

export function useWaypointEditing({ getState, commit }: Planner) {
  const { addToast } = useToast()
  const { t } = useTranslation()
  const readyForOriginalEdit = useCallback(
    (state: RoutePlannerState, legs: RouteSegment[]) => {
      if (linesReady(state, legs)) return true
      addToast({ type: 'info', title: t('routePlanner.originalProtection.waitForReplacement') })
      return false
    },
    [addToast, t],
  )

  const addWaypoint = useCallback(
    (latlng: [number, number], poi?: { id: number; name: string; type: string }) => {
      const added: RouteWaypoint = {
        id: newUuid(),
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
    (wpId: string, options?: EditOriginalOptions) => {
      if (!options?.replaceOriginals) {
        const state = getState()
        const originals = adjacentOriginals(state.segments, wpId)
        if (originals.length === 2 && !readyForOriginalEdit(state, originals)) return
      }
      commit('removeWaypoint', s => {
        const idx = s.waypoints.findIndex(w => w.id === wpId)
        if (idx < 0) return s
        const remaining = s.waypoints.filter((_, i) => i !== idx)
        const [before, after] = [s.waypoints[idx - 1], s.waypoints[idx + 1]]
        const gap = before && after ? [legKey(before, after)] : []
        const joined = withoutLineMarker(s, wpId)
        if (joined) return withMissingElevations(withWaypoints(joined, remaining), gap)
        if (!options?.replaceOriginals && adjacentOriginals(s.segments, wpId).length) return s
        return withJoinedDrawings(s, idx) ?? withPendingLegs(withWaypoints(s, remaining), gap)
      })
    },
    [commit, getState, readyForOriginalEdit],
  )

  const moveWaypoint = useCallback(
    (wpId: string, latlng: [number, number], options?: EditOriginalOptions) =>
      commit('moveWaypoint', s => withMovedWaypoint(s, wpId, latlng, Boolean(options?.replaceOriginals))),
    [commit],
  )

  // Legs between waypoints that stay neighbours in the same direction keep their line.
  const reorderWaypoints = useCallback(
    (waypoints: RouteWaypoint[], options?: EditOriginalOptions) => {
      commit('reorderWaypoints', s => {
        if (waypoints.every((waypoint, i) => waypoint.id === s.waypoints[i]?.id)) return s
        const kept = new Set(legKeys(waypoints))
        const breaksOriginal = s.segments.some(seg => isGpxOriginal(seg) && !kept.has(segmentKey(seg)))
        if (breaksOriginal && !options?.replaceOriginals) return s
        const old = new Set(legKeys(s.waypoints))
        return withPendingLegs(
          withWaypoints(s, waypoints),
          legKeys(waypoints).filter(key => !old.has(key)),
        )
      })
    },
    [commit],
  )

  /** Inserts a via waypoint after `afterId`, unless the route ends there. */
  const insertViaWaypoint = useCallback(
    (afterId: string, latlng: [number, number], options?: InsertWaypointOptions) => {
      const s = getState()
      const idx = s.waypoints.findIndex(w => w.id === afterId)
      const [before, after] = [s.waypoints[idx], s.waypoints[idx + 1]]
      if (!before || !after) return
      const key = legKey(before, after)
      const leg = s.segments.find(seg => segmentKey(seg) === key)

      if (leg && isGpxOriginal(leg)) {
        const coords = leg.geometry?.coordinates ?? []
        const cutIndex = findOriginalVertexAt(leg, latlng, options?.vertexIndex)

        if (cutIndex !== null) {
          if (!readyForOriginalEdit(s, [leg])) return
          const coord = coords[cutIndex]
          const added: RouteWaypoint = { id: newUuid(), latlng: [coord[1], coord[0]], type: 'via' }
          const split = splitAtWaypoints(leg, [before, added, after], [cutIndex])
          commit('insertWaypoint', current => {
            const currentIdx = current.waypoints.findIndex(w => w.id === afterId)
            const currentLeg = current.segments.find(seg => segmentKey(seg) === key)
            if (currentIdx < 0 || currentLeg !== leg) return current
            const segments = current.segments.flatMap(seg => (seg === leg ? split : [seg]))
            return withWaypoints({ ...current, segments }, [
              ...current.waypoints.slice(0, currentIdx + 1),
              added,
              ...current.waypoints.slice(currentIdx + 1),
            ])
          })
          return
        }
        if (!options?.replaceOriginals) return
      }

      const added: RouteWaypoint = { id: newUuid(), latlng, type: 'via' }
      const next = withWaypoints(s, [...s.waypoints.slice(0, idx + 1), added, ...s.waypoints.slice(idx + 1)])
      commit('insertWaypoint', () => withPendingLegs(next, [legKey(before, added), legKey(added, after)]))
    },
    [getState, commit, readyForOriginalEdit],
  )

  return { addWaypoint, removeWaypoint, moveWaypoint, reorderWaypoints, insertViaWaypoint }
}
