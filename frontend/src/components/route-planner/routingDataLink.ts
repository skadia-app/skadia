// Link from the route planner's "no routing data" notice to the Daten tab:
// opens the add dialog on a rectangle around the points without data, with
// the routing feature of the router that found no data.
import type { GeoBBox, GeoFeature } from '@/api/geodata'
import type { RoutingEngine } from '@/hooks/useRoutePlanner'
import { GEODATA_ADMIN_PATH } from '@/components/geodata/AvailableRegions'
import { bboxAreaSqDeg, clampBBox } from '@/components/geodata/BBoxPicker'

/** Feature of an area that gives a router its routing data. */
export const ROUTING_ENGINE_FEATURE: Readonly<Record<RoutingEngine, GeoFeature>> = {
  badrouter: 'routing_badrouter',
  brouter: 'routing_brouter',
}

/** Margin in degrees around the points without routing data. */
export const ROUTING_DATA_MARGIN_DEG = 0.2

/** Decimals of the rectangle's coordinates (as drawn on the map, about 100 m). */
const DECIMALS = 3

// Float noise (47.1 − 0.2 = 46.9000…01) must not move a coordinate by a step.
const scaled = (n: number) => Math.round(n * 10 ** DECIMALS * 1e6) / 1e6
const floorTo = (n: number) => Math.floor(scaled(n)) / 10 ** DECIMALS
const ceilTo = (n: number) => Math.ceil(scaled(n)) / 10 ** DECIMALS

/** Rectangle of one point ([lat, lng]) plus the margin, rounded outward. */
function pointBox([lat, lng]: readonly [number, number]): GeoBBox {
  return {
    min_lon: floorTo(lng - ROUTING_DATA_MARGIN_DEG),
    min_lat: floorTo(lat - ROUTING_DATA_MARGIN_DEG),
    max_lon: ceilTo(lng + ROUTING_DATA_MARGIN_DEG),
    max_lat: ceilTo(lat + ROUTING_DATA_MARGIN_DEG),
  }
}

/**
 * Rectangle for the points without routing data ([lat, lng], in request
 * order), each with the margin, rounded outward and cut to the coordinate
 * range. It always holds the first point that lies in the range; every
 * further point is added only while the rectangle stays within `maxSqDeg`
 * (points far apart, e.g. across ±180°, are left out instead of shrinking
 * the rectangle to somewhere between them). With `maxSqDeg` 0 only the first
 * point counts. Null when no point lies in the range.
 */
export function routingDataBBox(
  points: readonly (readonly [number, number])[],
  maxSqDeg: number = Number.POSITIVE_INFINITY,
): GeoBBox | null {
  let box: GeoBBox | null = null
  for (const p of points) {
    if (!Number.isFinite(p[0]) || !Number.isFinite(p[1])) continue
    const own = pointBox(p)
    const candidate = box
      ? {
          min_lon: Math.min(box.min_lon, own.min_lon),
          min_lat: Math.min(box.min_lat, own.min_lat),
          max_lon: Math.max(box.max_lon, own.max_lon),
          max_lat: Math.max(box.max_lat, own.max_lat),
        }
      : own
    // Only the coordinate range is applied here.
    const cut = clampBBox(candidate, Number.POSITIVE_INFINITY)
    if (!cut) continue
    if (box === null) {
      // The first point counts even if its own rectangle is over the limit:
      // the Daten tab shrinks it around its centre, which is the point.
      box = cut
    } else if (bboxAreaSqDeg(cut) <= maxSqDeg) {
      box = cut
    }
  }
  return box
}

/**
 * Address of the Daten tab that opens the add dialog on the rectangle for
 * `points` (see `routingDataBBox`), with the routing feature of `engine` selected (parameters
 * `add=bbox&bbox=w,s,e,n&features=<feature>`, read by the Daten tab). Null
 * when no rectangle results.
 */
export function routingDataAdminLink(
  points: readonly (readonly [number, number])[],
  engine: RoutingEngine,
  maxSqDeg?: number,
): string | null {
  const b = routingDataBBox(points, maxSqDeg)
  if (!b) return null
  const bbox = [b.min_lon, b.min_lat, b.max_lon, b.max_lat].join(',')
  return `${GEODATA_ADMIN_PATH}&add=bbox&bbox=${bbox}&features=${ROUTING_ENGINE_FEATURE[engine]}`
}
