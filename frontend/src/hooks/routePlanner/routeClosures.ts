import type { RouteClosure, RouteClosures } from '@/api/geoNotices'
import { cumulativeDistancesM } from '@/lib/geoUtils'
import { closurePhase } from '@/lib/trailClosures'
import { locateDistance } from './routeAxis'
import { positionAtDistance, type RouteLine } from './routeLine'

/** A part of the route on a closure, by the distance of the elevation chart. */
export interface ClosedStretch {
  fromM: number
  toM: number
  path: GeoJSON.Position[]
}

export interface ClosureOnRoute {
  closure: RouteClosure
  /** It starts within the next days. */
  soon: boolean
  stretches: ClosedStretch[]
}

/**
 * The closures that apply now or soon. The server measures along the lines it
 * got; `parts` are the same lines with the distances of the elevation chart.
 */
export function closuresOnRoute({ closures }: RouteClosures, parts: RouteLine[], now: number): ClosureOnRoute[] {
  const measured = new Map<number, number[]>()
  const chartDistance = (line: number, metres: number) => {
    const { coords, distancesM } = parts[line]
    let measuredDistances = measured.get(line)
    if (!measuredDistances) {
      measuredDistances = cumulativeDistancesM(coords)
      measured.set(line, measuredDistances)
    }
    const { index, t } = locateDistance(measuredDistances, metres)
    const from = distancesM[index]
    return t === 0 ? from : from + (distancesM[index + 1] - from) * t
  }
  return closures.flatMap(closure => {
    const phase = closurePhase(closure, now)
    if (!phase) return []
    const stretches = closure.stretches.flatMap(({ line, from_m, to_m, path }) =>
      parts[line] ? [{ fromM: chartDistance(line, from_m), toM: chartDistance(line, to_m), path }] : [],
    )
    return stretches.length > 0 ? [{ closure, soon: phase === 'soon', stretches }] : []
  })
}

/** The closed stretches as lines, and a point in the middle of each for its symbol. */
export function closureMarks(closures: readonly ClosureOnRoute[]): GeoJSON.FeatureCollection {
  return {
    type: 'FeatureCollection',
    features: closures.flatMap(({ soon, stretches }) =>
      stretches.flatMap(({ path }): GeoJSON.Feature[] => {
        const middle: GeoJSON.Feature = {
          type: 'Feature',
          properties: { soon },
          geometry: { type: 'Point', coordinates: middleOf(path) },
        }
        if (path.length < 2) return [middle]
        return [{ type: 'Feature', properties: { soon }, geometry: { type: 'LineString', coordinates: path } }, middle]
      }),
    ),
  }
}

function middleOf(path: GeoJSON.Position[]): GeoJSON.Position {
  const distancesM = cumulativeDistancesM(path)
  return positionAtDistance({ coords: path, distancesM }, distancesM.at(-1)! / 2)
}
