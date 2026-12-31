import type { RouteClosure, RouteClosures } from '@/api/geoNotices'
import { cumulativeDistancesM } from '@/lib/geoUtils'
import { closurePhase } from '@/lib/trailClosures'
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
  const measured = new Map<number, RouteLine>()
  const chartDistance = (line: number, metres: number) => {
    const { coords, distancesM } = parts[line]
    if (!measured.has(line)) {
      measured.set(line, { coords: distancesM.map(distM => [distM, 0]), distancesM: cumulativeDistancesM(coords) })
    }
    return positionAtDistance(measured.get(line)!, metres)[0]
  }
  return closures.flatMap(closure => {
    const phase = closurePhase(closure, now)
    const stretches = closure.stretches.flatMap(({ line, from_m, to_m, path }) =>
      parts[line] ? [{ fromM: chartDistance(line, from_m), toM: chartDistance(line, to_m), path }] : [],
    )
    return phase && stretches.length > 0 ? [{ closure, soon: phase === 'soon', stretches }] : []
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
