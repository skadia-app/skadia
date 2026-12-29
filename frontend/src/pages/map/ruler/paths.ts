import { computeInternalRoute, computeRoute, type RouteWaypoint } from '@/api/routes'
import { buildSegmentFromFeature } from '@/hooks/routePlanner/geometry'
import { routingFailureOf } from '@/hooks/routePlanner/routingErrors'
import { isFeatureUnavailableError } from '@/lib/deploymentCapabilities'
import { distance, samePoint, validateLine } from './geometry'
import type { Leg, LegError, Point, WayProfile } from './types'

/** Distances on the actual line, including bends between terrain samples. */
export function pathDistances(path: Point[]): number[] {
  const distances = path.length ? [0] : []
  for (let i = 1; i < path.length; i++) distances.push(distances[i - 1] + distance(path[i - 1], path[i]))
  return distances
}

export function gap(from: Point, to: Point, error?: LegError): Leg {
  return { path: [from, to], length: 0, approaches: [], ...(error ? { error } : { pending: true }) }
}

function distinct(points: Point[]) {
  return points.filter((p, i) => i === 0 || !samePoint(p, points[i - 1]))
}

function point([lng, lat]: GeoJSON.Position): Point {
  return { lng, lat }
}

/** Walk from a measured point towards the network. The router may include
 * the approach in the line, supply it separately, or omit it altogether. */
function approach(start: Point, network: Point[], supplied: Point[]): Point[] {
  if (samePoint(start, network[0])) {
    const end = supplied.at(-1)
    const index = end ? network.findIndex(p => samePoint(p, end)) : -1
    return network.slice(0, index + 1)
  }
  return distinct([start, ...supplied, network[0]])
}

function routedLeg(
  from: Point,
  to: Point,
  start: RouteWaypoint,
  end: RouteWaypoint,
  answer: GeoJSON.FeatureCollection,
): Leg {
  const failure = routingFailureOf(answer)
  if (failure) return gap(from, to, failure.status)
  const segment = buildSegmentFromFeature(start, end, answer.features[0])
  if (segment.mode === 'offroad') return gap(from, to, 'fallback')
  const network = distinct(segment.geometry!.coordinates.map(point))
  if (network.length < 2) return gap(from, to, 'error')
  const before = approach(from, network, (segment.approach_from ?? []).map(point))
  const after = approach(to, network.slice().reverse(), (segment.approach_to ?? []).map(point).reverse()).reverse()
  const path = [
    ...(samePoint(from, network[0]) ? [] : before.slice(0, -1)),
    ...network,
    ...(samePoint(to, network.at(-1)!) ? [] : after.slice(1)),
  ]
  if (validateLine(path, false)) return gap(from, to, 'outside')
  return { path, length: pathDistances(path).at(-1)!, approaches: [before, after].filter(line => line.length > 1) }
}

export async function routeLeg(from: Point, to: Point, profile: WayProfile, signal: AbortSignal): Promise<Leg> {
  const start: RouteWaypoint = { id: 'start', type: 'start', latlng: [from.lat, from.lng] }
  const end: RouteWaypoint = { id: 'end', type: 'end', latlng: [to.lat, to.lng] }
  try {
    const answer =
      profile.engine === 'brouter'
        ? await computeRoute([start.latlng, end.latlng], profile.name, signal)
        : await computeInternalRoute(start.latlng, end.latlng, profile.config, undefined, signal)
    signal.throwIfAborted()
    return routedLeg(from, to, start, end, answer)
  } catch (error) {
    return gap(from, to, isFeatureUnavailableError(error) ? 'unavailable' : 'error')
  }
}
