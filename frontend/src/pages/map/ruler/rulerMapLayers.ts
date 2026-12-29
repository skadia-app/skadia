import type { FilterSpecification, GeoJSONSource, LayerSpecification, Map as MapLibreMap } from '@/lib/maplibre'
import type { Selection } from './types'

const ink = '#18181B'
const paper = '#FFFFFF'
const sources = ['ruler-confirmed', 'ruler-preview', 'ruler-range', 'ruler-hover'] as const
const [confirmed, preview, range, hover] = sources
export const legLayer = 'ruler-leg-hit'
export const legRadius = 7
const pointLayer = 'ruler-points'

function selectionFilter(kind: Selection['kind'], selection: Selection | null): FilterSpecification {
  return [
    'all',
    ['==', ['geometry-type'], kind === 'point' ? 'Point' : 'LineString'],
    ['==', ['get', 'index'], selection?.kind === kind ? selection.index : -1],
  ]
}

function layers(accent: string): LayerSpecification[] {
  const shape = { 'line-join': 'round', 'line-cap': 'round' } as const
  const lines: FilterSpecification = ['==', ['geometry-type'], 'LineString']
  const dots: FilterSpecification = ['==', ['geometry-type'], 'Point']
  // A double stroke and bullseyes distinguish measurements from the planner even with matching colours.
  return [
    {
      id: 'ruler-area',
      type: 'fill',
      source: confirmed,
      filter: ['==', ['geometry-type'], 'Polygon'],
      paint: { 'fill-color': accent, 'fill-opacity': 0.17, 'fill-outline-color': 'transparent' },
    },
    {
      id: legLayer,
      type: 'line',
      source: confirmed,
      filter: lines,
      paint: { 'line-width': 2 * legRadius, 'line-opacity': 0 },
    },
    {
      id: 'ruler-leg-selection',
      type: 'line',
      source: confirmed,
      filter: selectionFilter('leg', null),
      layout: shape,
      paint: { 'line-width': 3, 'line-gap-width': 6, 'line-color': accent, 'line-opacity': 0.85 },
    },
    {
      id: range,
      type: 'line',
      source: range,
      layout: shape,
      paint: { 'line-width': 12, 'line-color': accent },
    },
    {
      id: 'ruler-casing',
      type: 'line',
      source: confirmed,
      filter: ['==', 'kind', 'line'],
      layout: shape,
      paint: { 'line-width': 6, 'line-color': ink },
    },
    {
      id: 'ruler-line',
      type: 'line',
      source: confirmed,
      filter: ['==', 'kind', 'line'],
      layout: shape,
      paint: { 'line-width': 2, 'line-color': paper },
    },
    {
      id: 'ruler-access',
      type: 'line',
      source: confirmed,
      filter: ['==', 'kind', 'approach'],
      paint: { 'line-width': 4, 'line-color': ink, 'line-dasharray': [2, 1] },
    },
    {
      id: 'ruler-break',
      type: 'line',
      source: confirmed,
      filter: ['in', 'kind', 'pending', 'gap'],
      paint: {
        'line-width': 4,
        'line-dasharray': [1, 2],
        'line-color': ['case', ['==', ['get', 'kind'], 'gap'], '#DC2626', '#71717A'],
      },
    },
    {
      id: 'ruler-preview-casing',
      type: 'line',
      source: preview,
      paint: { 'line-width': 5, 'line-color': ink, 'line-dasharray': [2, 1.5] },
    },
    {
      id: preview,
      type: 'line',
      source: preview,
      paint: { 'line-width': 2.5, 'line-color': paper, 'line-dasharray': [4, 3] },
    },
    {
      id: 'ruler-point-selection',
      type: 'circle',
      source: confirmed,
      filter: selectionFilter('point', null),
      paint: { 'circle-radius': 12, 'circle-color': accent, 'circle-stroke-width': 1, 'circle-stroke-color': paper },
    },
    {
      id: pointLayer,
      type: 'circle',
      source: confirmed,
      filter: dots,
      paint: { 'circle-radius': 6, 'circle-color': paper, 'circle-stroke-color': ink, 'circle-stroke-width': 2 },
    },
    {
      id: 'ruler-centres',
      type: 'circle',
      source: confirmed,
      filter: dots,
      paint: { 'circle-radius': ['case', ['==', ['get', 'index'], 0], 4, 2], 'circle-color': ink },
    },
    {
      id: hover,
      type: 'circle',
      source: hover,
      paint: { 'circle-radius': 6, 'circle-color': accent, 'circle-stroke-color': paper, 'circle-stroke-width': 2 },
    },
  ]
}

export function attachRulerLayers(map: MapLibreMap, accent: string) {
  const stack = layers(accent)
  for (const id of sources) {
    map.addSource(id, {
      type: 'geojson',
      data: { type: 'FeatureCollection', features: [] },
      tolerance: 0.1,
      maxzoom: 19,
    })
  }
  for (const layer of stack) map.addLayer(layer)

  // Other overlays can finish loading after the ruler, including an in-flight planner calculation.
  function raise() {
    if (map.getLayersOrder().at(-1) === hover || !map.getLayer(hover)) return
    for (const { id } of stack) map.moveLayer(id)
  }
  map.on('styledata', raise)
  return () => {
    map.off('styledata', raise)
    for (const { id } of stack) if (map.getLayer(id)) map.removeLayer(id)
    for (const id of sources) if (map.getSource(id)) map.removeSource(id)
  }
}

export function updateSource(map: MapLibreMap | null, id: (typeof sources)[number], features: GeoJSON.Feature[]) {
  void map?.getSource<GeoJSONSource>(id)?.setData({ type: 'FeatureCollection', features })
}

export function updateSelection(map: MapLibreMap | null, selection: Selection | null) {
  for (const kind of ['leg', 'point'] as const) {
    const id = `ruler-${kind}-selection`
    if (map?.getLayer(id)) map.setFilter(id, selectionFilter(kind, selection))
  }
}
