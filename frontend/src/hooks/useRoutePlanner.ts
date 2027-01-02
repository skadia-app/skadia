import { useCallback, useEffect, useMemo, useState } from 'react'
import { useCapabilities } from './useCapabilities'
import { hasGpxOriginals, originalsPreserved } from './routePlanner/gpxOriginal'
import { isGpxOriginal, routeMeasurements } from './routePlanner/legElevations'
import {
  calculationErrorOf,
  hasUnresolvedLine,
  isIncomplete,
  isRouting,
  legKeysWithoutLine,
  withDismissedFailures,
  wouldRecalculateEngine,
  withPathBanChoice,
  withRecalculation,
} from './routePlanner/legWork'
import { writeStoredProfile } from './routePlanner/profileNames'
import { plannerGpxSaveError } from './routePlanner/routePayload'
import { hasLine } from './routePlanner/routeAxis'
import { emptyRoute, routeUse, usePlannerState } from './routePlanner/state'
import { useOffroadEditing } from './routePlanner/useOffroadEditing'
import { useAvailableEngine } from './routePlanner/useAvailableEngine'
import { useLegQueue } from './routePlanner/useLegQueue'
import { useRouteLoading } from './routePlanner/useRouteLoading'
import { useRouteSaving } from './routePlanner/useRouteSaving'
import { bikeProfile, ignoredPathBansM } from './routePlanner/pathBans'
import { useRouting } from './routePlanner/useRouting'
import { useWaypointEditing, type EditOriginalOptions } from './routePlanner/useWaypointEditing'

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
  const [askingAt, setAskingAt] = useState<number | null>(null)
  useEffect(() => {
    if (askingAt !== null && askingAt !== revision) setAskingAt(null)
  }, [askingAt, revision])
  const { getRevision } = planner
  const changePathBans = useCallback(
    (confirmed = false) => {
      const s = getState()
      if (s.routingEngine !== 'badrouter' || s.substituteProfiles.badrouter || !bikeProfile(s.profileConfig.profile))
        return
      if (!s.pathBans && !confirmed) {
        setAskingAt(getRevision())
        return
      }
      commit('changePathBans', current => withRecalculation(withPathBanChoice(current, confirmed), !confirmed))
    },
    [getState, getRevision, commit],
  )
  const prompt =
    askingAt === revision
      ? {
          cancel: () => setAskingAt(null),
          confirm: () => {
            setAskingAt(null)
            if (getRevision() === askingAt) changePathBans(true)
          },
        }
      : null
  const { forceMigrateAndSave, ...saving } = useRouteSaving(planner, loading.loadRoute, paused)
  const { segments, waypoints: places, savedProfile, loadedRoute, gpxDraft } = state
  const { elevationProfile, totals } = useMemo(
    () => routeMeasurements({ segments, waypoints: places, savedProfile, loadedRoute, gpxDraft }),
    [segments, places, savedProfile, loadedRoute, gpxDraft],
  )
  const gpxSaveError = useMemo(() => plannerGpxSaveError(state), [state])
  const needsOriginalReplacementConfirmationOnSave = useMemo(
    () =>
      Boolean(
        state.loadedRoute?.segments.some(isGpxOriginal) &&
          originalsPreserved(state.loadedRoute.segments, state.segments) === 'replaced',
      ),
    [state.loadedRoute, state.segments],
  )

  const clear = useCallback(
    (options?: EditOriginalOptions) => {
      if (getState().segments.some(isGpxOriginal) && !options?.replaceOriginals) return
      commit('clear', emptyRoute)
    },
    [getState, commit],
  )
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
  const isTrulyEmpty = state.waypoints.length === 0 && !planner.canUndo && !planner.canRedo
  const isCleanSaved = state.loadedRoute !== null && revision === state.savedRevision && !planner.canRedo
  const getEditSession = useCallback(() => getState().editSession, [getState])

  return {
    waypoints: state.waypoints,
    ignorePathBans: !!state.pathBans,
    ignoredPathBansM: isCalculating || hasUnresolvedLine(state) ? undefined : ignoredPathBansM(state),
    togglePathBans: () => changePathBans(),
    pathBanPrompt: prompt,
    segments: state.segments,
    sportType: state.sportType,
    subType: state.subType,
    isElectric: state.isElectric,
    use: routeUse(state),
    isCalculating,
    calculationError: calculationErrorOf(state),
    loadedRoute: state.loadedRoute,
    draftName: state.gpxDraft?.name ?? '',
    editingRouteId: state.loadedRoute?.id ?? null,
    /** Changes when another route is planned, also one with the same ID. */
    editSession: state.editSession,
    getEditSession,
    getRevision: planner.getRevision,
    savedRevision: state.savedRevision,
    routeSchemaVersion: state.routeSchemaVersion,
    routingEngine: state.routingEngine,
    brouterProfile: state.brouterProfile,
    totals,
    hasGpxOriginals: hasGpxOriginals(state),
    gpxSaveError,
    needsOriginalReplacementConfirmationOnSave,
    hasUnresolvedLine: hasUnresolvedLine(state),
    /** Not even an old line is there for some legs. Old routes have segments without one. */
    hasGaps: legKeysWithoutLine(state).length > 0 || !state.segments.every(hasLine),
    canSave: state.waypoints.length >= 2 && !isIncomplete(state) && !saving.isSaving && gpxSaveError === null,
    hasUnsavedChanges: state.waypoints.length > 0 && revision !== state.savedRevision,
    hasProtectedWork: !isTrulyEmpty && !isCleanSaved,
    ...waypoints,
    ...offroad,
    setRoutingEngine: routing.setRoutingEngine,
    wouldRecalculateEngine: useCallback(
      (engine: Parameters<typeof routing.setRoutingEngine>[0]) => wouldRecalculateEngine(getState(), engine),
      [getState],
    ),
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
    capabilitiesSettled: capabilities.data !== undefined || capabilities.isError,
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
