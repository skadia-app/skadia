// Link from the route planner's "no routing data" notice to the Daten tab:
// opens the add dialog on a rectangle around the points without data, with
// the routing feature of the router that found no data.
import type { GeoBBox, GeoFeature } from '@/api/geodata'
import type { RoutingEngine } from '@/hooks/useRoutePlanner'
import { GEODATA_ADMIN_PATH } from '@/components/geodata/AvailableRegions'
import { clampBBox } from '@/components/geodata/BBoxPicker'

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

/**
 * Rectangle around `points` ([lat, lng]) plus the margin, rounded outward and
 * cut to the coordinate range. The area limit of the server is applied by the
 * Daten tab, which shrinks a larger rectangle and says so. Null when there
 * are no points or nothing of the rectangle lies in the range.
 */
export function routingDataBBox(points: readonly (readonly [number, number])[]): GeoBBox | null {
  const valid = points.filter(([lat, lng]) => Number.isFinite(lat) && Number.isFinite(lng))
  if (valid.length === 0) return null
  const lats = valid.map(([lat]) => lat)
  const lngs = valid.map(([, lng]) => lng)
  return clampBBox(
    {
      min_lon: floorTo(Math.min(...lngs) - ROUTING_DATA_MARGIN_DEG),
      min_lat: floorTo(Math.min(...lats) - ROUTING_DATA_MARGIN_DEG),
      max_lon: ceilTo(Math.max(...lngs) + ROUTING_DATA_MARGIN_DEG),
      max_lat: ceilTo(Math.max(...lats) + ROUTING_DATA_MARGIN_DEG),
    },
    // No area limit here: only the coordinate range is applied.
    Number.POSITIVE_INFINITY,
  )
}

/**
 * Address of the Daten tab that opens the add dialog on the rectangle around
 * `points`, with the routing feature of `engine` selected (parameters
 * `add=bbox&bbox=w,s,e,n&features=<feature>`, read by the Daten tab). Null
 * when no rectangle results.
 */
export function routingDataAdminLink(
  points: readonly (readonly [number, number])[],
  engine: RoutingEngine,
): string | null {
  const b = routingDataBBox(points)
  if (!b) return null
  const bbox = [b.min_lon, b.min_lat, b.max_lon, b.max_lat].join(',')
  return `${GEODATA_ADMIN_PATH}&add=bbox&bbox=${bbox}&features=${ROUTING_ENGINE_FEATURE[engine]}`
}
