/** How the map shows the line someone draws. */
import type * as maplibregl from '@/lib/maplibre'
import type { DrawnPoint } from './drawnLine'
import { EDIT_CASING_COLOR, EDIT_COLOR, EDIT_LABEL_COLOR, EDIT_POINT_COLOR } from './editorColors'
import { editLineLayers } from './editorLayers'
import type { SegmentDrawing } from './useSegmentDrawing'

export const LINE_SOURCE = 'drawn-line'
export const POINTS_SOURCE = 'drawn-points'
/** What the next click would do: the line to the pointer, or the point it would insert. */
export const NEXT_SOURCE = 'drawn-next'
/**
 * A freehand stroke while it is being drawn, or a point while it is being dragged with the lines beside it. The rest of
 * the line stays as it is meanwhile, so that a long one does not slow the pointer down.
 */
export const CHANGE_SOURCE = 'drawn-change'

/** The stretch of the line that the stroke being drawn replaces. */
export const DROPPED_SOURCE = 'drawn-dropped'

/** The lowest of the layers. */
export const DRAWN_LINE_CASING_LAYER = 'drawn-line-casing'

export const NOTHING: GeoJSON.FeatureCollection = { type: 'FeatureCollection', features: [] }

export const pointFeature = (
  coordinates: GeoJSON.Position,
  properties: GeoJSON.GeoJsonProperties = {},
): GeoJSON.Feature => ({
  type: 'Feature',
  properties,
  geometry: { type: 'Point', coordinates },
})
export const lineFeature = (coordinates: GeoJSON.Position[]): GeoJSON.Feature => ({
  type: 'Feature',
  properties: {},
  geometry: { type: 'LineString', coordinates },
})

/** One letter each. */
export interface EndLabels {
  start: string
  finish: string
}

export function pointFeatures(
  shown: readonly DrawnPoint[],
  { path: { mapPoints }, selected }: Pick<SegmentDrawing, 'path' | 'selected'>,
  labels: EndLabels,
): GeoJSON.Feature[] {
  const first = mapPoints[0]?.id
  const last = mapPoints.at(-1)?.id
  return shown.map(({ id, lng, lat }) =>
    pointFeature([lng, lat], {
      order: id,
      // Letters, so that start and finish differ without colours too.
      end: !labels.start ? '' : id === first ? labels.start : id === last ? labels.finish : '',
      finish: !!labels.finish && id !== first && id === last,
      selected: id === selected?.id,
    }),
  )
}

export const collection = (features: GeoJSON.Feature[]): GeoJSON.FeatureCollection => ({
  type: 'FeatureCollection',
  features,
})

/** Shows the lines that have at least two points. */
export function showLines(map: maplibregl.Map, source: string, lines: GeoJSON.Position[][]) {
  const features = lines.filter(line => line.length > 1).map(lineFeature)
  setData(map, source, features.length === 1 ? features[0] : collection(features))
}

export function setData(map: maplibregl.Map, source: string, data: GeoJSON.GeoJSON) {
  ;(map.getSource(source) as maplibregl.GeoJSONSource | undefined)?.setData(data)
}

const isEnd: maplibregl.ExpressionSpecification = ['!=', ['get', 'end'], '']
const isPoint: maplibregl.ExpressionSpecification = ['==', ['geometry-type'], 'Point']

/** The points of a source, from bottom to top. */
const pointLayers = (id: string, source: string): maplibregl.AddLayerObject[] => [
  {
    id: `${id}-selection`,
    type: 'circle',
    source,
    filter: ['all', isPoint, ['get', 'selected']],
    paint: { 'circle-radius': 16, 'circle-color': EDIT_COLOR, 'circle-opacity': 0.35 },
  },
  {
    id,
    type: 'circle',
    source,
    filter: isPoint,
    // The point on top is the one a press takes.
    layout: { 'circle-sort-key': ['get', 'order'] },
    paint: {
      'circle-radius': ['case', isEnd, 10, 6],
      'circle-color': EDIT_POINT_COLOR,
      // The finish has a thicker ring, for maps without the font of the letters.
      'circle-stroke-width': ['case', ['get', 'finish'], 4, 2],
      'circle-stroke-color': EDIT_COLOR,
    },
  },
  {
    id: `${id}-label`,
    type: 'symbol',
    source,
    filter: ['all', isPoint, isEnd],
    layout: {
      'text-field': ['get', 'end'],
      'text-font': ['Noto Sans Regular'],
      'text-size': 12,
      'text-allow-overlap': true,
      'text-ignore-placement': true,
    },
    paint: { 'text-color': EDIT_LABEL_COLOR },
  },
]

/** Adds sources and layers unless the current style already has them. */
export function addDrawingLayers(map: maplibregl.Map) {
  if (map.getSource(LINE_SOURCE)) return
  for (const source of [LINE_SOURCE, NEXT_SOURCE, CHANGE_SOURCE, DROPPED_SOURCE, POINTS_SOURCE]) {
    map.addSource(source, { type: 'geojson', data: NOTHING })
  }
  const [lineCasing, line] = editLineLayers('drawn-line', LINE_SOURCE)
  const [changeCasing, change] = editLineLayers('drawn-change', CHANGE_SOURCE)
  // Lies over the line, which the course editor shows itself, and makes a part of it pale.
  const dropped: maplibregl.AddLayerObject = {
    id: 'drawn-dropped',
    type: 'line',
    source: DROPPED_SOURCE,
    layout: { 'line-join': 'round' },
    paint: { 'line-color': EDIT_CASING_COLOR, 'line-width': 8, 'line-opacity': 0.7 },
  }
  // Both borders lie below both lines, which would otherwise be cut where they meet.
  for (const layer of [lineCasing, changeCasing, line, dropped, change]) map.addLayer(layer)
  map.addLayer({
    id: 'drawn-next-line',
    type: 'line',
    source: NEXT_SOURCE,
    filter: ['==', ['geometry-type'], 'LineString'],
    paint: { 'line-color': EDIT_COLOR, 'line-width': 3, 'line-dasharray': [2, 2], 'line-opacity': 0.8 },
  })
  map.addLayer({
    id: 'drawn-next-point',
    type: 'circle',
    source: NEXT_SOURCE,
    filter: isPoint,
    paint: {
      'circle-radius': 6,
      'circle-color': EDIT_POINT_COLOR,
      'circle-opacity': 0.6,
      'circle-stroke-width': 2,
      'circle-stroke-color': EDIT_COLOR,
      'circle-stroke-opacity': 0.6,
    },
  })
  for (const layer of pointLayers('drawn-point', POINTS_SOURCE)) map.addLayer(layer)
  for (const layer of pointLayers('drawn-change-point', CHANGE_SOURCE)) map.addLayer(layer)
}
