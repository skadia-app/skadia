import { routingValues } from '@/lib/routingProfiles'
import { useCallback, useRef } from 'react'
import { useTranslation } from 'react-i18next'
import { computeInternalRoute, type Capabilities, type PlannedRoute, type RouteSuggestion } from '@/api/routes'
import { featureMissing } from '@/lib/deploymentCapabilities'
import { cumulativeDistancesM } from '@/lib/geoUtils'
import { useToast } from '@/lib/toast'
import { migrateRoute, migrateRouteCached, migrationSchemaVersion, needsMigration } from '../migrateRoute'
import {
  appendCoordinates,
  buildSegmentFromFeature,
  segmentsInWaypointOrder,
  withControlPointsAtEnds,
} from './geometry'
import { routeWithGeometryFallback, sampleViaPointsFromGeometry } from './legacyGeometry'
import { isGpxOriginal, needsElevationFill, savedProfileOf } from './legElevations'
import { bikeProfile, savedPathBans } from './pathBans'
import { openLegs, withMissingElevations, withReplacedSegments } from './legWork'
import { placeOnRecalculatedLine, splitAtWaypoints } from './waypointLegs'
import { writeStoredProfile } from './profileNames'
import { routingFailureOf, savedLineError, type RoutingFailure } from './routingErrors'
import {
  emptyRoute,
  plannerProfile,
  routeProfiles,
  savedRouteState,
  sportOf,
  type Planner,
  type RoutePlannerState,
} from './state'
import { ROUTE_TOASTS } from './useRouteSaving'
import { suggestedLeg, suggestedProfile } from './suggestion'
import { extractRouteStatsFromFeature, routeStatsForLoadedRoute, segmentKey, statsFromSuggestion } from './stats'
import type { EditOriginalOptions } from './useWaypointEditing'

function withLoadedRoute(
  state: RoutePlannerState,
  route: PlannedRoute,
  saved: boolean,
  profiles: ReturnType<typeof routeProfiles>,
): RoutePlannerState {
  return {
    ...emptyRoute(state),
    ...(saved ? savedRouteState(route) : sportOf(route)),
    routeSchemaVersion: saved ? migrationSchemaVersion(route) : null,
    waypoints: route.waypoints,
    segments: route.segments,
    ...profiles,
    // A draft from an activity has no previous choice of engine to preserve.
    lineProfile: saved || route.routing_engine ? profiles.lineProfile : undefined,
    savedProfile: savedProfileOf(route),
    routeStats: routeStatsForLoadedRoute(route),
    routingEngine: route.routing_engine ?? state.routingEngine,
  }
}

/** The saved line with the vertices at which its interior waypoints split it. */
function joinedLegs(route: PlannedRoute): { line: GeoJSON.LineString; cuts: number[] } {
  const coordinates: GeoJSON.Position[] = []
  const ends = route.segments.map(segment => {
    appendCoordinates(coordinates, segment.geometry?.coordinates)
    return coordinates.length - 1
  })
  return { line: { type: 'LineString', coordinates }, cuts: ends.slice(0, -1) }
}

// Legacy routes may have only a saved line. Sample it as vias while retaining
// the original line until the built-in router returns usable geometry.
async function hydrateSavedLine(
  route: PlannedRoute,
  config: RoutePlannerState['profileConfig'],
): Promise<Partial<RoutePlannerState>> {
  const from = route.waypoints[0]
  const to = route.waypoints[route.waypoints.length - 1]
  const { line, cuts } = joinedLegs(route)
  const via = sampleViaPointsFromGeometry(line, undefined, cuts)
  const points = [from.latlng, ...via, to.latlng]
  const fail = (failure: RoutingFailure): Partial<RoutePlannerState> => ({
    calculationError: savedLineError(failure, from, to, points),
  })

  try {
    const result = await computeInternalRoute(from.latlng, to.latlng, routingValues(config), via)
    const failure = routingFailureOf(result)
    if (failure) return fail(failure)
    const feature = result.features[0]
    const segment = buildSegmentFromFeature(from, to, feature)
    const cumulative = cumulativeDistancesM(line.coordinates)
    const lengthM = cumulative[cumulative.length - 1] || 1
    const newCuts = placeOnRecalculatedLine(
      segment.geometry!.coordinates,
      route.waypoints.slice(1, -1),
      cuts.map(vertex => cumulative[vertex] / lengthM),
    )
    // A line with fewer vertices than waypoints cannot carry them. Keep the saved one.
    if (!newCuts) return fail({ status: 'error', pointIndices: [] })
    const segments = newCuts.length > 0 ? splitAtWaypoints(segment, route.waypoints, newCuts) : [segment]
    return {
      segments,
      routeStats: extractRouteStatsFromFeature(feature),
      routeSchemaVersion: 1,
      lazyFillPendingSave: true,
    }
  } catch {
    return fail({ status: 'error', pointIndices: [] })
  }
}

export function useRouteLoading(
  { getState, commit, patch, patchCurrent, reset }: Planner,
  capabilities: Capabilities | undefined,
  resetScalePin: () => void,
) {
  const { t } = useTranslation()
  const { addToast } = useToast()
  // The page loads its first route with the callback of its first render, when
  // the capabilities may not have been known yet.
  const badRouterMissing = useRef(false)
  badRouterMissing.current = featureMissing(capabilities, 'badrouter')

  const load = useCallback(
    (incoming: PlannedRoute, mode: 'saved' | 'draft' | 'gpxDraft') => {
      resetScalePin()
      const loaded = routeWithGeometryFallback(incoming)
      const { waypoints } = loaded
      const segments = withControlPointsAtEnds(loaded.segments, waypoints)
      const route = { ...loaded, segments: segmentsInWaypointOrder(segments, waypoints) }
      const saved = mode === 'saved'
      const gpxDraft = mode === 'gpxDraft'
      const profiles = routeProfiles(route)
      const pathBans = gpxDraft ? null : savedPathBans(incoming)
      const hasSavedLine =
        saved &&
        !pathBans &&
        incoming.segments.length === 0 &&
        !badRouterMissing.current &&
        route.segments.length > 0 &&
        !profiles.substituteProfiles.badrouter &&
        route.routing_engine !== 'brouter'
      const lacksElevations = !gpxDraft && (saved ? needsMigration(route) : route.segments.some(needsElevationFill))
      // Only the owning request can finish the pending load, in all states that still wait for it.
      const token = hasSavedLine || lacksElevations ? Symbol() : null
      reset(
        s => ({
          ...withLoadedRoute(s, route, saved, profiles),
          pathBans,
          ...(gpxDraft && { gpxDraft: { name: route.name } }),
          pendingFill: token,
        }),
        { saved: !gpxDraft },
      )
      if (!token) return
      const finish = (change: (s: RoutePlannerState) => RoutePlannerState) => {
        patch(s => (s.pendingFill === token ? { ...change(s), pendingFill: null } : s))
      }

      // Migration fills missing profiles in memory. Only a newly routed
      // saved line sets the pending-save hint.
      if (hasSavedLine) {
        void hydrateSavedLine(route, profiles.profileConfig).then(changes =>
          finish(s => {
            // Legs that were edited meanwhile replace the saved line anyway.
            const unchanged = s.segments === route.segments && openLegs(s).length === 0
            if (!unchanged) return withMissingElevations(s)
            const lineProfile = changes.segments
              ? plannerProfile({ ...s, profileConfig: profiles.profileConfig, routingEngine: 'badrouter' })
              : s.lineProfile
            return withMissingElevations({ ...s, ...changes, lineProfile })
          }),
        )
      } else {
        // The session cache knows saved routes only.
        void (saved ? migrateRouteCached(route) : migrateRoute(route)).then(
          segments => finish(s => withReplacedSegments(s, route.segments, segments)),
          () => {
            const isShown = getState().pendingFill === token
            finish(s => s)
            // Reloading would discard a draft, which works without elevations too.
            if (!saved || !isShown) return
            addToast({
              type: 'error',
              title: t('routePlanner.hook.elevationMigrationFailed'),
              message: t('routePlanner.hook.elevationMigrationIncomplete'),
              duration: 0,
              group: ROUTE_TOASTS,
            })
          },
        )
      }
    },
    [getState, patch, reset, resetScalePin, addToast, t],
  )

  const loadRoute = useCallback((route: PlannedRoute) => load(route, 'saved'), [load])
  const loadRouteDraft = useCallback((route: PlannedRoute) => load(route, 'draft'), [load])
  const loadGpxDraft = useCallback((route: PlannedRoute) => load(route, 'gpxDraft'), [load])

  // Keep the suggestion's exact line and metrics. Re-routing just its
  // endpoints can produce a completely different route.
  const loadSuggestion = useCallback(
    (s: RouteSuggestion, options?: EditOriginalOptions) => {
      if (getState().segments.some(isGpxOriginal) && !options?.replaceOriginals) return
      resetScalePin()
      const suggested = suggestedLeg(s)
      if (!suggested) {
        patchCurrent(st => ({
          ...st,
          calculationError: { kind: 'message', message: t('routePlanner.hook.invalidSuggestionGeometry') },
        }))
        return
      }

      const { waypoints, segment } = suggested
      const stats = statsFromSuggestion(s, segment.geometry!.coordinates)
      const load = (st: RoutePlannerState): RoutePlannerState => ({
        ...emptyRoute(st),
        ...suggestedProfile(s, st),
        pathBans:
          bikeProfile(s.profile) && s.ignored_path_bans_m !== undefined
            ? { [segmentKey(segment)]: s.ignored_path_bans_m }
            : null,
        waypoints,
        segments: [segment],
        statsCache: { [segmentKey(segment)]: stats },
        routeStats: stats,
        routingEngine: 'badrouter',
        dirtyEngines: { ...st.dirtyEngines, badrouter: false },
      })
      commit('applySuggestion', st => withMissingElevations(load(st)))
      writeStoredProfile(getState().profileConfig.profile)
    },
    [getState, commit, patchCurrent, resetScalePin, t],
  )

  return { loadRoute, loadRouteDraft, loadGpxDraft, loadSuggestion }
}
