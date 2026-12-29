import { useCallback, useMemo, useState } from 'react'
import { useCapabilities } from './useCapabilities'
import { segmentTotals } from './routePlanner/geometry'
import { routeElevationProfile } from './routePlanner/legElevations'
import { calculationErrorOf, isIncomplete, isRouting, withDismissedFailures } from './routePlanner/legWork'
import { writeStoredProfile } from './routePlanner/profileNames'
import { emptyRoute, usePlannerState } from './routePlanner/state'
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
export type { PlannerStep, SegmentKey } from './routePlanner/state'
export { deserializeRouteStats, mergeSegmentStatsForState, type RouteStats } from './routePlanner/stats'

type Scale = 'sac' | 'mtb' | 'vf'

export function useRoutePlanner(paused = false) {
  const planner = usePlannerState()
  const { state, revision, getState, commit, patchCurrent, reset } = planner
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
  const { forceMigrateAndSave, ...saving } = useRouteSaving(planner, loading.loadRoute, paused)
  const { segments, waypoints: places, savedProfile } = state
  const elevationProfile = useMemo(
    () => routeElevationProfile({ segments, waypoints: places, savedProfile }),
    [segments, places, savedProfile],
  )

  const clear = useCallback(() => commit('clear', emptyRoute), [commit])
  const close = useCallback(() => reset(emptyRoute), [reset])
  const clearError = useCallback(() => patchCurrent(withDismissedFailures), [patchCurrent])

  // The profile last used in this browser follows, since choosing a profile has changed it too.
  const travel = useCallback(
    (step: () => boolean) => {
      const { profile } = getState().profileConfig
      step()
      const reached = getState().profileConfig.profile
      if (reached !== profile) writeStoredProfile(reached)
    },
    [getState],
  )
  const undo = useCallback(() => travel(planner.undo), [travel, planner.undo])
  const redo = useCallback(() => travel(planner.redo), [travel, planner.redo])

  const isCalculating = isRouting(state)

  return {
    waypoints: state.waypoints,
    segments: state.segments,
    sportType: state.sportType,
    subType: state.subType,
    isElectric: state.isElectric,
    isCalculating,
    calculationError: calculationErrorOf(state),
    loadedRoute: state.loadedRoute,
    editingRouteId: state.loadedRoute?.id ?? null,
    /** Changes when another route is planned, also one with the same ID. */
    editSession: state.editSession,
    routeSchemaVersion: state.routeSchemaVersion,
    routingEngine: state.routingEngine,
    brouterProfile: state.brouterProfile,
    totals: segmentTotals(state.segments),
    canSave: state.waypoints.length >= 2 && !isIncomplete(state) && !saving.isSaving,
    hasUnsavedChanges: state.waypoints.length > 0 && revision !== state.savedRevision,
    ...waypoints,
    ...offroad,
    setRoutingEngine: routing.setRoutingEngine,
    setBrouterProfile: routing.setBrouterProfile,
    ...loading,
    clear,
    close,
    clearError,
    revision,
    undo,
    redo,
    canUndo: planner.canUndo,
    canRedo: planner.canRedo,
    undoStep: planner.undoLabel,
    redoStep: planner.redoLabel,
    retryFailedLegs,
    capabilities: capabilities.data ?? null,
    capabilitiesPending: capabilities.isPending,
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
