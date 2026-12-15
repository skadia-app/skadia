import { useState, useCallback, useRef } from 'react'
import type { PlannedRoute, RouteWaypoint, RouteSegment, RouteElevationPoint } from '@/api/routes'
import type { ProfileConfig } from '@/lib/routingProfiles'
import type { RouteCalculationError, RoutingEngine } from './routingErrors'
import type { RouteStats } from './stats'

/** Identifies a segment by its from/to waypoint IDs. */
export type SegmentKey = { from: string; to: string }

export interface RoutePlannerState {
  waypoints: RouteWaypoint[]
  segments: RouteSegment[]
  profileConfig: ProfileConfig | null
  sportType: string
  subType: string | null
  isElectric: boolean
  isIndoor: boolean
  isVirtual: boolean
  isCommute: boolean
  isCalculating: boolean
  calculationError: RouteCalculationError | null
  editingRouteId: string | null
  editingRouteVersion: number | null
  routingEngine: RoutingEngine
  brouterProfile: string
  loadedRoute: PlannedRoute | null
  routeStats: RouteStats | null
  // Per-segment stats and the aggregate must change atomically with the geometry.
  statsCache: Record<string, RouteStats>
  effectiveProfile: RouteElevationPoint[] | null
  profileSource: 'segments' | 'dem-fallback' | 'none'
  routeSchemaVersion: number | null
  lazyFillInProgress: boolean
  lazyFillToken: number
  lazyFillPendingSave: boolean
  dirtyEngines: Record<RoutingEngine, boolean>
}

export const INITIAL_STATE: RoutePlannerState = {
  waypoints: [],
  segments: [],
  profileConfig: null,
  sportType: 'hiking',
  subType: null,
  isElectric: false,
  isIndoor: false,
  isVirtual: false,
  isCommute: false,
  isCalculating: false,
  calculationError: null,
  editingRouteId: null,
  editingRouteVersion: null,
  routingEngine: 'badrouter',
  brouterProfile: 'hiking-mountain',
  routeStats: null,
  statsCache: {},
  loadedRoute: null,
  profileSource: 'none',
  effectiveProfile: null,
  routeSchemaVersion: null,
  lazyFillInProgress: false,
  lazyFillToken: 0,
  lazyFillPendingSave: false,
  dirtyEngines: { badrouter: false, brouter: false },
}

// Actions can run back to back before React renders. Apply each transition
// synchronously so the next action sees it even when React batches the renders.
export function usePlannerState() {
  const [state, setState] = useState(INITIAL_STATE)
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

export type PlannerActions = Pick<ReturnType<typeof usePlannerState>, 'getState' | 'updateState'>
