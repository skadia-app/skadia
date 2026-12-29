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

// An empty set still protects the last temporary position until a new
// interaction starts. Delayed fits, style restoration and resize do not count.
const temporary = new WeakMap<MapLibreMap, Set<symbol>>()

/** Acquire before fitting a temporary overlay. Release only when it is removed. */
export function holdCamera(map: MapLibreMap): () => void {
  const holds = temporary.get(map) ?? new Set<symbol>()
  const key = Symbol()
  holds.add(key)
  temporary.set(map, holds)
  return () => {
    holds.delete(key)
  }
}

/** Filter the preference writer only. Geographic data still follows every move. */
export function onPersistentCameraMoved(map: MapLibreMap, moved: (camera: Camera) => void): () => void {
  const start = (event: { originalEvent?: Event }) => {
    if (temporary.get(map)?.size !== 0 || !event?.originalEvent || event.originalEvent.type === 'resize') return
    temporary.delete(map)
  }
  map.on('movestart', start)
  const stop = onCameraMoved(map, camera => {
    if (!temporary.has(map)) moved(camera)
  })
  return () => {
    map.off('movestart', start)
    stop()
  }
}
