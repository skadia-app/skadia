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

export function panelPadding(
  map: MapLibreMap,
  panel: HTMLElement,
  preview: HTMLElement | null,
  narrow: boolean,
): PaddingOptions {
  const canvas = map.getCanvas().getBoundingClientRect()
  const box = panel.getBoundingClientRect()
  const card = preview && !preview.hidden ? preview.getBoundingClientRect() : null
  const occupied = card?.width && card.height ? card : box
  const leftEdge = Math.min(box.left, occupied.left)
  const topEdge = Math.min(box.top, occupied.top)
  const gap = Math.min(24, canvas.width / 10, canvas.height / 10)
  return {
    left: gap,
    top: gap,
    right: narrow ? gap : Math.min(canvas.width - 2 * gap, Math.max(gap, canvas.right - leftEdge + gap)),
    bottom: narrow ? Math.min(canvas.height - 2 * gap, Math.max(gap, canvas.bottom - topEdge + gap)) : gap,
  }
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
