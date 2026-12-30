import type { MapSearchDetail } from '@/api/mapSearch'
import { drawingLine, lngNear } from '@/lib/catmull-rom'
import { drawingBounds, pickMaxZoomForBounds } from '@/lib/geoUtils'
import type { MapArea } from '@/lib/mapLayerArea'
import type { Map as MapLibreMap, PaddingOptions } from '@/lib/maplibre'
import { searchTrackLayers, watchToolLayers } from '../../mapLayerOrder'
import { fitSearchBounds } from '../projection'

const [halo, source] = searchTrackLayers

// Keep every break introduced by the server, even on a trip across the date line.
export function resultTrack(detail: MapSearchDetail) {
  const segments = detail.lines.flatMap(({ geometry }) =>
    geometry.type === 'LineString' ? [geometry.coordinates] : geometry.coordinates,
  )
  const origin = segments[0]?.[0]?.[0]
  const coordinates = segments.map(segment => drawingLine(segment, origin))
  const bounds = drawingBounds(coordinates.flat())
  if (!bounds) throw new Error('Empty map search track')
  const geometry: GeoJSON.MultiLineString = { type: 'MultiLineString', coordinates }
  return { geometry, bounds, incomplete: detail.incomplete }
}

export function highlightTrack(map: MapLibreMap, geometry: GeoJSON.MultiLineString, color: string) {
  map.addSource(source, {
    type: 'geojson',
    data: { type: 'Feature', properties: {}, geometry },
    tolerance: 0,
    maxzoom: 19,
  })
  for (const id of searchTrackLayers) {
    map.addLayer({
      id,
      source,
      type: 'line',
      layout: { 'line-join': 'round' },
      paint: {
        'line-width': id === halo ? 8 : 4,
        'line-color': id === halo ? '#ffffff' : color,
      },
    })
  }
  const stop = watchToolLayers(map)
  return () => {
    stop()
    for (const id of searchTrackLayers) if (map.getLayer(id)) map.removeLayer(id)
    if (map.getSource(source)) map.removeSource(source)
  }
}

// Navigation controls belong to the map, while the layer and view pickers
// are siblings of the search panel. Read their current, visible footprint.
function controlInsets(canvas: HTMLElement, panel: HTMLElement, bounds: DOMRect) {
  const navigation = canvas.closest('.maplibregl-map')?.querySelector('.maplibregl-ctrl-top-left')
  const left = navigation ? Math.max(0, navigation.getBoundingClientRect().right - bounds.left) : 0
  let bottom = 0
  const pickers = panel.parentElement?.querySelectorAll<HTMLElement>('[data-tour-search="true"] > *')
  for (const picker of pickers ?? []) {
    const rect = picker.getBoundingClientRect()
    if (!rect.height || rect.top < bounds.top + bounds.height / 2 || getComputedStyle(picker).visibility === 'hidden')
      continue
    bottom = Math.max(bottom, bounds.bottom - rect.top)
  }
  return { left, bottom }
}

// Leave a positive camera viewport even when a temporary preview and a
// sheet together cover almost all of the map.
function axisPadding(size: number, start: number, end: number, margin: number) {
  const gap = Math.min(margin, size / 10)
  const before = Math.min(size / 3, start + gap)
  return [before, Math.min(size - before - gap, Math.max(0, end) + gap)]
}

export function panelPadding(
  map: MapLibreMap,
  panel: HTMLElement,
  preview: HTMLElement | null,
  bottomSheet: boolean,
  passages = false,
): PaddingOptions {
  const canvas = map.getCanvas()
  const bounds = canvas.getBoundingClientRect()
  const box = panel.getBoundingClientRect()
  const card = preview && !preview.hidden ? preview.getBoundingClientRect() : null
  const occupied = card?.width && card.height ? card : box
  const controls = controlInsets(canvas, panel, bounds)
  const coveredRight = bottomSheet ? 0 : bounds.right - Math.min(box.left, occupied.left)
  const coveredBottom = bottomSheet ? bounds.bottom - Math.min(box.top, occupied.top) : controls.bottom
  // A passage also has labels above its points. Allow for the small offset
  // between the measured crossing and the corresponding control center.
  const [left, right] = axisPadding(bounds.width, controls.left, coveredRight, passages ? 48 : 24)
  const [top, bottom] = axisPadding(bounds.height, 0, coveredBottom, passages ? 36 : 24)
  return { left, top, right, bottom }
}

export type ZoomToResult = (bounds: MapArea, padding: PaddingOptions) => void

export function zoomToResult(map: MapLibreMap, bounds: MapArea, padding: PaddingOptions, zoom?: ZoomToResult) {
  const [west, south, east, north] = bounds
  const center = (west + east) / 2
  const shift = lngNear(center, map.getCenter().lng) - center
  const nearby: MapArea = [west + shift, south, east + shift, north]
  if (zoom) zoom(nearby, padding)
  else fitSearchBounds(map, nearby, padding, pickMaxZoomForBounds(south, west, north, east))
}
