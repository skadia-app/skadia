import type { Map as LibreMap } from '@/lib/maplibre'

// useMetricColoring replaces the initial geometry and paint once the scale is ready.
export function ensureActivityTrackLayer(
  map: LibreMap,
  sportColor: string,
  data: GeoJSON.FeatureCollection = { type: 'FeatureCollection', features: [] },
) {
  if (!map.getSource('track')) {
    map.addSource('track', { type: 'geojson', data })
  }
  if (!map.getLayer('track-line')) {
    map.addLayer({
      id: 'track-line',
      type: 'line',
      source: 'track',
      layout: { 'line-join': 'round', 'line-cap': 'round' },
      paint: { 'line-color': sportColor, 'line-width': 3, 'line-opacity': 0.85 },
    })
  }
}
