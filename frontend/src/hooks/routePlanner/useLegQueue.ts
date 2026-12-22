import { useCallback, useEffect, useRef } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import {
  computeInternalRoute,
  computeRoute,
  type Capabilities,
  type RouteSegment,
  type RouteWaypoint,
} from '@/api/routes'
import { CAPABILITIES_QUERY_KEY, type useCapabilities } from '@/hooks/useCapabilities'
import { featureAvailable, isFeatureUnavailableError } from '@/lib/deploymentCapabilities'
import { buildSegmentFromFeature } from './geometry'
import { legKey, withFailedLeg, withRetriedLegs, withRoutedLeg } from './legWork'
import { routingFailureOf, type RoutingFailure } from './routingErrors'
import type { RoutePlannerState, usePlannerState } from './state'
import { extractRouteStatsFromFeature } from './stats'

const MAX_REQUESTS = 2

function requestLeg(s: RoutePlannerState, from: RouteWaypoint, to: RouteWaypoint, signal: AbortSignal) {
  return s.routingEngine === 'brouter'
    ? computeRoute([from.latlng, to.latlng], s.brouterProfile, signal)
    : computeInternalRoute(from.latlng, to.latlng, s.profileConfig, undefined, signal)
}

/**
 * Calculates the pending legs of the current state in travel order. Requests
 * for legs that no longer wait for them are cancelled.
 */
export function useLegQueue(
  { state, getState, updateState }: ReturnType<typeof usePlannerState>,
  capabilities: ReturnType<typeof useCapabilities>,
  scheduleFill: (segment: RouteSegment) => void,
) {
  const queryClient = useQueryClient()
  const requests = useRef(new Map<symbol, AbortController>())
  // Nothing is routed before it is known which routers exist, or that this cannot be found out.
  // Unlike isError, the counter keeps its value while the query is tried again.
  const routersKnown = capabilities.data !== undefined || capabilities.errorUpdateCount > 0

  const run = useCallback(() => {
    const running = requests.current
    const pending = new Set(Object.values(getState().pendingLegs).map(leg => leg.token))
    for (const [token, request] of running) {
      if (pending.has(token)) continue
      request.abort()
      running.delete(token)
    }
    if (!routersKnown) return

    const s = getState()
    const routers = queryClient.getQueryData<Capabilities>(CAPABILITIES_QUERY_KEY)
    const missing = s.routingEngine === 'badrouter' && routers !== undefined && !featureAvailable(routers, 'badrouter')

    const calculate = async (from: RouteWaypoint, to: RouteWaypoint, token: symbol) => {
      const request = new AbortController()
      running.set(token, request)
      const fail = (failure: RoutingFailure) => updateState(now => withFailedLeg(now, legKey(from, to), token, failure))
      try {
        const answer = await requestLeg(s, from, to, request.signal)
        const failure = routingFailureOf(answer)
        if (failure) {
          fail(failure)
        } else {
          const feature = answer.features[0]
          const segment = buildSegmentFromFeature(from, to, feature)
          updateState(now => withRoutedLeg(now, token, segment, extractRouteStatsFromFeature(feature)))
          if (segment.mode === 'offroad') scheduleFill(segment)
        }
      } catch (err) {
        // A cancelled request says nothing about the leg.
        if (request.signal.aborted) return
        fail({ status: isFeatureUnavailableError(err) ? 'unavailable' : 'error', pointIndices: [] })
      }
      if (request.signal.aborted) return
      running.delete(token)
      run()
    }

    for (let i = 1; i < s.waypoints.length; i++) {
      const [from, to] = [s.waypoints[i - 1], s.waypoints[i]]
      const leg = s.pendingLegs[legKey(from, to)]
      if (!leg || running.has(leg.token)) continue
      if (missing) {
        updateState(now => withFailedLeg(now, legKey(from, to), leg.token, { status: 'unavailable', pointIndices: [] }))
      } else if (running.size < MAX_REQUESTS) {
        void calculate(from, to, leg.token)
      }
    }
  }, [getState, updateState, routersKnown, queryClient, scheduleFill])

  useEffect(run, [run, state.pendingLegs])

  useEffect(() => {
    const running = requests.current
    return () => {
      for (const request of running.values()) request.abort()
      running.clear()
    }
  }, [])

  const { refetch } = capabilities
  const retryFailedLegs = useCallback(async () => {
    const { failedLegs, editSession } = getState()
    // The server may have the router by now.
    if (Object.values(failedLegs).some(failure => failure.status === 'unavailable')) await refetch()
    updateState(s => (s.editSession === editSession ? withRetriedLegs(s) : s))
  }, [getState, updateState, refetch])

  return { retryFailedLegs }
}
