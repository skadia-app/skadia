import { useState, useCallback, useRef } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import type { PlannedRoute, RouteElevationPoint } from '@/api/routes'
import { createRoute, updateRoute } from '@/api/routes'
import { useCapabilities } from '@/hooks/useCapabilities'
import { migrateRouteCached } from './migrateRoute'
import type { ProfileConfig } from '@/lib/routingProfiles'
import { storeETagForPath } from '@/api/client'
import { useToast } from '@/lib/toast'
import {
  buildCombinedProfileFromSegments,
  combinedCoordinates as joinCoordinates,
  segmentsInWaypointOrder,
  segmentTotals,
} from './routePlanner/geometry'
import { serializeRouteStats } from './routePlanner/stats'
import { INITIAL_STATE, usePlannerState } from './routePlanner/state'
import { useRouteElevation } from './routePlanner/useRouteElevation'
import { useOffroadEditing, useOffroadElevation } from './routePlanner/useOffroadEditing'
import { useProfileDefaults } from './routePlanner/useProfileDefaults'
import { useRouting } from './routePlanner/useRouting'
import { useWaypointEditing } from './routePlanner/useWaypointEditing'
import { useRouteLoading } from './routePlanner/useRouteLoading'

export { buildCombinedProfileFromSegments } from './routePlanner/geometry'
export {
  routingFailureOf,
  type FailedRouteSegment,
  type RouteCalculationError,
  type RoutingEngine,
  type RoutingFailure,
  type RoutingFailureStatus,
} from './routePlanner/routingErrors'
export type { SegmentKey } from './routePlanner/state'
export { deserializeRouteStats, mergeSegmentStatsForState, type RouteStats } from './routePlanner/stats'

/** Profile actions are available once defaults have loaded. */
export type RoutePlannerProfileState =
  | { status: 'loading' }
  | {
      status: 'ready'
      config: ProfileConfig
      /** Convenience: `config.profile` string (e.g. "hiking") */
      name: string
      setConfig: (cfg: ProfileConfig) => void
      setAndRecalculate: (cfg: ProfileConfig) => Promise<void>
      recalculate: () => Promise<void>
      saveRoute: (overrides?: Partial<PlannedRoute>) => void
      saveRouteAsync: (overrides: Partial<PlannedRoute>) => Promise<PlannedRoute>
      isSaving: boolean
      saveError: Error | null
    }

type Scale = 'sac' | 'mtb' | 'vf'

export function useRoutePlanner() {
  const { t } = useTranslation()
  const planner = usePlannerState()
  const { state, getState, updateState } = planner
  const queryClient = useQueryClient()
  const { addToast } = useToast()
  const scheduleFill = useOffroadElevation(planner)

  const [scalePin, setScalePin] = useState<Scale | null>(null)
  const [scaleHover, setScaleHover] = useState<Scale | null>(null)

  const togglePin = useCallback((kind: Scale) => {
    setScalePin(prev => (prev === kind ? null : kind))
  }, [])

  const resetScalePin = useCallback(() => {
    setScalePin(null)
    setScaleHover(null)
  }, [])

  const capabilities = useCapabilities()

  const routing = useRouting(planner, capabilities.data, resetScalePin, scheduleFill)
  const waypoints = useWaypointEditing(planner, routing)

  const offroad = useOffroadEditing(planner, routing.calculateSegment, scheduleFill)
  const resolveProfile = useProfileDefaults(planner, capabilities, routing.recalculateAll)

  const setSportType = useCallback(
    (sportType: string, subType?: string | null) => {
      updateState(s => ({ ...s, sportType, subType: subType ?? null }))
    },
    [updateState],
  )

  const setRouteModifiers = useCallback(
    (modifiers: { isElectric?: boolean; isIndoor?: boolean; isVirtual?: boolean; isCommute?: boolean }) => {
      updateState(s => ({
        ...s,
        isElectric: modifiers.isElectric ?? s.isElectric,
        isIndoor: modifiers.isIndoor ?? s.isIndoor,
        isVirtual: modifiers.isVirtual ?? s.isVirtual,
        isCommute: modifiers.isCommute ?? s.isCommute,
      }))
    },
    [updateState],
  )

  const loading = useRouteLoading(planner, resolveProfile, resetScalePin)

  const clear = useCallback(() => {
    updateState(s => ({
      ...INITIAL_STATE,
      profileConfig: s.profileConfig,
      sportType: s.sportType,
      subType: s.subType,
      isElectric: s.isElectric,
      isIndoor: s.isIndoor,
      isVirtual: s.isVirtual,
      isCommute: s.isCommute,
      routingEngine: s.routingEngine,
      brouterProfile: s.brouterProfile,
    }))
  }, [updateState])

  const clearError = useCallback(() => {
    updateState(s => ({ ...s, calculationError: null }))
  }, [updateState])

  // ── Save mutation ────────────────────────────────────────────────────────────

  // Captured synchronously in mutationFn so onSuccess can tell update vs. create.
  const wasUpdateRef = useRef(false)
  // Captured synchronously in mutationFn so onSuccess can detect a concurrent
  // loading.loadRoute() that replaced editingRouteId while the PATCH was in-flight.
  const savingRouteIdRef = useRef<string | null>(null)

  const saveRouteMutation = useMutation({
    mutationFn: (overrides: Partial<PlannedRoute>) => {
      // The latest state, so a save right after another change saves that change.
      const latest = getState()
      const totals = segmentTotals(latest.segments)
      if (!latest.profileConfig) {
        addToast({
          type: 'error',
          title: t('routePlanner.hook.routeNotReadyToSave'),
          message: t('routePlanner.hook.profileDefaultsNotLoaded'),
          duration: 0,
        })
        return Promise.reject(new Error('profileConfig not loaded'))
      }
      // Build combined LineString geometry from all segments. Backend requires
      // geometry_geojson (non-empty GeoJSON) — without it, ST_GeomFromGeoJSON('')
      // fails with SQLSTATE XX000 "unexpected end of data".
      const combinedCoords = joinCoordinates(segmentsInWaypointOrder(latest.segments, latest.waypoints))
      if (combinedCoords.length < 2) {
        addToast({
          type: 'error',
          title: t('routePlanner.hook.routeCannotBeSaved'),
          message: t('routePlanner.hook.routeMissingGeometry'),
          duration: 0,
        })
        return Promise.reject(new Error('route has no geometry'))
      }
      const geometryGeoJSON = JSON.stringify({
        type: 'LineString',
        coordinates: combinedCoords,
      })

      const profilePayload: RouteElevationPoint[] | null =
        latest.effectiveProfile && latest.effectiveProfile.length > 0 ? latest.effectiveProfile : null

      const enrichmentPayload: Record<string, unknown> | null = latest.routeStats
        ? { enrichment_version: 1, ...serializeRouteStats(latest.routeStats) }
        : null

      const payload: Partial<PlannedRoute> = {
        waypoints: latest.waypoints,
        segments: latest.segments,
        geometry_geojson: geometryGeoJSON,
        profile: latest.profileConfig.profile,
        sport_type: latest.sportType,
        sub_type: latest.subType,
        is_electric: latest.isElectric,
        is_indoor: latest.isIndoor,
        is_virtual: latest.isVirtual,
        is_commute: latest.isCommute,
        total_distance_m: totals.distance_m,
        total_elevation_gain: totals.elevation_gain,
        total_elevation_loss: totals.elevation_loss,
        elevation_profile: profilePayload,
        enrichment: enrichmentPayload,
        routing_engine: latest.routingEngine,
        ...overrides,
      }
      wasUpdateRef.current = latest.editingRouteId !== null
      savingRouteIdRef.current = latest.editingRouteId
      if (latest.editingRouteId !== null) {
        return updateRoute(latest.editingRouteId, payload)
      }
      return createRoute(payload)
    },
    onSuccess: saved => {
      // Cache invalidation always fires, regardless of any race.
      queryClient.invalidateQueries({ queryKey: ['routes'] })
      queryClient.invalidateQueries({ queryKey: ['route', saved.id] })
      updateState(s => {
        // Guard against concurrent loading.loadRoute(): read editingRouteId from the
        // *current* state snapshot (not the stale closure) so we catch any
        // route swap that happened while the PATCH was in-flight.
        // If we were updating route X and state now shows a different route, skip
        // the editingRouteId / lazyFill updates — they belong to the new route.
        const idDrifted = wasUpdateRef.current && s.editingRouteId !== savingRouteIdRef.current
        if (idDrifted) {
          return s
        }
        return {
          ...s,
          editingRouteId: saved.id,
          editingRouteVersion: saved.version ?? s.editingRouteVersion,
          routeSchemaVersion: saved.route_schema_version ?? 1,
          lazyFillPendingSave: false, // Spec §7.2: reset after successful save
          // Bump token to invalidate any in-flight lazy-fill whose resolve would
          // otherwise re-set lazyFillPendingSave=true after we cleared it here.
          // The lazy-fill state update checks s.lazyFillToken === expectedToken
          // and no-ops on mismatch, so it silently discards the stale update.
          lazyFillToken: (s.lazyFillToken ?? 0) + 1,
        }
      })
      if (wasUpdateRef.current) {
        addToast({
          type: 'success',
          title: t('routePlanner.save.updated'),
          message: saved.name || undefined,
        })
      }
    },
    onError: err => {
      // 412 Precondition Failed: another tab (or a concurrent backend flow)
      // changed this route since we loaded it. The server returns the current
      // resource state in the body so the user can reload without a separate
      // GET — we surface a toast with a reload action that swaps the planner
      // state to the server-side truth and discards local edits.
      // v1: no merge UI; the user picks reload-or-keep-editing.
      //
      // The ETag cache is NOT updated here (apiClient no longer does it either).
      // It is only advanced when the user explicitly accepts the conflict body by
      // clicking reload. This prevents a second save of the stale local
      // state from silently overwriting the concurrent change with the fresh ETag.
      const apiErr = err as { status?: number; json?: Record<string, unknown>; serverETag?: string } | null
      if (apiErr && apiErr.status === 412 && apiErr.json) {
        const serverRoute = apiErr.json as unknown as PlannedRoute
        const conflictETag = apiErr.serverETag
        const conflictRouteId = savingRouteIdRef.current
        addToast({
          type: 'warning',
          title: t('routePlanner.hook.routeChangedElsewhere'),
          message: t('routePlanner.hook.routeChangedElsewhereMessage'),
          duration: 0,
          action: {
            label: t('routePlanner.hook.reload'),
            onClick: () => {
              // Advance the ETag cache to the server's current version so the
              // next save (after the user edits the freshly loaded state) uses
              // the correct precondition token.
              if (conflictETag && conflictRouteId) {
                storeETagForPath(`/routes/${conflictRouteId}`, conflictETag)
              }
              loading.loadRoute(serverRoute)
            },
          },
        })
      }
    },
  })

  const forceMigrateAndSave = useCallback(async (): Promise<PlannedRoute | null> => {
    const { loadedRoute, waypoints, segments, effectiveProfile } = getState()
    if (!loadedRoute) return null

    const routeForMigration: PlannedRoute = {
      ...loadedRoute,
      waypoints,
      segments,
      elevation_profile: effectiveProfile,
    }
    const migratedSegments = await migrateRouteCached(routeForMigration)
    const migratedProfile = buildCombinedProfileFromSegments(migratedSegments, waypoints)

    updateState(s => ({
      ...s,
      segments: migratedSegments,
      effectiveProfile: migratedProfile,
      routeSchemaVersion: 1,
      lazyFillInProgress: false,
    }))

    const saved = await saveRouteMutation.mutateAsync({
      segments: migratedSegments,
      elevation_profile: migratedProfile,
      route_schema_version: 1,
    })
    updateState(s => ({ ...s, loadedRoute: saved }))
    return saved
  }, [saveRouteMutation])

  const elevation = useRouteElevation(planner)

  const profileState: RoutePlannerProfileState =
    state.profileConfig === null
      ? { status: 'loading' }
      : {
          status: 'ready',
          config: state.profileConfig,
          name: state.profileConfig.profile,
          setConfig: routing.setProfile,
          setAndRecalculate: routing.setProfileAndRecalculate,
          recalculate: routing.recalculateAll,
          saveRoute: (overrides?: Partial<PlannedRoute>) => saveRouteMutation.mutate(overrides ?? {}),
          saveRouteAsync: saveRouteMutation.mutateAsync,
          isSaving: saveRouteMutation.isPending,
          saveError: saveRouteMutation.error,
        }

  return {
    waypoints: state.waypoints,
    segments: state.segments,
    sportType: state.sportType,
    subType: state.subType,
    isElectric: state.isElectric,
    isIndoor: state.isIndoor,
    isVirtual: state.isVirtual,
    isCommute: state.isCommute,
    isCalculating: state.isCalculating,
    calculationError: state.calculationError,
    editingRouteId: state.editingRouteId,
    editingRouteVersion: state.editingRouteVersion,
    routeSchemaVersion: state.routeSchemaVersion,
    routingEngine: state.routingEngine,
    brouterProfile: state.brouterProfile,
    totals: segmentTotals(state.segments),
    canSave: state.waypoints.length >= 2 && !state.isCalculating && !saveRouteMutation.isPending,
    isDirty: state.waypoints.length > 0,

    ...waypoints,
    calculateSegment: routing.calculateSegment,
    ...offroad,
    setSportType,
    setRouteModifiers,
    setRoutingEngine: routing.setRoutingEngine,
    setBrouterProfile: routing.setBrouterProfile,
    ...loading,
    clear,
    clearError,
    capabilities: capabilities.data ?? null,
    capabilitiesLoading: capabilities.isLoading,
    ...elevation,
    profile: profileState,
    scalePin,
    scaleHover,
    scaleEffective: scalePin ?? scaleHover,
    togglePin,
    setScaleHover,
    resetScalePin,
    routeStats: state.routeStats,
    lazyFillPendingSave: state.lazyFillPendingSave,
    lazyFillInProgress: state.lazyFillInProgress,
    forceMigrateAndSave,
  }
}
