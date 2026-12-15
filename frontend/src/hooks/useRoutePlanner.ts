import { useCallback, useState } from 'react'
import type { PlannedRoute } from '@/api/routes'
import type { ProfileConfig } from '@/lib/routingProfiles'
import { useCapabilities } from './useCapabilities'
import { segmentTotals } from './routePlanner/geometry'
import { INITIAL_STATE, usePlannerState } from './routePlanner/state'
import { useOffroadEditing, useOffroadElevation } from './routePlanner/useOffroadEditing'
import { useProfileDefaults } from './routePlanner/useProfileDefaults'
import { useRouteElevation } from './routePlanner/useRouteElevation'
import { useRouteLoading } from './routePlanner/useRouteLoading'
import { useRouteSaving } from './routePlanner/useRouteSaving'
import { useRouting } from './routePlanner/useRouting'
import { useWaypointEditing } from './routePlanner/useWaypointEditing'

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
  const planner = usePlannerState()
  const { state, updateState } = planner
  const capabilities = useCapabilities()

  const [scalePin, setScalePin] = useState<Scale | null>(null)
  const [scaleHover, setScaleHover] = useState<Scale | null>(null)

  const togglePin = useCallback((kind: Scale) => {
    setScalePin(prev => (prev === kind ? null : kind))
  }, [])

  const resetScalePin = useCallback(() => {
    setScalePin(null)
    setScaleHover(null)
  }, [])

  const scheduleFill = useOffroadElevation(planner)
  const routing = useRouting(planner, capabilities.data, resetScalePin, scheduleFill)
  const waypoints = useWaypointEditing(planner, routing)
  const offroad = useOffroadEditing(planner, routing.calculateSegment, scheduleFill)
  const resolveProfile = useProfileDefaults(planner, capabilities, routing.recalculateAll)
  const loading = useRouteLoading(planner, resolveProfile, resetScalePin)
  const { saveRouteMutation, forceMigrateAndSave } = useRouteSaving(planner, loading.loadRoute)
  const elevation = useRouteElevation(planner)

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
