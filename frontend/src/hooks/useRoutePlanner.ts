import { useCallback, useMemo, useState } from 'react'
import { useCapabilities } from './useCapabilities'
import { segmentTotals } from './routePlanner/geometry'
import { routeElevationProfile } from './routePlanner/legElevations'
import { calculationErrorOf, isRouting, withDismissedFailures } from './routePlanner/legWork'
import { INITIAL_STATE, usePlannerState } from './routePlanner/state'
import { useOffroadEditing } from './routePlanner/useOffroadEditing'
import { useAvailableEngine } from './routePlanner/useAvailableEngine'
import { useLegQueue } from './routePlanner/useLegQueue'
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

  // The router is chosen before the queue asks it.
  useAvailableEngine(planner, capabilities.data)
  const { retryFailedLegs } = useLegQueue(planner, capabilities)
  const routing = useRouting(planner, capabilities.data)
  const waypoints = useWaypointEditing(planner)
  const offroad = useOffroadEditing(planner)
  const loading = useRouteLoading(planner, capabilities.data, resetScalePin)
  const { forceMigrateAndSave, ...saving } = useRouteSaving(planner, loading.loadRoute)
  const { segments, waypoints: places, savedProfile } = state
  const elevationProfile = useMemo(
    () => routeElevationProfile({ segments, waypoints: places, savedProfile }),
    [segments, places, savedProfile],
  )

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
      editSession: Symbol(),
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
    updateState(withDismissedFailures)
  }, [updateState])

  const isCalculating = isRouting(state)

  return {
    waypoints: state.waypoints,
    segments: state.segments,
    sportType: state.sportType,
    subType: state.subType,
    isElectric: state.isElectric,
    isIndoor: state.isIndoor,
    isVirtual: state.isVirtual,
    isCommute: state.isCommute,
    isCalculating,
    calculationError: calculationErrorOf(state),
    editingRouteId: state.editingRouteId,
    editingRouteVersion: state.editingRouteVersion,
    routeSchemaVersion: state.routeSchemaVersion,
    routingEngine: state.routingEngine,
    brouterProfile: state.brouterProfile,
    totals: segmentTotals(state.segments),
    canSave: state.waypoints.length >= 2 && !isCalculating && !saving.isSaving,
    isDirty: state.waypoints.length > 0,
    ...waypoints,
    ...offroad,
    setSportType,
    setRouteModifiers,
    setRoutingEngine: routing.setRoutingEngine,
    setBrouterProfile: routing.setBrouterProfile,
    ...loading,
    clear,
    clearError,
    retryFailedLegs,
    capabilities: capabilities.data ?? null,
    capabilitiesLoading: capabilities.isLoading,
    elevationProfile,
    profile: {
      config: state.profileConfig,
      name: state.profileConfig.profile,
      setAndRecalculate: routing.setProfileAndRecalculate,
      ...saving,
    },
    scalePin,
    scaleHover,
    scaleEffective: scalePin ?? scaleHover,
    togglePin,
    setScaleHover,
    resetScalePin,
    routeStats: state.routeStats,
    lazyFillPendingSave: state.lazyFillPendingSave,
    lazyFillInProgress: state.pendingFill !== null,
    forceMigrateAndSave,
  }
}
