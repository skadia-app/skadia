import { useEffect, useMemo, useRef, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { ApiError } from '@/api/client'
import { findRouteClosures, type GeoNoticeStatus, type RouteClosures } from '@/api/geoNotices'
import { closuresOnRoute, type ClosureOnRoute } from './routePlanner/routeClosures'
import type { RouteLine } from './routePlanner/routeLine'
import type { RouteUse } from './routePlanner/state'
import { useGeoNoticeStatus, useServerTime } from './useGeoNoticeStatus'
import { useSystemLayerVisibility } from './useSystemLayerVisibility'

/** Several changes in a row are checked once. */
const SETTLE_MS = 400

/** What is checked. */
interface Check {
  id: number
  editSession: symbol
  parts: RouteLine[]
  use: RouteUse
}
let lastCheck = 0

interface CheckResult extends RouteClosures {
  check: Check
  clockOffset: number
}

function sameLines(a: RouteLine[], b: RouteLine[]): boolean {
  return (
    a === b ||
    (a.length === b.length &&
      a.every(
        ({ coords }, i) =>
          coords.length === b[i].coords.length &&
          coords.every(([lng, lat], k) => lng === b[i].coords[k][0] && lat === b[i].coords[k][1]),
      ))
  )
}

const sameUse = (a: RouteUse, b: RouteUse) =>
  a.routing_engine === b.routing_engine && a.profile === b.profile && a.sport_type === b.sport_type

// A tenth of a metre is enough, and routes can have many points.
const short = (degrees: number) => Math.round(degrees * 1e6) / 1e6

export interface RouteClosuresState {
  /** In the order of the route. */
  closures: ClosureOnRoute[]
  /** The notices are old, or null. */
  staleSince: string | null
  /** No notices were ever loaded. */
  neverLoaded: boolean
  /** The route could not be checked. */
  failed: boolean
  /** Checks again after a failure, or null when that would not help. */
  retry: (() => void) | null
  /** A newer result is on its way. */
  checking: boolean
  /** A result for this route is there. */
  checked: boolean
}

/** How current the notices are, from the oldest source. */
function freshnessOf({ sources }: GeoNoticeStatus): Pick<RouteClosures, 'last_success' | 'stale'> {
  const times = sources.map(({ last_success }) => last_success)
  const last_success = times.reduce(
    (a, b) => (a && b ? (Date.parse(a) < Date.parse(b) ? a : b) : null),
    times[0] ?? null,
  )
  return { last_success, stale: sources.some(({ stale }) => stale) }
}

const NOTHING: RouteClosuresState = {
  closures: [],
  staleSince: null,
  neverLoaded: false,
  failed: false,
  retry: null,
  checking: false,
  checked: false,
}

/**
 * The closed trails on the planned route. Checks each line once the planner has
 * calculated it, and again when newer notices were loaded. The last result of
 * the same route stays until then.
 */
export function useRouteClosures({
  parts,
  use,
  editSession,
  isCalculating,
}: {
  parts: RouteLine[]
  use: RouteUse
  editSession: symbol
  isCalculating: boolean
}): RouteClosuresState {
  const { visibility, isLoading } = useSystemLayerVisibility()
  const active = !isLoading && visibility('trail_closures').enabled && parts.length > 0

  const [check, setCheck] = useState<Check | null>(null)
  const current = useMemo(
    () => check?.editSession === editSession && sameUse(check.use, use) && sameLines(check.parts, parts),
    [check, editSession, use.routing_engine, use.profile, use.sport_type, parts],
  )
  const latest = useRef({ parts, use, editSession })
  latest.current = { parts, use, editSession }
  useEffect(() => {
    if (!active) setCheck(null)
    if (!active || current || isCalculating) return
    const timer = setTimeout(() => setCheck({ id: ++lastCheck, ...latest.current }), SETTLE_MS)
    return () => clearTimeout(timer)
  }, [active, current, isCalculating, parts, use.routing_engine, use.profile, use.sport_type, editSession])

  const failedCheck = useRef(0)
  const { data, isError, error, isFetching, isPlaceholderData, dataUpdatedAt, errorUpdatedAt, refetch } = useQuery({
    queryKey: ['geo-notices', 'route-closures', check?.id],
    queryFn: async ({ signal }): Promise<CheckResult> => {
      const lines = check!.parts.map(({ coords }) =>
        coords.map(([lng, lat]): [number, number] => [short(lng), short(lat)]),
      )
      const result = await findRouteClosures({ lines, ...check!.use }, signal)
      return { ...result, check: check!, clockOffset: Date.parse(result.server_time) - Date.now() }
    },
    enabled: active && check !== null,
    placeholderData: (previous: CheckResult | undefined) =>
      previous && previous.check.editSession === check?.editSession && previous.check.id > failedCheck.current
        ? previous
        : undefined,
    staleTime: Infinity,
    gcTime: 0,
    retry: false,
    // Without a connection the check fails, and runs again when there is one.
    networkMode: 'always',
    refetchOnReconnect: query => query.state.status === 'error',
  })

  // What was found before a failed check does not come back.
  if (isError && check) failedCheck.current = check.id

  // Newer notices: once for each state, also if that check fails.
  const { data: status, dataUpdatedAt: statusUpdatedAt } = useGeoNoticeStatus(active)
  const tileState = status?.tile_state
  const askedFor = useRef('')
  useEffect(() => {
    if (!active || !check || tileState === undefined || isFetching || isPlaceholderData) return
    const asked = `${check.id} ${tileState}`
    const known = isError ? undefined : data?.tile_state
    if (known === tileState || askedFor.current === asked) return
    if (statusUpdatedAt <= Math.max(dataUpdatedAt, errorUpdatedAt)) return
    askedFor.current = asked
    void refetch()
  }, [
    active,
    check,
    tileState,
    isFetching,
    isPlaceholderData,
    isError,
    data,
    statusUpdatedAt,
    dataUpdatedAt,
    errorUpdatedAt,
    refetch,
  ])

  const result = active && !isError && data?.check.editSession === editSession ? data : undefined
  const now = useServerTime(result?.clockOffset ?? 0)
  const closures = useMemo(() => {
    if (!result) return []
    // Elevations that came later move the distances of the chart, but not the line.
    return closuresOnRoute(result, sameLines(result.check.parts, parts) ? parts : result.check.parts, now)
  }, [result, parts, now])

  return useMemo(() => {
    if (!active) return NOTHING
    const freshness = result && (status && statusUpdatedAt > dataUpdatedAt ? freshnessOf(status) : result)
    const failed = isError && check?.editSession === editSession
    // The server refuses such a route each time.
    const refused = error instanceof ApiError && (error.status === 400 || error.status === 413)
    return {
      closures,
      staleSince: freshness?.stale ? freshness.last_success : null,
      neverLoaded: freshness?.last_success === null,
      failed,
      retry: failed && !refused ? () => void refetch() : null,
      checking: !current || isFetching,
      checked: result !== undefined,
    }
  }, [
    active,
    isError,
    error,
    check,
    editSession,
    closures,
    result,
    status,
    statusUpdatedAt,
    dataUpdatedAt,
    current,
    isFetching,
    refetch,
  ])
}
