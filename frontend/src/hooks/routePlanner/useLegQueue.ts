import { routingValues } from '@/lib/routingProfiles'
import { useCallback, useEffect, useRef } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { computeInternalRoute, computeRoute, type Capabilities, type RouteWaypoint } from '@/api/routes'
import { CAPABILITIES_QUERY_KEY, type useCapabilities } from '@/hooks/useCapabilities'
import { featureMissing, isFeatureUnavailableError } from '@/lib/deploymentCapabilities'
import { useToast } from '@/lib/toast'
import { buildSegmentFromFeature } from './geometry'
import { loadElevations } from './legElevations'
import { legKey, withFailedLeg, withLoadedElevations, withRetriedLegs, withRoutedLeg, type PendingLeg } from './legWork'
import { routingFailureOf, type RoutingFailure } from './routingErrors'
import type { Planner, RoutePlannerState } from './state'
import { extractRouteStatsFromFeature, segmentKey } from './stats'

const MAX_REQUESTS = 2

function requestLeg(s: RoutePlannerState, from: RouteWaypoint, to: RouteWaypoint, signal: AbortSignal) {
  return s.routingEngine === 'brouter'
    ? computeRoute([from.latlng, to.latlng], s.brouterProfile, signal)
    : computeInternalRoute(
        from.latlng,
        to.latlng,
        routingValues(s.profileConfig),
        undefined,
        signal,
        ...(s.pathBans ? [true] : []),
      )
}

type Requests = Map<symbol, AbortController>

function cancelOutdated(running: Requests, { pendingLegs }: RoutePlannerState) {
  const pending = new Set(Object.values(pendingLegs).map(leg => leg.token))
  for (const [token, request] of running) {
    if (pending.has(token)) continue
    request.abort()
    running.delete(token)
  }
}

/** The legs whose work has not started yet: first the lines, then the elevations, each in travel order. */
function waitingLegs({ waypoints, pendingLegs }: RoutePlannerState, running: Requests) {
  const waiting = waypoints.slice(1).flatMap((to, i) => {
    const from = waypoints[i]
    const key = legKey(from, to)
    const leg = pendingLegs[key]
    return leg && !running.has(leg.token) ? [{ from, to, key, leg }] : []
  })
  return [...waiting.filter(({ leg }) => leg.work === 'route'), ...waiting.filter(({ leg }) => leg.work !== 'route')]
}

/**
 * Works through the pending legs of the current state in travel order: first
 * their lines, then the elevations of lines that came without. Requests for
 * legs that no longer wait for them are cancelled. An answer counts for every
 * state of the history that waits for it.
 */
export function useLegQueue(
  { state, revision, getState, patch, patchCurrent }: Planner,
  capabilities: ReturnType<typeof useCapabilities>,
) {
  const { addToast } = useToast()
  const queryClient = useQueryClient()
  const requests = useRef<Requests>(new Map())
  // Nothing is routed before it is known which routers exist, or that this cannot be found out.
  // Unlike isError, the counter keeps its value while the query is tried again.
  const routersKnown = capabilities.data !== undefined || capabilities.errorUpdateCount > 0

  const run = useCallback(() => {
    const running = requests.current
    const s = getState()
    cancelOutdated(running, s)
    const routers = queryClient.getQueryData<Capabilities>(CAPABILITIES_QUERY_KEY)
    const missing = s.routingEngine === 'badrouter' && featureMissing(routers, 'badrouter')

    const calculate = async (from: RouteWaypoint, to: RouteWaypoint, token: symbol, signal: AbortSignal) => {
      const fail = (failure: RoutingFailure) => patch(now => withFailedLeg(now, legKey(from, to), token, failure))
      try {
        const answer = await requestLeg(s, from, to, signal)
        const failure = routingFailureOf(answer)
        if (failure) {
          fail(failure)
        } else {
          const feature = answer.features[0]
          const segment = buildSegmentFromFeature(from, to, feature)
          patch(now =>
            withRoutedLeg(
              now,
              token,
              segment,
              extractRouteStatsFromFeature(feature),
              feature.properties?.ignored_path_bans_m,
            ),
          )
        }
      } catch (err) {
        // A cancelled request says nothing about the leg.
        if (signal.aborted) return
        fail({ status: isFeatureUnavailableError(err) ? 'unavailable' : 'error', pointIndices: [] })
      }
    }

    const elevate = async (key: string, token: symbol, signal: AbortSignal) => {
      const requested = s.segments.filter(segment => segmentKey(segment) === key)
      const loaded = await Promise.all(requested.map(segment => loadElevations(segment, addToast, signal)))
      // Nothing was loaded for a cancelled request, and a state to undo or redo may still wait for it.
      if (signal.aborted) return
      patch(now => withLoadedElevations(now, key, token, requested, loaded))
    }

    const start = async ({ token }: PendingLeg, work: (signal: AbortSignal) => Promise<void>) => {
      const request = new AbortController()
      running.set(token, request)
      await work(request.signal)
      if (request.signal.aborted) return
      running.delete(token)
      run()
    }

    for (const { from, to, key, leg } of waitingLegs(s, running)) {
      if (leg.work === 'route' && missing) {
        patch(now => withFailedLeg(now, key, leg.token, { status: 'unavailable', pointIndices: [] }))
      } else if (running.size < MAX_REQUESTS && (leg.work === 'elevation' || routersKnown)) {
        void start(leg, signal =>
          leg.work === 'elevation' ? elevate(key, leg.token, signal) : calculate(from, to, leg.token, signal),
        )
      }
    }
  }, [getState, patch, routersKnown, queryClient, addToast])

  useEffect(run, [run, state.pendingLegs, revision])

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
    patchCurrent(s => (s.editSession === editSession ? withRetriedLegs(s) : s))
  }, [getState, patchCurrent, refetch])

  return { retryFailedLegs }
}
