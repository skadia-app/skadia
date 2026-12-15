import { useCallback } from 'react'
import { useTranslation } from 'react-i18next'
import { type RouteSegment, type RouteSubSegment, type RouteSuggestion, type RouteWaypoint } from '@/api/routes'
import { extractElevationProfile } from './geometry'
import type { PlannerActions } from './state'
import { segmentKey, statsFromSuggestion } from './stats'

export function useRouteLoading({ updateState }: PlannerActions, resetScalePin: () => void) {
  const { t } = useTranslation()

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

  return { loadWaypoints, loadSuggestion }
}
