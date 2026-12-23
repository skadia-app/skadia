import { haversineM } from '@/lib/geoUtils'
import type * as maplibregl from '@/lib/maplibre'

type LatLng = { lat: number; lng: number }

/** A click further away than both does not mean the track. */
const MAX_CLICK_DISTANCE_M = 200
const MAX_CLICK_DISTANCE_PX = 22

/** The index of the track point closest to a click, or null if the click does not mean the track. */
export function clickedTrackPoint(
  map: maplibregl.Map,
  points: readonly LatLng[],
  { lngLat, point }: Pick<maplibregl.MapMouseEvent, 'lngLat' | 'point'>,
): number | null {
  let closest = -1
  let closestM = Infinity
  points.forEach(({ lat, lng }, index) => {
    const distanceM = haversineM(lat, lng, lngLat.lat, lngLat.lng)
    if (distanceM < closestM) {
      closest = index
      closestM = distanceM
    }
  })
  if (closest < 0) return null
  const { lng, lat } = points[closest]
  // On a map that shows a long ride, a finger covers more than the distance in meters.
  const near = closestM <= MAX_CLICK_DISTANCE_M || map.project([lng, lat]).dist(point) <= MAX_CLICK_DISTANCE_PX
  return near ? closest : null
}
