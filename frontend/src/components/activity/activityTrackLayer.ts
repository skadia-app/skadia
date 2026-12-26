import type { GeoJSONSource, Map as LibreMap } from '@/lib/maplibre'

// Simplification thins out the points of a long line, but drops a line as a
// whole once it is shorter than the tolerance. A colored track consists of up to
// thousands of two-point lines, so at overview zoom long stretches would vanish.
// Those are drawn exactly. A long GPS line needs simplification: drawn exactly, tens
// of thousands of points are slow, look thicker and exceed the vertex limit.
const SIMPLIFY_FROM_POINTS = 32
const SIMPLIFY_TOLERANCE_PX = 0.375 // the default of the map library

function trackTolerancePx(features: GeoJSON.Feature[]): number {
  const hasLongLine = features.some(
    ({ geometry }) => geometry.type === 'LineString' && geometry.coordinates.length >= SIMPLIFY_FROM_POINTS,
  )
  return hasLongLine ? SIMPLIFY_TOLERANCE_PX : 0
}

// useMetricColoring replaces the initial geometry and paint once the scale is ready.
export function ensureActivityTrackLayer(
  map: LibreMap,
  sportColor: string,
  data: GeoJSON.FeatureCollection = { type: 'FeatureCollection', features: [] },
) {
  if (!map.getSource('track')) {
    map.addSource('track', { type: 'geojson', data, tolerance: trackTolerancePx(data.features) })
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

// The library has no setter for the tolerance, but sends the source's tiling
// options, in tile units, along with every new data set. The tests check that on
// the real source class.
export function setActivityTrackData(source: GeoJSONSource, features: GeoJSON.Feature[]) {
  const tiling = source.workerOptions.geojsonVtOptions!
  tiling.tolerance = trackTolerancePx(features) * (tiling.extent! / source.tileSize)
  return source.setData({ type: 'FeatureCollection', features })
}
