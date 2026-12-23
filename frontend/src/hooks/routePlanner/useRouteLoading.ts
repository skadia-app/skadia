import { useCallback, useRef } from 'react'
import { useTranslation } from 'react-i18next'
import {
  computeInternalRoute,
  type Capabilities,
  type PlannedRoute,
  type RouteSegment,
  type RouteSubSegment,
  type RouteSuggestion,
  type RouteWaypoint,
} from '@/api/routes'
import { featureAvailable } from '@/lib/deploymentCapabilities'
import { cumulativeDistancesM } from '@/lib/geoUtils'
import { useToast } from '@/lib/toast'
import { migrateRoute, migrateRouteCached, needsMigration } from '../migrateRoute'
import {
  appendCoordinates,
  buildCombinedProfileFromSegments,
  buildSegmentFromFeature,
  extractElevationProfile,
  segmentsInWaypointOrder,
} from './geometry'
import { routeWithGeometryFallback, sampleViaPointsFromGeometry } from './legacyGeometry'
import { hasOpenLegs, withMissingElevations, withReplacedSegments } from './legWork'
import { hasElevations } from './routeAxis'
import { placeOnRecalculatedLine, splitAtWaypoints } from './waypointLegs'
import { profileNameForRoute } from './profileNames'
import { routingFailureOf, savedLineError, type RoutingFailure } from './routingErrors'
import type { PlannerActions, RoutePlannerState } from './state'
import { extractRouteStatsFromFeature, routeStatsForLoadedRoute, segmentKey, statsFromSuggestion } from './stats'

function withLoadedRoute(state: RoutePlannerState, route: PlannedRoute, saved: boolean): RoutePlannerState {
  return {
    ...state,
    editSession: Symbol(),
    loadedRoute: saved ? route : null,
    editingRouteId: saved ? route.id : null,
    editingRouteVersion: saved ? (route.version ?? null) : null,
    routeSchemaVersion: saved ? (route.route_schema_version ?? 0) : null,
    waypoints: route.waypoints,
    segments: route.segments,
    profileConfig: { profile: profileNameForRoute(route) },
    sportType: route.sport_type,
    subType: route.sub_type ?? null,
    isElectric: route.is_electric ?? false,
    isIndoor: route.is_indoor ?? false,
    isVirtual: route.is_virtual ?? false,
    isCommute: route.is_commute ?? false,
    pendingLegs: {},
    failedLegs: {},
    calculationError: null,
    effectiveProfile: route.elevation_profile ?? null,
    profileSource: route.elevation_profile?.length ? 'segments' : state.profileSource,
    routeStats: routeStatsForLoadedRoute(route),
    statsCache: {},
    pendingFill: null,
    lazyFillPendingSave: false,
    routingEngine: route.routing_engine ?? state.routingEngine,
    dirtyEngines: { badrouter: false, brouter: false },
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
async function hydrateSavedLine(route: PlannedRoute): Promise<Partial<RoutePlannerState>> {
  const from = route.waypoints[0]
  const to = route.waypoints[route.waypoints.length - 1]
  const { line, cuts } = joinedLegs(route)
  const via = sampleViaPointsFromGeometry(line, undefined, cuts)
  const points = [from.latlng, ...via, to.latlng]
  const fail = (failure: RoutingFailure): Partial<RoutePlannerState> => ({
    calculationError: savedLineError(failure, from, to, points),
  })

  try {
    const result = await computeInternalRoute(from.latlng, to.latlng, { profile: profileNameForRoute(route) }, via)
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
    const effectiveProfile = buildCombinedProfileFromSegments(segments, route.waypoints)
    return {
      segments,
      routeStats: extractRouteStatsFromFeature(feature),
      ...(effectiveProfile && { effectiveProfile }),
      routeSchemaVersion: 1,
      lazyFillPendingSave: true,
    }
  } catch {
    return fail({ status: 'error', pointIndices: [] })
  }
}

export function useRouteLoading(
  { getState, updateState }: PlannerActions,
  capabilities: Capabilities | undefined,
  resetScalePin: () => void,
) {
  const { t } = useTranslation()
  const { addToast } = useToast()
  // The page loads its first route with the callback of its first render, when
  // the capabilities may not have been known yet.
  const badRouterMissing = useRef(false)
  badRouterMissing.current = capabilities !== undefined && !featureAvailable(capabilities, 'badrouter')

  const load = useCallback(
    (incoming: PlannedRoute, mode: 'saved' | 'draft') => {
      resetScalePin()
      const loaded = routeWithGeometryFallback(incoming)
      const route = { ...loaded, segments: segmentsInWaypointOrder(loaded.segments, loaded.waypoints) }
      const saved = mode === 'saved'
      updateState(s => withLoadedRoute(s, route, saved))

      const hasSavedLine =
        saved && incoming.segments.length === 0 && !badRouterMissing.current && route.segments.length > 0
      const lacksElevations = saved ? needsMigration(route) : !route.segments.every(hasElevations)
      if (!hasSavedLine && !lacksElevations) return

      // Only the owning request can finish the pending load.
      const token = Symbol()
      updateState(s => ({ ...s, pendingFill: token }))
      const finish = (change: (s: RoutePlannerState) => RoutePlannerState) => {
        updateState(s => (s.pendingFill === token ? { ...change(s), pendingFill: null } : s))
      }

      // Migration fills missing profiles in memory. Only a newly routed
      // saved line sets the pending-save hint.
      if (hasSavedLine) {
        void hydrateSavedLine(route).then(changes =>
          finish(s => {
            // Legs that were edited meanwhile replace the saved line anyway.
            const unchanged = s.segments === route.segments && !hasOpenLegs(s)
            return withMissingElevations(unchanged ? { ...s, ...changes } : s)
          }),
        )
      } else {
        // The session cache knows saved routes only.
        void (saved ? migrateRouteCached(route) : migrateRoute(route)).then(
          segments => finish(s => withReplacedSegments(s, route.segments, segments)),
          () => {
            if (getState().pendingFill !== token) return
            finish(s => s)
            // Reloading would discard a draft, which works without elevations too.
            if (!saved) return
            addToast({
              type: 'error',
              title: t('routePlanner.hook.elevationMigrationFailed'),
              message: t('routePlanner.hook.elevationMigrationIncomplete'),
              duration: 0,
            })
          },
        )
      }
    },
    [getState, updateState, resetScalePin, addToast, t],
  )

  const loadRoute = useCallback((route: PlannedRoute) => load(route, 'saved'), [load])
  const loadRouteDraft = useCallback((route: PlannedRoute) => load(route, 'draft'), [load])

  const loadWaypoints = useCallback(
    (waypoints: RouteWaypoint[]) => {
      updateState(s => ({
        ...s,
        editSession: Symbol(),
        loadedRoute: null,
        pendingFill: null,
        lazyFillPendingSave: false,
        waypoints,
        segments: [],
        pendingLegs: {},
        failedLegs: {},
        calculationError: null,
        editingRouteId: null,
        editingRouteVersion: null,
        routeStats: null,
        statsCache: {},
        routeSchemaVersion: null,
      }))
    },
    [updateState],
  )

  // Keep the suggestion's exact line and metrics. Re-routing just its
  // endpoints can produce a completely different route.
  const loadSuggestion = useCallback(
    (s: RouteSuggestion) => {
      resetScalePin()
      const firstFeature = s.geojson?.features?.[0]
      const coords = firstFeature?.geometry?.coordinates as number[][] | undefined
      if (!coords || coords.length < 2) {
        updateState(st => ({
          ...st,
          calculationError: { kind: 'message', message: t('routePlanner.hook.invalidSuggestionGeometry') },
        }))
        return
      }

      const startWp: RouteWaypoint = {
        id: crypto.randomUUID(),
        latlng: [coords[0][1], coords[0][0]],
        type: 'start',
      }
      const endWp: RouteWaypoint = {
        id: crypto.randomUUID(),
        latlng: [coords[coords.length - 1][1], coords[coords.length - 1][0]],
        type: 'end',
      }
      const properties = firstFeature?.properties ?? {}
      const segment: RouteSegment = {
        from_waypoint: startWp.id,
        to_waypoint: endWp.id,
        mode: 'routed',
        geometry: { type: 'LineString', coordinates: coords },
        control_points: [],
        smooth: false,
        distance_m: s.distance_m,
        elevation_gain: s.ascent_m,
        elevation_loss: s.descent_m,
        sub_segments: Array.isArray(properties.segments) ? (properties.segments as RouteSubSegment[]) : undefined,
        // The suggestion is one leg, so its profile is that of the leg.
        elevation_profile:
          extractElevationProfile(properties.elevation_profile) ?? extractElevationProfile(s.elevation_profile),
      }
      const stats = statsFromSuggestion(s, coords)
      const load = (st: RoutePlannerState): RoutePlannerState => ({
        ...st,
        editSession: Symbol(),
        loadedRoute: null,
        pendingFill: null,
        lazyFillPendingSave: false,
        waypoints: [startWp, endWp],
        segments: [segment],
        statsCache: { [segmentKey(segment)]: stats },
        routeStats: stats,
        editingRouteId: null,
        editingRouteVersion: null,
        routeSchemaVersion: null,
        calculationError: null,
        pendingLegs: {},
        failedLegs: {},
        routingEngine: 'badrouter',
        dirtyEngines: { ...st.dirtyEngines, badrouter: false },
        effectiveProfile: s.elevation_profile ?? null,
        profileSource: s.elevation_profile?.length ? 'segments' : st.profileSource,
      })
      updateState(st => withMissingElevations(load(st)))
    },
    [updateState, resetScalePin, t],
  )

  return { loadRoute, loadRouteDraft, loadWaypoints, loadSuggestion }
}
