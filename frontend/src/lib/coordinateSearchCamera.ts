import { type FlyToOptions, type Map as MapLibreMap, MercatorCoordinate } from 'maplibre-gl'
import type { MapCoordinates } from '@/lib/mapCoordinates'

const WORLD_SIZE_AT_ZOOM_ZERO = 512
const COORDINATE_SEARCH_ZOOM = 17

export function coordinateSearchCamera(
  map: Pick<MapLibreMap, 'getContainer' | 'getMaxZoom' | 'getPadding' | 'getZoom'>,
  { lat, lng }: MapCoordinates,
): FlyToOptions {
  const center: [number, number] = [lng, lat]
  const { y } = MercatorCoordinate.fromLngLat(center)
  const distanceToEdge = Math.min(y, 1 - y) * WORLD_SIZE_AT_ZOOM_ZERO
  const { top = 0, bottom = 0 } = map.getPadding()
  const halfHeight = Math.max(0, map.getContainer().clientHeight - top - bottom) / 2
  // The camera is clamped if half the viewport would extend past the world edge.
  const edgeZoom = Math.log2(halfHeight / distanceToEdge)
  const maxZoom = map.getMaxZoom()
  const zoom = Math.min(maxZoom, Math.max(COORDINATE_SEARCH_ZOOM, map.getZoom(), edgeZoom))

  if (edgeZoom > maxZoom) {
    // A flat, north-up view keeps the exact point visible as the map clamps the camera.
    return { center, zoom, pitch: 0, bearing: 0, roll: 0 }
  }
  return { center, zoom }
}
