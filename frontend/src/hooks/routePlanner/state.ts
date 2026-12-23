import { useState, useCallback, useRef } from 'react'
import type { PlannedRoute, RouteWaypoint, RouteSegment } from '@/api/routes'
import type { ProfileConfig } from '@/lib/routingProfiles'
import { DEFAULT_ROUTING_PROFILE, readStoredProfile } from './profileNames'
import type { SavedProfile } from './legElevations'
import type { PendingLeg } from './legWork'
import type { LegFailure, RouteCalculationError, RoutingEngine } from './routingErrors'
import type { RouteStats } from './stats'

/** Identifies a segment by its from/to waypoint IDs. */
export type SegmentKey = { from: string; to: string }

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
  // Each load or clear starts a new edit, even for the same object or an unsaved draft.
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
}

// Actions can run back to back before React renders. Apply each transition
// synchronously so the next action sees it even when React batches the renders.
export function usePlannerState() {
  const [state, setState] = useState<RoutePlannerState>(() => ({
    ...INITIAL_STATE,
    profileConfig: { profile: readStoredProfile() },
  }))
  const latest = useRef(state)
  const getState = useCallback(() => latest.current, [])
  const updateState = useCallback((update: (s: RoutePlannerState) => RoutePlannerState) => {
    const next = update(latest.current)
    if (next === latest.current) return
    latest.current = next
    setState(next)
  }, [])

  return { state, getState, updateState }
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

export type PlannerActions = Pick<ReturnType<typeof usePlannerState>, 'getState' | 'updateState'>
