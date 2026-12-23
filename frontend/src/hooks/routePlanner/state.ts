import { useCallback } from 'react'
import type { PlannedRoute, RouteWaypoint, RouteSegment } from '@/api/routes'
import { useEditHistory } from '@/hooks/useEditHistory'
import type { ProfileConfig } from '@/lib/routingProfiles'
import { DEFAULT_ROUTING_PROFILE, readStoredProfile } from './profileNames'
import type { SavedProfile } from './legElevations'
import type { PendingLeg } from './legWork'
import type { LegFailure, RouteCalculationError, RoutingEngine } from './routingErrors'
import type { RouteStats } from './stats'

/** Identifies a segment by its from/to waypoint IDs. */
export type SegmentKey = { from: string; to: string }

/** What the user can undo. */
export type PlannerStep =
  | 'addWaypoint'
  | 'insertWaypoint'
  | 'moveWaypoint'
  | 'removeWaypoint'
  | 'reorderWaypoints'
  | 'drawLeg'
  | 'routeLeg'
  | 'shapeLeg'
  | 'changeProfile'
  | 'changeEngine'
  | 'clear'
  | 'applySuggestion'

export interface RoutePlannerState {
  waypoints: RouteWaypoint[]
  segments: RouteSegment[]
  /** Built-in profile with the values the user has changed. The server adds the others. */
  profileConfig: ProfileConfig
  sportType: string
  subType: string | null
  isElectric: boolean
  isIndoor: boolean
  isVirtual: boolean
  isCommute: boolean
  /** Legs waiting for their line or its elevations, by leg key. */
  pendingLegs: Record<string, PendingLeg>
  /** Legs whose last calculation failed, by leg key. */
  failedLegs: Record<string, LegFailure>
  /** The error of a calculation other than that of a leg, see `calculationErrorOf`. */
  calculationError: RouteCalculationError | null
  routingEngine: RoutingEngine
  brouterProfile: string
  // Each load, clear or suggestion starts a new edit, even for the same object or an unsaved draft.
  editSession: symbol
  loadedRoute: PlannedRoute | null
  routeStats: RouteStats | null
  // Per-segment stats and the aggregate must change atomically with the geometry.
  statsCache: Record<string, RouteStats>
  /** See `routeElevationProfile` for the profile of the current route. */
  savedProfile: SavedProfile | null
  routeSchemaVersion: number | null
  pendingFill: symbol | null
  lazyFillPendingSave: boolean
  dirtyEngines: Record<RoutingEngine, boolean>
  /** The revision of the history that was loaded or saved last, null without a saved one in this edit. */
  savedRevision: number | null
}

export const INITIAL_STATE: RoutePlannerState = {
  waypoints: [],
  segments: [],
  profileConfig: { profile: DEFAULT_ROUTING_PROFILE },
  sportType: 'hiking',
  subType: null,
  isElectric: false,
  isIndoor: false,
  isVirtual: false,
  isCommute: false,
  pendingLegs: {},
  failedLegs: {},
  calculationError: null,
  routingEngine: 'badrouter',
  brouterProfile: 'hiking-mountain',
  routeStats: null,
  statsCache: {},
  editSession: Symbol(),
  loadedRoute: null,
  savedProfile: null,
  routeSchemaVersion: null,
  pendingFill: null,
  lazyFillPendingSave: false,
  dirtyEngines: { badrouter: false, brouter: false },
  savedRevision: null,
}

const HISTORY_LIMIT = 20

/**
 * The planner on its undo history. An action of the user is a `commit`, see
 * `PlannerStep`. Everything else changes states without a step. It must tell
 * which ones it means, because by the time an answer arrives, the state it was
 * requested for may be one to undo or redo.
 */
export function usePlannerState() {
  const history = useEditHistory<RoutePlannerState, PlannerStep>(
    revision => ({ ...INITIAL_STATE, profileConfig: { profile: readStoredProfile() }, savedRevision: revision }),
    HISTORY_LIMIT,
  )
  const {
    value,
    getValue: getState,
    getRevision,
    commit: commitValue,
    begin,
    change,
    patch,
    reset: startOver,
  } = history

  /** Adds a step, or none when `update` returns the state it was given. */
  const commit = useCallback(
    (step: PlannerStep, update: (s: RoutePlannerState) => RoutePlannerState) => commitValue(update(getState()), step),
    [commitValue, getState],
  )

  /** Begins a step that lasts until `finish` or `cancel`, with a first change. */
  const open = useCallback(
    (step: PlannerStep, first: RoutePlannerState) => {
      begin(step)
      change(first)
    },
    [begin, change],
  )

  /** Changes the state that is shown, and none to undo or redo. */
  const patchCurrent = useCallback(
    (update: (s: RoutePlannerState) => RoutePlannerState) => {
      const current = getRevision()
      patch((s, revision) => (revision === current ? update(s) : s))
    },
    [getRevision, patch],
  )

  /** Starts a new history. The new state counts as saved. */
  const reset = useCallback(
    (update: (s: RoutePlannerState) => RoutePlannerState) => {
      const next = update(getState())
      startOver(revision => ({ ...next, savedRevision: revision }))
    },
    [getState, startOver],
  )

  return { ...history, state: value, getState, commit, open, patchCurrent, reset }
}

/** A new route with the settings of the current one. Everything that starts another route builds on it. */
export const emptyRoute = (s: RoutePlannerState): RoutePlannerState => ({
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
})

/** What the planner takes from the route it edits, after loading and after saving it. */
export function savedRouteState(route: PlannedRoute) {
  return {
    loadedRoute: route,
    ...sportOf(route),
  } satisfies Partial<RoutePlannerState>
}

export function sportOf(route: PlannedRoute) {
  return {
    sportType: route.sport_type,
    subType: route.sub_type ?? null,
    isElectric: route.is_electric ?? false,
    isIndoor: route.is_indoor ?? false,
    isVirtual: route.is_virtual ?? false,
    isCommute: route.is_commute ?? false,
  } satisfies Partial<RoutePlannerState>
}

export type Planner = ReturnType<typeof usePlannerState>
