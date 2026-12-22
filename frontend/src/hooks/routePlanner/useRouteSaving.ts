import { useCallback } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { storeETagForPath } from '@/api/client'
import { createRoute, updateRoute, type PlannedRoute } from '@/api/routes'
import { useToast } from '@/lib/toast'
import { migrateRoute } from '../migrateRoute'
import {
  buildCombinedProfileFromSegments,
  combinedCoordinates,
  segmentsInWaypointOrder,
  segmentTotals,
} from './geometry'
import type { PlannerActions, RoutePlannerState } from './state'
import { serializeRouteStats } from './stats'

function routePayload(state: RoutePlannerState, profile: string): Partial<PlannedRoute> | null {
  const coordinates = combinedCoordinates(segmentsInWaypointOrder(state.segments, state.waypoints))
  if (coordinates.length < 2) return null
  const totals = segmentTotals(state.segments)
  return {
    waypoints: state.waypoints,
    segments: state.segments,
    geometry_geojson: JSON.stringify({ type: 'LineString', coordinates }),
    profile,
    sport_type: state.sportType,
    sub_type: state.subType,
    is_electric: state.isElectric,
    is_indoor: state.isIndoor,
    is_virtual: state.isVirtual,
    is_commute: state.isCommute,
    total_distance_m: totals.distance_m,
    total_elevation_gain: totals.elevation_gain,
    total_elevation_loss: totals.elevation_loss,
    elevation_profile: state.effectiveProfile?.length ? state.effectiveProfile : null,
    enrichment: state.routeStats ? { enrichment_version: 1, ...serializeRouteStats(state.routeStats) } : null,
    routing_engine: state.routingEngine,
  }
}

interface SaveRequest {
  state: RoutePlannerState
  overrides: Partial<PlannedRoute>
}

export function useRouteSaving({ getState, updateState }: PlannerActions, loadRoute: (route: PlannedRoute) => void) {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const queryClient = useQueryClient()

  const { mutate, mutateAsync, isPending, error } = useMutation({
    mutationFn: ({ state: latest, overrides }: SaveRequest) => {
      if (!latest.profileConfig) {
        addToast({
          type: 'error',
          title: t('routePlanner.hook.routeNotReadyToSave'),
          message: t('routePlanner.hook.profileDefaultsNotLoaded'),
          duration: 0,
        })
        return Promise.reject(new Error('profileConfig not loaded'))
      }
      const route = routePayload(latest, latest.profileConfig.profile)
      if (!route) {
        addToast({
          type: 'error',
          title: t('routePlanner.hook.routeCannotBeSaved'),
          message: t('routePlanner.hook.routeMissingGeometry'),
          duration: 0,
        })
        return Promise.reject(new Error('route has no geometry'))
      }
      const payload = { ...route, ...overrides }
      return latest.editingRouteId !== null ? updateRoute(latest.editingRouteId, payload) : createRoute(payload)
    },
    onSuccess: (saved, { state, overrides }) => {
      void queryClient.invalidateQueries({ queryKey: ['routes'] })
      void queryClient.invalidateQueries({ queryKey: ['route', saved.id] })
      const routeId = state.editingRouteId
      updateState(s => {
        if (s.editSession !== state.editSession || s.editingRouteId !== routeId) return s
        const savedSegments = overrides.segments ?? state.segments
        return {
          ...s,
          editingRouteId: saved.id,
          editingRouteVersion: saved.version ?? s.editingRouteVersion,
          routeSchemaVersion: saved.route_schema_version ?? 1,
          lazyFillPendingSave: s.lazyFillPendingSave && s.segments !== savedSegments,
          pendingFill: null,
        }
      })
      if (routeId !== null) {
        addToast({ type: 'success', title: t('routePlanner.save.updated'), message: saved.name || undefined })
      }
    },
    onError: (err, { state }) => {
      // Only accept the conflict ETag when the user explicitly reloads.
      // Otherwise a retry could overwrite the other edit without warning.
      const apiErr = err as { status?: number; json?: PlannedRoute; serverETag?: string } | null
      if (apiErr?.status !== 412 || !apiErr.json) return
      const { json: serverRoute, serverETag } = apiErr
      const routeId = state.editingRouteId
      addToast({
        type: 'warning',
        title: t('routePlanner.hook.routeChangedElsewhere'),
        message: t('routePlanner.hook.routeChangedElsewhereMessage'),
        duration: 0,
        action: {
          label: t('routePlanner.hook.reload'),
          onClick: () => {
            if (serverETag && routeId) storeETagForPath(`/routes/${routeId}`, serverETag)
            loadRoute(serverRoute)
          },
        },
      })
    },
  })

  const saveRoute = useCallback(
    (overrides: Partial<PlannedRoute> = {}) => mutate({ state: getState(), overrides }),
    [getState, mutate],
  )
  const saveRouteAsync = useCallback(
    (overrides: Partial<PlannedRoute>) => mutateAsync({ state: getState(), overrides }),
    [getState, mutateAsync],
  )

  const forceMigrateAndSave = useCallback(async (): Promise<PlannedRoute | null> => {
    const { editSession, loadedRoute, waypoints, segments, effectiveProfile } = getState()
    if (!loadedRoute) return null

    const routeForMigration: PlannedRoute = {
      ...loadedRoute,
      waypoints,
      segments,
      elevation_profile: effectiveProfile,
    }
    // The session cache belongs to the saved route, not to its edited segments.
    const migratedSegments = await migrateRoute(routeForMigration)
    if (getState().editSession !== editSession) return null

    // Edits made in the meantime win: only segments that still exist get their elevations.
    const migrated = new Map(segments.map((segment, i) => [segment, migratedSegments[i]]))
    updateState(s => {
      const merged = s.segments.map(segment => migrated.get(segment) ?? segment)
      return {
        ...s,
        segments: merged,
        effectiveProfile: buildCombinedProfileFromSegments(merged, s.waypoints),
        routeSchemaVersion: 1,
        pendingFill: null,
      }
    })

    const current = getState()
    const saved = await saveRouteAsync({
      segments: current.segments,
      elevation_profile: current.effectiveProfile,
      route_schema_version: 1,
    })
    updateState(s => (s.editSession === editSession ? { ...s, loadedRoute: saved } : s))
    return saved
  }, [getState, updateState, saveRouteAsync])

  return { saveRoute, saveRouteAsync, isSaving: isPending, saveError: error, forceMigrateAndSave }
}
