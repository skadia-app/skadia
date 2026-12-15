import { useCallback } from 'react'
import { useTranslation } from 'react-i18next'
import {
  computeInternalRoute,
  type PlannedRoute,
  type RouteSegment,
  type RouteSubSegment,
  type RouteSuggestion,
  type RouteWaypoint,
} from '@/api/routes'
import type { ProfileConfig } from '@/lib/routingProfiles'
import { useToast } from '@/lib/toast'
import { migrateRouteCached, needsMigration } from '../migrateRoute'
import { buildCombinedProfileFromSegments, buildSegmentFromFeature, extractElevationProfile } from './geometry'
import { routeWithGeometryFallback, sampleViaPointsFromGeometry } from './legacyGeometry'
import { routingCalculationError, routingFailureOf, type RoutingFailure } from './routingErrors'
import type { PlannerActions, RoutePlannerState } from './state'
import { extractRouteStatsFromFeature, routeStatsForLoadedRoute, segmentKey, statsFromSuggestion } from './stats'
import type { useProfileDefaults } from './useProfileDefaults'

function withLoadedRoute(
  state: RoutePlannerState,
  route: PlannedRoute,
  saved: boolean,
  profileConfig: ProfileConfig | null,
): RoutePlannerState {
  return {
    ...state,
    loadedRoute: saved ? route : null,
    editingRouteId: saved ? route.id : null,
    editingRouteVersion: saved ? (route.version ?? null) : null,
    routeSchemaVersion: saved ? (route.route_schema_version ?? 0) : null,
    waypoints: route.waypoints,
    segments: route.segments,
    profileConfig,
    sportType: route.sport_type,
    subType: route.sub_type ?? null,
    isElectric: route.is_electric ?? false,
    isIndoor: route.is_indoor ?? false,
    isVirtual: route.is_virtual ?? false,
    isCommute: route.is_commute ?? false,
    isCalculating: false,
    calculationError: null,
    effectiveProfile: route.elevation_profile ?? null,
    profileSource: route.elevation_profile?.length ? 'segments' : state.profileSource,
    routeStats: routeStatsForLoadedRoute(route),
    statsCache: {},
    lazyFillInProgress: false,
    lazyFillPendingSave: false,
    routingEngine: route.routing_engine ?? state.routingEngine,
    dirtyEngines: { badrouter: false, brouter: false },
  }
}

// Legacy routes may have only a saved line. Sample it as vias while retaining
// the original line until the built-in router returns usable geometry.
async function hydrateSavedLine(
  route: PlannedRoute,
  line: GeoJSON.LineString,
  config: ProfileConfig,
  updateState: PlannerActions['updateState'],
) {
  const from = route.waypoints[0]
  const to = route.waypoints[route.waypoints.length - 1]
  const via = sampleViaPointsFromGeometry(line)
  const points = [from.latlng, ...via, to.latlng]
  const segmentsSnapshot = route.segments
  const isCurrent = (s: RoutePlannerState) => s.editingRouteId === route.id && s.segments === segmentsSnapshot
  const fail = (failure: RoutingFailure) =>
    updateState(s =>
      isCurrent(s)
        ? {
            ...s,
            lazyFillInProgress: false,
            calculationError: routingCalculationError(failure, 'badrouter', 'saved_route', from, to, points),
          }
        : s,
    )

  try {
    const result = await computeInternalRoute(from.latlng, to.latlng, config, via)
    const failure = routingFailureOf(result)
    if (failure) return fail(failure)
    const feature = result.features[0]
    const segment = buildSegmentFromFeature(from, to, feature)
    updateState(s => {
      if (!isCurrent(s)) return { ...s, lazyFillInProgress: false }
      return {
        ...s,
        segments: [segment],
        routeStats: extractRouteStatsFromFeature(feature),
        effectiveProfile: buildCombinedProfileFromSegments([segment], route.waypoints) ?? s.effectiveProfile,
        routeSchemaVersion: 1,
        lazyFillInProgress: false,
        lazyFillPendingSave: true,
      }
    })
  } catch {
    fail({ status: 'error', pointIndices: [] })
  }
}

export function useRouteLoading(
  { getState, updateState }: PlannerActions,
  resolveProfile: ReturnType<typeof useProfileDefaults>,
  resetScalePin: () => void,
) {
  const { t } = useTranslation()
  const { addToast } = useToast()

  // Migration fills missing segment profiles in memory. Persist them only
  // on an explicit save. Discard results after an edit or a newer load.
  const migrate = useCallback(
    async (route: PlannedRoute, token: number) => {
      const segmentsSnapshot = route.segments
      const isCurrent = (s: RoutePlannerState) => s.lazyFillToken === token && s.segments === segmentsSnapshot
      try {
        const segments = await migrateRouteCached(route)
        updateState(s => ({
          ...s,
          segments: isCurrent(s) ? segments : s.segments,
          lazyFillInProgress: false,
        }))
      } catch {
        addToast({
          type: 'error',
          title: t('routePlanner.hook.elevationMigrationFailed'),
          message: t('routePlanner.hook.elevationMigrationIncomplete'),
          duration: 0,
        })
        updateState(s => (isCurrent(s) ? { ...s, lazyFillInProgress: false } : s))
      }
    },
    [updateState, addToast, t],
  )

  const load = useCallback(
    (incoming: PlannedRoute, mode: 'saved' | 'draft') => {
      resetScalePin()
      const route = routeWithGeometryFallback(incoming)
      const saved = mode === 'saved'
      const { profile, cached, skipFetch } = resolveProfile(route, saved ? route.id : null)
      updateState(s => withLoadedRoute(s, route, saved, cached ?? (skipFetch ? { profile } : s.profileConfig)))
      if (!saved) return

      const savedLine = incoming.segments.length === 0 && !skipFetch ? route.segments[0]?.geometry : undefined
      if (!savedLine && !needsMigration(route)) return

      const token = getState().lazyFillToken + 1
      updateState(s => ({ ...s, lazyFillInProgress: true, lazyFillToken: token }))
      if (savedLine) {
        void hydrateSavedLine(route, savedLine, cached ?? { profile }, updateState)
      } else {
        void migrate(route, token)
      }
    },
    [getState, updateState, resolveProfile, resetScalePin, migrate],
  )

  const loadRoute = useCallback((route: PlannedRoute) => load(route, 'saved'), [load])
  const loadRouteDraft = useCallback((route: PlannedRoute) => load(route, 'draft'), [load])

  const loadWaypoints = useCallback(
    (waypoints: RouteWaypoint[]) => {
      updateState(s => ({
        ...s,
        loadedRoute: null,
        waypoints,
        segments: [],
        isCalculating: false,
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
          loadedRoute: null,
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
        elevation_profile: extractElevationProfile(properties.elevation_profile),
      }
      const stats = statsFromSuggestion(s, coords)
      updateState(st => ({
        ...st,
        loadedRoute: null,
        waypoints: [startWp, endWp],
        segments: [segment],
        statsCache: { [segmentKey(segment)]: stats },
        routeStats: stats,
        editingRouteId: null,
        editingRouteVersion: null,
        routeSchemaVersion: null,
        calculationError: null,
        isCalculating: false,
        routingEngine: 'badrouter',
        dirtyEngines: { ...st.dirtyEngines, badrouter: false },
        effectiveProfile: s.elevation_profile ?? null,
        profileSource: s.elevation_profile?.length ? 'segments' : st.profileSource,
      }))
    },
    [updateState, resetScalePin, t],
  )

  return { loadRoute, loadRouteDraft, loadWaypoints, loadSuggestion }
}
