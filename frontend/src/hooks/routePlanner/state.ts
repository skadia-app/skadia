import type { PathBans } from './pathBans'
import { useCallback } from 'react'
import type { PlannedRoute, RouteWaypoint, RouteSegment } from '@/api/routes'
import { useEditHistory } from '@/hooks/useEditHistory'
import { readProfileConfig, profileSnapshot, type ProfileConfig } from '@/lib/routingProfiles'
import {
  brouterProfileForRoute,
  profileNameForRoute,
  DEFAULT_ROUTING_PROFILE,
  isRoutingProfile,
  readStoredProfile,
} from './profileNames'
import type { SavedProfile } from './legElevations'
import { isGpxOriginal } from './routeAxis'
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
  | 'changePathBans'
  | 'changeEngine'
  | 'clear'
  | 'applySuggestion'

export interface RoutePlannerState {
  pathBans: PathBans
  waypoints: RouteWaypoint[]
  segments: RouteSegment[]
  /** Built-in profile with the values the user has changed. The server adds the others. */
  profileConfig: ProfileConfig
  /** Identity of the existing line in this history step. Saving rebinds loadedRoute in every step. */
  lineProfile?: { profile: string; routing_engine: RoutingEngine | null; routing_profile?: unknown }
  sportType: string
  subType: string | null
  isElectric: boolean
  isIndoor: boolean
  isVirtual: boolean
  isCommute: boolean
  /** The sport belongs to this route. A new one only takes over that of the route before. */
  hasOwnSport: boolean
  /** Profiles that only stand in for one the planner does not know, until the user chooses one. */
  substituteProfiles: Record<RoutingEngine, boolean>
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
  /** One GPX creation can be retried across all undoable steps, including Clear and Apply suggestion. */
  gpxSaveScope: symbol | null
  loadedRoute: PlannedRoute | null
  /** Keep GPX creation semantics through edits, even after the last original leg is replaced. */
  gpxDraft: { name: string } | null
  /** Original file data is available only for creating a separate route from this undo step. */
  undoCopy?: {
    source: Pick<RoutePlannerState, 'segments' | 'waypoints'>
    revision: number
  }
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
  pathBans: null,
  waypoints: [],
  segments: [],
  profileConfig: { profile: DEFAULT_ROUTING_PROFILE },
  sportType: 'hiking',
  subType: null,
  isElectric: false,
  isIndoor: false,
  isVirtual: false,
  isCommute: false,
  hasOwnSport: false,
  substituteProfiles: { badrouter: false, brouter: false },
  pendingLegs: {},
  failedLegs: {},
  calculationError: null,
  routingEngine: 'badrouter',
  brouterProfile: 'hiking-mountain',
  routeStats: null,
  statsCache: {},
  editSession: Symbol(),
  gpxSaveScope: null,
  loadedRoute: null,
  gpxDraft: null,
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
  const { value, getValue: getState, getRevision, commit: commitValue, patch, reset: startOver } = history

  /** Adds a step, or none when `update` returns the state it was given. */
  const commit = useCallback(
    (step: PlannerStep, update: (s: RoutePlannerState) => RoutePlannerState) => commitValue(update(getState()), step),
    [commitValue, getState],
  )

  /** Changes the state that is shown, and none to undo or redo. */
  const patchCurrent = useCallback(
    (update: (s: RoutePlannerState) => RoutePlannerState) => {
      const current = getRevision()
      patch((s, revision) => (revision === current ? update(s) : s))
    },
    [getRevision, patch],
  )

  /** Starts a new history. The new state counts as saved unless `saved` is false. */
  const reset = useCallback(
    (update: (s: RoutePlannerState) => RoutePlannerState, options?: { saved?: boolean }) => {
      const next = update(getState())
      startOver(revision => ({
        ...next,
        gpxSaveScope: next.editSession,
        savedRevision: options?.saved === false ? null : revision,
      }))
    },
    [getState, startOver],
  )

  return { ...history, state: value, getState, commit, patchCurrent, reset }
}

/** A new route with the settings of the current one. Everything that starts another route builds on it. */
export const emptyRoute = (s: RoutePlannerState): RoutePlannerState => ({
  ...INITIAL_STATE,
  editSession: Symbol(),
  gpxSaveScope: s.gpxSaveScope,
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

/** An original without a routing engine carries the profile derived from its confirmed sport. */
export function routeProfiles(route: PlannedRoute) {
  const profile = profileNameForRoute(route)
  const brouterProfile =
    !route.routing_engine && route.segments.some(isGpxOriginal)
      ? brouterProfileForRoute({ routing_engine: 'brouter', profile })
      : brouterProfileForRoute(route)
  const stored = route.enrichment?.routing_profile
  const substitute = !isRoutingProfile(route.profile?.trim())
  const config = !substitute && route.routing_engine !== 'brouter' ? readProfileConfig(stored, profile) : undefined
  return {
    profileConfig: config ?? { profile },
    lineProfile: route.segments.every(isGpxOriginal)
      ? undefined
      : {
          profile: route.profile,
          routing_engine: route.routing_engine ?? null,
          routing_profile: stored,
        },
    substituteProfiles: {
      badrouter: substitute,
      brouter: route.routing_engine === 'brouter' ? !brouterProfile : substitute,
    },
    ...(brouterProfile && { brouterProfile }),
  }
}

/** What the planner takes from the route it edits, after loading and after saving it. */
export function savedRouteState(route: PlannedRoute, currentRevision = false) {
  return {
    loadedRoute: route,
    gpxDraft: null,
    ...sportOf(route),
    ...(currentRevision && !route.routing_engine && route.segments.some(isGpxOriginal) && routeProfiles(route)),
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
    hasOwnSport: true,
  } satisfies Partial<RoutePlannerState>
}

type ProfileSelection = Pick<RoutePlannerState, 'routingEngine' | 'profileConfig' | 'brouterProfile'>

function plannerProfileKey(s: ProfileSelection) {
  return s.routingEngine === 'brouter' ? s.brouterProfile : s.profileConfig.profile
}

export function plannerProfile(s: ProfileSelection) {
  const routing_engine = s.routingEngine
  const profile = plannerProfileKey(s)
  if (routing_engine === 'brouter') return { profile, routing_engine }
  return { profile, routing_engine, routing_profile: profileSnapshot(s.profileConfig) }
}

/** What the planned route is used for, as far as it is known. */
export interface RouteUse {
  routing_engine: RoutingEngine
  /** The chosen profile, empty when it is only a substitute. */
  profile: string
  /** The sport of the route itself, empty for a new one. */
  sport_type: string
}

export function routeUse(s: RoutePlannerState): RouteUse {
  return {
    routing_engine: s.routingEngine,
    profile: s.substituteProfiles[s.routingEngine] ? '' : plannerProfileKey(s),
    sport_type: s.hasOwnSport ? s.sportType : '',
  }
}

export type Planner = ReturnType<typeof usePlannerState>
