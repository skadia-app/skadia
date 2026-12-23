import type { Map as MapLibreMap } from 'maplibre-gl'

export interface Camera {
  lng: number
  lat: number
  zoom: number
}

const cameraOf = (map: MapLibreMap): Camera => {
  const { lng, lat } = map.getCenter()
  return { lng, lat, zoom: map.getZoom() }
}

/**
 * Calls `moved` each time the map has come to rest in another place. Changes of
 * its size or style also emit moveend, but leave the camera where it is.
 * Returns the function that ends this.
 */
export function onCameraMoved(map: MapLibreMap, moved: (camera: Camera) => void): () => void {
  let last = cameraOf(map)
  const check = () => {
    const now = cameraOf(map)
    if (now.lng === last.lng && now.lat === last.lat && now.zoom === last.zoom) return
    last = now
    moved(now)
  }
  map.on('moveend', check)
  map.on('zoomend', check)
  return () => {
    map.off('moveend', check)
    map.off('zoomend', check)
  }
}
