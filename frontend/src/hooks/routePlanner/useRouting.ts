import { useCallback } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { computeInternalRoute, computeRoute, type RouteSegment, type RouteWaypoint } from '@/api/routes'
import type { useCapabilities } from '@/hooks/useCapabilities'
import { loadedProfileDefaults } from '@/hooks/useRoutingProfileDefaults'
import { featureAvailable, featureReason } from '@/lib/deploymentCapabilities'
import { sameProfile, type ProfileConfig } from '@/lib/routingProfiles'
import { useToast } from '@/lib/toast'
import { buildSegmentFromFeature, legEnds, segmentsInWaypointOrder } from './geometry'
import { writeStoredProfile } from './profileNames'
import {
  errorWithoutSegments,
  isSegment,
  routingCalculationError,
  routingFailureOf,
  withFailedSegment,
  type RoutingEngine,
  type RoutingFailure,
} from './routingErrors'
import type { PlannerActions, RoutePlannerState } from './state'
import { routersKnown } from './useAvailableEngine'
import { extractRouteStatsFromFeature, mergeSegmentStatsForState, segmentKey, type RouteStats } from './stats'

interface SegmentCalculationOptions {
  // A line ending at the old waypoint position must be removed on failure.
  endpointsMoved?: boolean
}

/**
 * State without the segment between `fromId` and `toId`, with its cached
 * stats. The aggregate stats follow the remaining segments when all of them
 * are cached; otherwise they are dropped, since their ranges point into the
 * line of the removed segment.
 */
function withoutSegment(s: RoutePlannerState, fromId: string, toId: string): RoutePlannerState {
  const segments = s.segments.filter(seg => !(seg.from_waypoint === fromId && seg.to_waypoint === toId))
  if (segments.length === s.segments.length) return s
  const statsCache = { ...s.statsCache }
  delete statsCache[`${fromId}:${toId}`]
  const allCached = segments.every(seg => statsCache[segmentKey(seg)])
  return {
    ...s,
    segments,
    statsCache,
    routeStats: allCached ? mergeSegmentStatsForState(segments, statsCache) : null,
  }
}

function withCalculatedSegment(
  state: RoutePlannerState,
  segment: RouteSegment,
  stats: RouteStats | null,
  engine: RoutingEngine,
): RoutePlannerState {
  const { from_waypoint: from, to_waypoint: to } = segment
  const next = [...state.segments]
  const idx = next.findIndex(seg => seg.from_waypoint === from && seg.to_waypoint === to)
  if (idx < 0) next.push(segment)
  else next[idx] = segment
  const segments = segmentsInWaypointOrder(next, state.waypoints)
  const statsCache = { ...state.statsCache }
  if (stats) statsCache[segmentKey(segment)] = stats
  else delete statsCache[segmentKey(segment)]

  // Saved routes carry only aggregate enrichment. Keep it until the segment
  // cache covers the whole route, otherwise an edit hides the untouched legs.
  const complete = segments.every(seg => statsCache[segmentKey(seg)])
  return {
    ...state,
    segments,
    statsCache,
    routeStats: complete || !state.routeStats ? mergeSegmentStatsForState(segments, statsCache) : state.routeStats,
    isCalculating: false,
    calculationError: errorWithoutSegments(state.calculationError, isSegment(from, to)),
    dirtyEngines: { ...state.dirtyEngines, [engine]: false },
  }
}

function beginRecalculation(s: RoutePlannerState, geometry: 'keep' | 'clear'): RoutePlannerState {
  return {
    ...s,
    segments: geometry === 'keep' ? s.segments : [],
    isCalculating: true,
    calculationError: null,
    routeStats: null,
    statsCache: {},
  }
}

export function useRouting(
  { getState, updateState }: PlannerActions,
  capabilitiesQuery: ReturnType<typeof useCapabilities>,
  resetScalePin: () => void,
  scheduleFill: (segment: RouteSegment) => void,
) {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const queryClient = useQueryClient()
  const capabilities = capabilitiesQuery.data
  const canRoute = routersKnown(capabilitiesQuery)

  const unavailable = useCallback(
    (engine: RoutingEngine, action: 'calculate' | 'switch') => {
      if (engine !== 'badrouter' || !capabilities || featureAvailable(capabilities, 'badrouter')) return false
      const reason = featureReason(capabilities, 'badrouter') ?? t('routePlanner.hook.notAvailable')
      addToast({
        type: 'error',
        title: t('routePlanner.hook.badRouterUnavailable'),
        message:
          action === 'switch'
            ? t('routePlanner.hook.savedBadRouterVisibleOnly', { reason })
            : t('routePlanner.hook.recalculateUnavailable', { reason }),
        duration: 5000,
      })
      return true
    },
    [capabilities, addToast, t],
  )

  const requestSegment = useCallback(
    async (
      from: RouteWaypoint,
      to: RouteWaypoint,
      {
        profileConfig,
        routingEngine: engine,
        brouterProfile,
      }: Pick<RoutePlannerState, 'profileConfig' | 'routingEngine' | 'brouterProfile'>,
      options: SegmentCalculationOptions = {},
    ) => {
      // Waypoints can be removed or reordered while requests are pending. Then
      // neither a new request nor a late answer for the old leg has any effect.
      const isLeg = () => legEnds(getState().waypoints, from.id, to.id) !== null
      if (!canRoute || !isLeg()) return
      if (unavailable(engine, 'calculate')) {
        updateState(s => ({ ...s, isCalculating: false, calculationError: { kind: 'unavailable' } }))
        return
      }
      // A retry only clears this leg's failure. Other missing legs stay visible.
      updateState(s => ({
        ...s,
        isCalculating: true,
        calculationError:
          s.calculationError?.kind === 'routing' && s.calculationError.source === 'segment'
            ? errorWithoutSegments(s.calculationError, isSegment(from.id, to.id))
            : null,
      }))
      const points = [from.latlng, to.latlng]
      const discard = () => updateState(s => ({ ...s, isCalculating: false }))
      const fail = (failure: RoutingFailure) => {
        if (!isLeg()) return discard()
        const error = routingCalculationError(failure, engine, 'segment', from, to, points)
        updateState(s => ({
          ...(options.endpointsMoved ? withoutSegment(s, from.id, to.id) : s),
          isCalculating: false,
          calculationError: withFailedSegment(s.calculationError, error),
        }))
      }
      try {
        const result =
          engine === 'brouter'
            ? await computeRoute(points, brouterProfile)
            : await computeInternalRoute(from.latlng, to.latlng, profileConfig)
        const failure = routingFailureOf(result)
        if (failure) return fail(failure)
        if (!isLeg()) return discard()

        const feature = result.features[0]
        const segment = buildSegmentFromFeature(from, to, feature)
        const stats = extractRouteStatsFromFeature(feature)
        updateState(s => withCalculatedSegment(s, segment, stats, engine))
        if (segment.mode === 'offroad' && segment.geometry) scheduleFill(segment)
      } catch {
        fail({ status: 'error', pointIndices: [] })
      }
    },
    [canRoute, unavailable, getState, updateState, scheduleFill],
  )

  const calculateSegment = useCallback(
    (from: RouteWaypoint, to: RouteWaypoint) => requestSegment(from, to, getState()),
    [requestSegment, getState],
  )

  // Each run uses one snapshot of the routing settings for all its segments.
  const routeWaypoints = useCallback(
    async (waypoints: RouteWaypoint[], options?: SegmentCalculationOptions) => {
      const settings = getState()
      for (let i = 1; i < waypoints.length; i++) {
        await requestSegment(waypoints[i - 1], waypoints[i], settings, options)
      }
    },
    [getState, requestSegment],
  )

  // An explicit recalculate resets the scale selection. A profile change
  // preserves it. Both leave the old line visible while requests are pending.
  const recalculate = useCallback(
    async (config?: ProfileConfig) => {
      const current = getState().profileConfig
      if (config && sameProfile(config, current, loadedProfileDefaults(queryClient, current.profile))) return
      if (!config) resetScalePin()
      updateState(s => ({
        ...beginRecalculation(s, 'keep'),
        profileConfig: config ?? s.profileConfig,
        dirtyEngines: { ...s.dirtyEngines, [s.routingEngine]: true },
      }))
      if (config) writeStoredProfile(config.profile)
      const { waypoints } = getState()
      if (waypoints.length >= 2) await routeWaypoints(waypoints)
      updateState(s => ({ ...s, isCalculating: false }))
    },
    [getState, updateState, queryClient, resetScalePin, routeWaypoints],
  )

  const recalculateAll = useCallback(() => recalculate(), [recalculate])

  const recomputeForEngine = useCallback(
    async (engine: RoutingEngine) => {
      const { waypoints } = getState()
      if (waypoints.length >= 2) await routeWaypoints(waypoints)
      updateState(s => ({
        ...s,
        isCalculating: false,
        dirtyEngines: { ...s.dirtyEngines, [engine]: false },
      }))
    },
    [getState, updateState, routeWaypoints],
  )

  const setRoutingEngine = useCallback(
    async (engine: RoutingEngine) => {
      if (unavailable(engine, 'switch')) return
      const latest = getState()
      if (latest.routingEngine === engine) return

      // A saved route already has a line. Only reroute it for changed settings.
      if (latest.editingRouteId !== null && latest.segments.length > 0 && !latest.dirtyEngines[engine]) {
        updateState(s => ({ ...s, routingEngine: engine }))
        return
      }
      updateState(s => ({ ...beginRecalculation(s, 'clear'), routingEngine: engine }))
      await recomputeForEngine(engine)
    },
    [unavailable, getState, updateState, recomputeForEngine],
  )

  const setBrouterProfile = useCallback(
    async (profile: string) => {
      const s = getState()
      const active = s.routingEngine === 'brouter' && s.waypoints.length >= 2
      updateState(prev => ({
        ...(active ? beginRecalculation(prev, 'clear') : prev),
        brouterProfile: profile,
        dirtyEngines: { ...prev.dirtyEngines, brouter: true },
      }))
      if (active) await recomputeForEngine('brouter')
    },
    [getState, updateState, recomputeForEngine],
  )

  return {
    calculateSegment,
    routeWaypoints,
    recalculateAll,
    setProfileAndRecalculate: recalculate,
    setRoutingEngine,
    setBrouterProfile,
  }
}
