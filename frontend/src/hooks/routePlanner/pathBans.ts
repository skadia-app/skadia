import type { PlannedRoute, RouteSegment } from '@/api/routes'
import { isRecord } from '@/lib/isRecord'
import { isDrawn } from './geometry'
import { isGpxOriginal } from './routeAxis'
import { segmentKey } from './stats'
import type { RoutePlannerState } from './state'

// null means off. While on, only the routed legs have a measured length.
// Keep these private values with the route settings, outside the profile
// catalogue and the segments copied into shared snapshots.
export type PathBans = Record<string, number | undefined> | null

export function bikeProfile(profile: string | undefined) {
  return profile === 'mtb' || profile === 'road' || profile === 'gravel' || profile === 'trekking'
}

export function savedPathBans(route: PlannedRoute): PathBans {
  const values = route.enrichment?.routing_profile
  if (
    route.routing_engine !== 'badrouter' ||
    !bikeProfile(route.profile) ||
    !isRecord(values) ||
    values.profile !== route.profile ||
    values.ignore_path_bans !== true
  )
    return null
  const metres = values.ignored_path_bans_m
  return Object.fromEntries(
    route.segments.flatMap((leg, i) => {
      const m: unknown = Array.isArray(metres) ? metres[i] : undefined
      return typeof m === 'number' && Number.isFinite(m) && m >= 0 ? [[segmentKey(leg), m]] : []
    }),
  )
}

function legMetres(bans: NonNullable<PathBans>, leg: RouteSegment) {
  return isDrawn(leg) || isGpxOriginal(leg) ? 0 : bans[segmentKey(leg)]
}

export function pathBanSettings(s: RoutePlannerState, profile: string, raw: unknown) {
  const bans = s.pathBans
  if (!bans) return raw
  const metres = s.segments.map(leg => legMetres(bans, leg))
  return {
    ...(isRecord(raw) ? raw : {}),
    profile,
    ignore_path_bans: true,
    ignored_path_bans_m: metres.includes(undefined) ? undefined : metres,
  }
}

export function ignoredPathBansM({ pathBans, segments }: Pick<RoutePlannerState, 'pathBans' | 'segments'>) {
  if (!pathBans || !segments.length) return undefined
  let sum = 0
  for (const leg of segments) {
    const m = legMetres(pathBans, leg)
    if (m === undefined) return undefined
    sum += m
  }
  return sum
}
