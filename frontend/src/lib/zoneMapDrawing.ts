import * as maplibregl from '@/lib/maplibre'
import { circlePolygon } from '@/lib/geoUtils'

type Point = [number, number]
type ShapeMode = 'circle' | 'polygon'
type ShapePrefix = 'ze' | 'zone'

const emptyFeatures = (): GeoJSON.FeatureCollection => ({ type: 'FeatureCollection', features: [] })
const visibility = (mode: ShapeMode, target: ShapeMode) => (mode === target ? 'visible' : 'none')

interface ShapeLayerStyle {
  color: string
  visible: 'visible' | 'none'
  lineOpacity: number
  polygon?: boolean
  dash?: number[]
  antialias?: boolean
  /** False when the area is marked in another way. */
  filled?: boolean
}

function addShapePair(
  map: maplibregl.Map,
  id: string,
  data: () => GeoJSON.Feature | GeoJSON.FeatureCollection,
  style: ShapeLayerStyle,
) {
  if (!map.getSource(id)) map.addSource(id, { type: 'geojson', data: data() })
  const fill = `${id}-fill`
  const line = `${id}-${style.polygon ? 'line' : 'border'}`
  if (style.filled !== false && !map.getLayer(fill))
    map.addLayer({
      id: fill,
      type: 'fill',
      source: id,
      paint: {
        'fill-color': style.color,
        'fill-opacity': 0.15,
        ...(style.antialias ? { 'fill-antialias': true } : {}),
      },
      ...(style.polygon ? { filter: ['==', '$type', 'Polygon'] as maplibregl.FilterSpecification } : {}),
      layout: { visibility: style.visible },
    })
  if (!map.getLayer(line))
    map.addLayer({
      id: line,
      type: 'line',
      source: id,
      paint: {
        'line-color': style.color,
        'line-width': 2,
        'line-opacity': style.lineOpacity,
        ...(style.dash ? { 'line-dasharray': style.dash } : {}),
      },
      layout: { visibility: style.visible },
    })
}

/** A zone's ordinary drawing overlays; the editor owns the shape and its interaction rules. */
export function addZoneShapeLayers(
  map: maplibregl.Map,
  prefix: ShapePrefix,
  mode: ShapeMode,
  center: Point,
  radius: number,
  color: string,
  circleLineOpacity: number,
  { antialias = false, filled = true }: Pick<ShapeLayerStyle, 'antialias' | 'filled'> = {},
) {
  addShapePair(map, `${prefix}-circle`, () => circlePolygon(center, radius), {
    color,
    visible: visibility(mode, 'circle'),
    lineOpacity: circleLineOpacity,
    filled,
  })
  addShapePair(map, `${prefix}-polygon`, emptyFeatures, {
    color,
    visible: visibility(mode, 'polygon'),
    lineOpacity: 0.7,
    polygon: true,
    filled,
    antialias,
    dash: [3, 2],
  })
}

export function addHolePreviewDrawing(map: maplibregl.Map, mode: ShapeMode) {
  addShapePair(map, 'ze-hole-preview', emptyFeatures, {
    color: '#60A5FA',
    visible: visibility(mode, 'polygon'),
    lineOpacity: 0.8,
    polygon: true,
    dash: [2, 2],
  })
}

export function setCircleDrawing(map: maplibregl.Map, id: string, center: Point, radius: number, corners?: number) {
  const source = map.getSource(id) as maplibregl.GeoJSONSource | undefined
  source?.setData(circlePolygon(center, radius, corners))
}

export function closeDrawingRing(points: Point[]): Point[] {
  return [...points, points[0]!]
}

/** Render the current line or completed polygon, optionally with completed cutouts. */
export function setRingDrawing(
  map: maplibregl.Map,
  id: string,
  points: Point[],
  closed: boolean,
  holes: Point[][] = [],
) {
  const source = map.getSource(id) as maplibregl.GeoJSONSource | undefined
  if (!source) return false
  if (!points.length) {
    source.setData(emptyFeatures())
    return false
  }
  const coords = closed ? closeDrawingRing(points) : points
  const geometry: GeoJSON.Polygon | GeoJSON.LineString =
    closed && points.length >= 3
      ? { type: 'Polygon', coordinates: [coords, ...holes.map(closeDrawingRing)] }
      : { type: 'LineString', coordinates: coords }
  source.setData({ type: 'FeatureCollection', features: [{ type: 'Feature', properties: {}, geometry }] })
  return true
}

export function setShapeColor(map: maplibregl.Map, fill: string, line: string, color: string) {
  if (map.getLayer(fill)) map.setPaintProperty(fill, 'fill-color', color)
  if (map.getLayer(line)) map.setPaintProperty(line, 'line-color', color)
}

export function setZoneDrawingMode(
  map: maplibregl.Map,
  prefix: ShapePrefix,
  mode: ShapeMode,
  extraPolygonLayerIds: readonly string[] = [],
) {
  for (const suffix of ['circle-fill', 'circle-border']) {
    const id = `${prefix}-${suffix}`
    if (map.getLayer(id)) map.setLayoutProperty(id, 'visibility', visibility(mode, 'circle'))
  }
  for (const id of [`${prefix}-polygon-fill`, `${prefix}-polygon-line`, ...extraPolygonLayerIds]) {
    if (map.getLayer(id)) map.setLayoutProperty(id, 'visibility', visibility(mode, 'polygon'))
  }
}

interface VertexMarkers {
  color: string
  size: number
  cursor: 'grab' | 'pointer'
  onDragStart: () => void
  onDrag: (index: number, position: Point) => void
  onDragEnd: () => void
}

/** Rebuild a list of draggable drawing markers. The caller supplies state updates. */
export function replaceVertexMarkers(
  map: maplibregl.Map,
  previous: maplibregl.Marker[],
  points: Point[],
  options: VertexMarkers,
) {
  previous.forEach(marker => marker.remove())
  return points.map((point, index) => {
    const el = document.createElement('div')
    el.style.cssText = `
      border-radius:50%;border:2px solid white;
      box-shadow:0 1px 4px rgba(0,0,0,.4);
    `
    el.style.width = `${options.size}px`
    el.style.height = `${options.size}px`
    el.style.cursor = options.cursor
    el.style.backgroundColor = options.color
    const marker = new maplibregl.Marker({ element: el, draggable: true }).setLngLat(point).addTo(map)
    marker.on('dragstart', options.onDragStart)
    marker.on('drag', () => {
      const pos = marker.getLngLat()
      options.onDrag(index, [pos.lng, pos.lat])
    })
    marker.on('dragend', options.onDragEnd)
    return marker
  })
}

export function createZonePinMarker(map: maplibregl.Map, lngLat: Point, title?: string) {
  const el = document.createElement('div')
  el.style.cssText = `
    width:14px;height:14px;border-radius:50%;
    background:#3B82F6;border:2px solid white;
    box-shadow:0 1px 4px rgba(0,0,0,.5);cursor:grab;
  `
  if (title !== undefined) {
    el.style.display = 'flex'
    el.style.alignItems = 'center'
    el.style.justifyContent = 'center'
    el.title = title
  }
  return new maplibregl.Marker({ element: el, draggable: true }).setLngLat(lngLat).addTo(map)
}

export function nearFirstVertex(map: maplibregl.Map, points: Point[], position: Point) {
  if (points.length < 3) return false
  const firstPx = map.project(points[0]!)
  const clickPx = map.project(position)
  const dx = firstPx.x - clickPx.x
  const dy = firstPx.y - clickPx.y
  return dx * dx + dy * dy <= 15 * 15
}

export function fitDrawingBounds(map: maplibregl.Map, points: Point[]) {
  const bounds = new maplibregl.LngLatBounds()
  points.forEach(point => bounds.extend(point))
  map.fitBounds(bounds, { padding: 60, maxZoom: 16, duration: 600 })
}

/** Recreate layers after every style load, restoring initial markers only once. */
export function restoreZoneDrawing(map: maplibregl.Map, restore: (first: boolean) => void) {
  let first = true
  const onLoad = () => {
    restore(first)
    first = false
  }
  map.on('style.load', onLoad)
  map.on('load', onLoad)
}
