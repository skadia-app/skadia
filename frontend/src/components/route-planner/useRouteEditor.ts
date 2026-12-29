/**
 * useRouteEditor — MapLibre interaction hook for the route planner.
 *
 * Responsibilities:
 *  - Click on map        → add waypoint
 *  - Drag waypoint or control point, with mouse or finger → re-route or redraw
 *  - Click on route line  → insert waypoint at that position; a mouse can drag it at once
 *  - Right-click waypoint → context menu (delete / set start|end), with a finger a long press
 *  - Render route layers  (solid line for routed, dashed for offroad)
 *  - Render waypoint markers (large ● for start/end, medium ● for via)
 *  - Hover interactions on route line and markers
 */

import { useEffect, useLayoutEffect, useRef, useCallback, useState } from 'react'
import * as maplibregl from '@/lib/maplibre'
import { useTranslation } from 'react-i18next'
import type { RouteWaypoint, RouteSegment } from '@/api/routes'
import { isDrawn } from '@/hooks/routePlanner/geometry'
import { isGpxOriginal } from '@/hooks/routePlanner/routeAxis'
import type { SegmentKey } from '@/hooks/useRoutePlanner'
import { drawingLine, lngNear, nearestPointOnPolyline, normalizeLng } from '@/lib/catmull-rom'
import { attachPointDrag, TOUCH_RADIUS_PX, type PointDrag } from '@/lib/mapPointDrag'
import { rangeLine } from '@/lib/coordRanges'
import { surfaceGroupKey } from '@/lib/surfaceConstants'
import { filterSubSegmentsByDescriptor, type DescriptorKey } from '@/lib/descriptorFilter'
import type { RouteSubSegment } from '@/lib/routeSurfaceAggregation'

// ── Layer / Source IDs ──────────────────────────────────────────────────────
const SOURCE_ROUTE = 'route-planner-source'
const SOURCE_WP = 'route-planner-waypoints-source'
const SOURCE_CP = 'route-planner-control-points-source'
const SOURCE_APPROACH = 'route-planner-approach-source'
const SOURCE_CALCULATING = 'route-planner-calculating-source'
const SOURCE_HIGHLIGHT = 'route-planner-highlight-source'

const LAYER_ROUTED = 'route-planner-line'
const LAYER_OFFROAD = 'route-planner-offroad'
const LAYER_APPROACH = 'route-planner-approach'
const LAYER_WP_CIRCLE = 'route-planner-waypoints'
const LAYER_WP_LABEL = 'route-planner-waypoints-label'
const LAYER_WP_NAME = 'route-planner-waypoints-name'
const LAYER_CP_CIRCLE = 'route-planner-control-points'
const LAYER_CALCULATING = 'route-planner-calculating'
const LAYER_HIGHLIGHT = 'route-planner-highlight'
const LAYER_CALCULATING_GLOW = 'route-planner-calculating-glow'

// Pixel radius for "close enough to waypoint" snap on click
const CLICK_SNAP_PX = 20
// Tighter pixel radius for splitting an original GPX line at an existing vertex
const VERTEX_SNAP_PX = 12

const toLngLat = ([lat, lng]: [number, number]): [number, number] => [lng, lat]
const visibleLngLat = ([lat, lng]: [number, number], near: number): [number, number] => [lngNear(lng, near), lat]

/** The plain left button. With Ctrl, it opens the context menu on some systems. */
const isPrimaryButton = ({ originalEvent }: maplibregl.MapMouseEvent) =>
  originalEvent.button === 0 && !originalEvent.ctrlKey

// ── Minimal planner interface required by this hook ─────────────────────────
// Mirrors what useRoutePlanner will expose (Task 27).
export interface RoutePlannerState {
  waypoints: RouteWaypoint[]
  segments: RouteSegment[]
  isCalculating?: boolean
  highlightedType?:
    | { kind: 'highway'; key: string }
    | { kind: 'surface'; key: string }
    | { kind: 'descriptor'; descriptorKey: DescriptorKey }
    | null
  /** Explicit lines highlighted on top of the route (e.g. protected GPX sections pending confirmation). */
  highlightedLines?: GeoJSON.Position[][] | null
  addWaypoint: (latlng: [number, number]) => void
  moveWaypoint: (id: string, latlng: [number, number]) => void
  removeWaypoint: (id: string) => void
  insertWaypoint: (afterId: string, latlng: [number, number], options?: { vertexIndex?: number }) => void
  setWaypointType: (id: string, type: RouteWaypoint['type']) => void
  makeSegmentOffroad?: (key: SegmentKey) => void
  putSegmentOnWays?: (key: SegmentKey) => void
  updateControlPoint?: (key: SegmentKey, cpIndex: number, latlng: [number, number]) => void
  insertControlPoint?: (key: SegmentKey, afterCpIndex: number, latlng: [number, number]) => void
  removeControlPoint?: (key: SegmentKey, cpIndex: number) => void
}

// ── Context menu (right-click on waypoint) ──────────────────────────────────
export interface WaypointContextMenuEvent {
  waypointId: string
  screenX: number
  screenY: number
}

export interface UseRouteEditorOptions {
  /** Keep drawing the route while another tool owns the map. */
  paused?: boolean
  /** Called when the user right-clicks a waypoint marker. */
  onContextMenu?: (evt: WaypointContextMenuEvent) => void
}

// ── Build GeoJSON for route line ─────────────────────────────────────────────
function buildRouteGeoJSON(segments: RouteSegment[]): GeoJSON.FeatureCollection<GeoJSON.LineString> {
  const features: GeoJSON.Feature<GeoJSON.LineString>[] = []
  for (const seg of segments) {
    if (!seg.geometry || seg.geometry.coordinates.length < 2) continue
    features.push({
      type: 'Feature',
      properties: {
        mode: seg.mode,
        segment_from: seg.from_waypoint,
        segment_to: seg.to_waypoint,
      },
      geometry: { ...seg.geometry, coordinates: drawingLine(seg.geometry.coordinates) },
    })
  }
  return { type: 'FeatureCollection', features }
}

// ── Build GeoJSON for control points ────────────────────────────────────────
// The first and the last one belong to the waypoints that lie there.
export function buildControlPointGeoJSON(segments: RouteSegment[]): GeoJSON.FeatureCollection<GeoJSON.Point> {
  const features: GeoJSON.Feature<GeoJSON.Point>[] = []
  for (const seg of segments) {
    if (!isDrawn(seg)) continue
    const cps = seg.control_points ?? []
    for (let i = 1; i < cps.length - 1; i++) {
      features.push({
        type: 'Feature',
        properties: {
          segment_from: seg.from_waypoint,
          segment_to: seg.to_waypoint,
          cp_index: i,
        },
        geometry: {
          type: 'Point',
          // GeoJSON coordinates are [lng, lat]; control_points are [lat, lng]
          coordinates: [cps[i][1], cps[i][0]],
        },
      })
    }
  }
  return { type: 'FeatureCollection', features }
}

// ── Build GeoJSON for approach lines ────────────────────────────────────────
function buildApproachGeoJSON(segments: RouteSegment[]): GeoJSON.FeatureCollection<GeoJSON.LineString> {
  const features: GeoJSON.Feature<GeoJSON.LineString>[] = []
  for (const seg of segments) {
    if (seg.approach_from && seg.approach_from.length >= 2) {
      features.push({
        type: 'Feature',
        properties: {},
        geometry: { type: 'LineString', coordinates: drawingLine(seg.approach_from) },
      })
    }
    if (seg.approach_to && seg.approach_to.length >= 2) {
      features.push({
        type: 'Feature',
        properties: {},
        geometry: { type: 'LineString', coordinates: drawingLine(seg.approach_to) },
      })
    }
  }
  return { type: 'FeatureCollection', features }
}

// ── Build GeoJSON for "calculating" segments (straight lines between unconnected consecutive waypoints) ──
// A pair of consecutive waypoints is "calculating" when no segment connects them yet, OR when an
// existing routed segment has no geometry (calculation still in progress).
function buildCalculatingGeoJSON(
  segments: RouteSegment[],
  waypoints: RouteWaypoint[],
): GeoJSON.FeatureCollection<GeoJSON.LineString> {
  const features: GeoJSON.Feature<GeoJSON.LineString>[] = []
  if (waypoints.length < 2) return { type: 'FeatureCollection', features }

  for (let i = 0; i < waypoints.length - 1; i++) {
    const from = waypoints[i]
    const to = waypoints[i + 1]

    // Find the segment connecting this pair
    const seg = segments.find(s => s.from_waypoint === from.id && s.to_waypoint === to.id)

    // Show calculating line when:
    // - No segment exists yet (just added waypoint, calculation not started)
    // - Segment exists but is routed with no geometry (in-flight calculation)
    const isCalculating = !seg || (seg.mode === 'routed' && (!seg.geometry || seg.geometry.coordinates.length < 2))

    if (!isCalculating) continue

    features.push({
      type: 'Feature',
      properties: {},
      geometry: {
        type: 'LineString',
        coordinates: drawingLine([toLngLat(from.latlng), toLngLat(to.latlng)]),
      },
    })
  }
  return { type: 'FeatureCollection', features }
}

// ── Build GeoJSON for the highlighted parts of the route ────────────────────
function buildHighlightGeoJSON(
  segments: RouteSegment[],
  highlighted: RoutePlannerState['highlightedType'],
  highlightedLines?: GeoJSON.Position[][] | null,
): GeoJSON.FeatureCollection<GeoJSON.LineString> {
  if (highlightedLines?.length) {
    return {
      type: 'FeatureCollection',
      features: highlightedLines
        .filter(coordinates => coordinates.length >= 2)
        .map(coordinates => ({
          type: 'Feature',
          properties: {},
          geometry: { type: 'LineString', coordinates: drawingLine(coordinates) },
        })),
    }
  }
  const highlightedIn = (subs: RouteSubSegment[]) => {
    if (!highlighted) return []
    if (highlighted.kind === 'descriptor') return filterSubSegmentsByDescriptor(subs, highlighted.descriptorKey)
    return subs.filter(sub =>
      highlighted.kind === 'highway'
        ? sub.highway === highlighted.key
        : surfaceGroupKey(sub.surface) === highlighted.key,
    )
  }
  const features = segments.flatMap(({ geometry, sub_segments }) =>
    highlightedIn((sub_segments ?? []) as RouteSubSegment[]).flatMap((sub): GeoJSON.Feature<GeoJSON.LineString>[] => {
      const coordinates = rangeLine(geometry?.coordinates ?? [], { from: sub.from_idx, to: sub.to_idx })
      return coordinates
        ? [{ type: 'Feature', properties: {}, geometry: { type: 'LineString', coordinates: drawingLine(coordinates) } }]
        : []
    }),
  )
  return { type: 'FeatureCollection', features }
}

// ── Build GeoJSON for waypoints ──────────────────────────────────────────────
export function buildWaypointGeoJSON(waypoints: RouteWaypoint[]): GeoJSON.FeatureCollection<GeoJSON.Point> {
  const features: GeoJSON.Feature<GeoJSON.Point>[] = waypoints.map((wp, idx) => ({
    type: 'Feature',
    properties: {
      id: wp.id,
      type: wp.type,
      index: idx,
      label: wp.type === 'start' ? 'A' : wp.type === 'end' ? 'B' : String(idx),
      // via waypoints are smaller; start/end are large
      size: wp.type === 'via' ? 8 : 14,
      ...(wp.poi_name && { name: wp.poi_name }),
    },
    geometry: {
      type: 'Point',
      // GeoJSON coordinates are [lng, lat]
      coordinates: [wp.latlng[1], wp.latlng[0]],
    },
  }))
  return { type: 'FeatureCollection', features }
}

type Route = Pick<RoutePlannerState, 'waypoints' | 'segments' | 'highlightedType' | 'highlightedLines'>

/** What a press on the map takes hold of. A new waypoint comes from the line after another one. */
type Handle =
  | { kind: 'waypoint'; id: string }
  | { kind: 'newWaypoint'; afterId: string }
  | { kind: 'controlPoint'; key: SegmentKey; cpIndex: number }

/** The route with the dragged point at another place. Its lines stay as they are until the point is dropped. */
function withHandleAt(route: Route, handle: Handle, latlng: [number, number]): Route {
  const { waypoints, segments } = route
  switch (handle.kind) {
    case 'waypoint':
      return { ...route, waypoints: waypoints.map(wp => (wp.id === handle.id ? { ...wp, latlng } : wp)) }
    case 'newWaypoint':
      return {
        ...route,
        waypoints: waypoints.flatMap(wp =>
          wp.id === handle.afterId ? [wp, { id: 'new', latlng, type: 'via' as const }] : [wp],
        ),
        segments: segments.filter(seg => seg.from_waypoint !== handle.afterId),
      }
    case 'controlPoint':
      return {
        ...route,
        segments: segments.map(seg =>
          seg.from_waypoint === handle.key.from && seg.to_waypoint === handle.key.to
            ? { ...seg, control_points: seg.control_points?.map((cp, i) => (i === handle.cpIndex ? latlng : cp)) }
            : seg,
        ),
      }
  }
}

interface Dragged {
  handle: Handle
  latlng: [number, number]
}

/** The route as the map shows it, during a drag with the point below the pointer. */
function shownRoute(planner: { current: Route }, dragged: { current: Dragged | null }): Route {
  const { current: drag } = dragged
  return drag ? withHandleAt(planner.current, drag.handle, drag.latlng) : planner.current
}

function push(map: maplibregl.Map, source: string, data: GeoJSON.FeatureCollection) {
  // A new map style has no sources until the editor has added them again.
  const target = map.getSource(source) as maplibregl.GeoJSONSource | undefined
  target?.setData(data)
}

/** Draws these waypoints and lines. */
function pushPlannerData(map: maplibregl.Map, { segments, waypoints, highlightedType, highlightedLines }: Route) {
  push(map, SOURCE_ROUTE, buildRouteGeoJSON(segments))
  push(map, SOURCE_WP, buildWaypointGeoJSON(waypoints))
  push(map, SOURCE_CP, buildControlPointGeoJSON(segments))
  push(map, SOURCE_APPROACH, buildApproachGeoJSON(segments))
  push(map, SOURCE_CALCULATING, buildCalculatingGeoJSON(segments, waypoints))
  push(map, SOURCE_HIGHLIGHT, buildHighlightGeoJSON(segments, highlightedType, highlightedLines))
}

// ── Find closest waypoint to a screen pixel position ────────────────────────
function nearestWaypoint(
  map: maplibregl.Map,
  point: maplibregl.Point,
  waypoints: RouteWaypoint[],
): RouteWaypoint | null {
  let best: RouteWaypoint | null = null
  let bestDist = CLICK_SNAP_PX

  const near = map.unproject(point).lng
  for (const wp of waypoints) {
    const screenPt = map.project(visibleLngLat(wp.latlng, near))
    const dx = screenPt.x - point.x
    const dy = screenPt.y - point.y
    const d = Math.sqrt(dx * dx + dy * dy)
    if (d < bestDist) {
      bestDist = d
      best = wp
    }
  }
  return best
}

function placeOf({ waypoints, segments }: Route, handle: Handle): [number, number] | undefined {
  if (handle.kind === 'waypoint') return waypoints.find(wp => wp.id === handle.id)?.latlng
  if (handle.kind === 'newWaypoint') return undefined
  const { from, to } = handle.key
  const seg = segments.find(s => s.from_waypoint === from && s.to_waypoint === to)
  return seg?.control_points?.[handle.cpIndex]
}

const handleOf = ({ properties }: maplibregl.MapGeoJSONFeature): Handle =>
  properties.id
    ? { kind: 'waypoint', id: properties.id }
    : {
        kind: 'controlPoint',
        key: { from: properties.segment_from, to: properties.segment_to },
        cpIndex: properties.cp_index,
      }

interface HandlePlace {
  handle: Handle
  lngLat: [number, number]
}

/** The waypoint or control point there: for the mouse the one on top, for a finger the closest one. */
function pointHandleAt(map: maplibregl.Map, route: Route, at: maplibregl.Point, touch: boolean): HandlePlace | null {
  const layers = [LAYER_WP_CIRCLE, LAYER_CP_CIRCLE].filter(layer => map.getLayer(layer))
  const radius = new maplibregl.Point(TOUCH_RADIUS_PX, TOUCH_RADIUS_PX)
  const near = map.unproject(at).lng
  const found = map
    .queryRenderedFeatures(touch ? [at.sub(radius), at.add(radius)] : at, { layers })
    .flatMap((feature): HandlePlace[] => {
      const handle = handleOf(feature)
      const place = placeOf(route, handle)
      return place ? [{ handle, lngLat: visibleLngLat(place, near) }] : []
    })
  if (!touch) return found[0] ?? null
  const distance = ({ lngLat }: HandlePlace) => map.project(lngLat).dist(at)
  const [closest] = found.sort((a, b) => distance(a) - distance(b))
  return closest && distance(closest) <= TOUCH_RADIUS_PX ? closest : null
}

/** The line there. After a change the map can still show one whose leg is gone. */
function lineAt(map: maplibregl.Map, { segments }: Route, at: maplibregl.Point): { leg?: RouteSegment } | null {
  const layer = LAYER_ROUTED + '-hit'
  const [feature] = map.getLayer(layer) ? map.queryRenderedFeatures(at, { layers: [layer] }) : []
  if (!feature) return null
  const { segment_from: from, segment_to: to } = feature.properties
  return { leg: segments.find(s => s.from_waypoint === from && s.to_waypoint === to) }
}

/** Closest interior vertex of an original GPX line within VERTEX_SNAP_PX, or null. */
function nearestInteriorVertex(
  map: maplibregl.Map,
  point: maplibregl.Point,
  coords: GeoJSON.Position[],
): number | null {
  let best: number | null = null
  let bestDist = VERTEX_SNAP_PX
  const near = map.unproject(point).lng
  for (let i = 1; i < coords.length - 1; i++) {
    const screenPt = map.project([lngNear(coords[i][0], near), coords[i][1]])
    const d = Math.hypot(screenPt.x - point.x, screenPt.y - point.y)
    if (d < bestDist) {
      bestDist = d
      best = i
    }
  }
  return best
}

/** Adds the point that a click on the map means: at the end of the route or within a leg. */
function addPointAt(map: maplibregl.Map, planner: RoutePlannerState, { point, lngLat }: maplibregl.MapMouseEvent) {
  if (nearestWaypoint(map, point, planner.waypoints)) return
  const latlng: [number, number] = [lngLat.lat, normalizeLng(lngLat.lng)]
  const line = lineAt(map, planner, point)
  if (!line) return planner.addWaypoint(latlng)
  const { leg } = line
  if (!leg) return
  if (!isDrawn(leg)) {
    const vertexIndex =
      isGpxOriginal(leg) && leg.geometry?.coordinates
        ? nearestInteriorVertex(map, point, leg.geometry.coordinates)
        : null
    if (vertexIndex !== null) planner.insertWaypoint(leg.from_waypoint, latlng, { vertexIndex })
    else planner.insertWaypoint(leg.from_waypoint, latlng)
  } else if ((leg.control_points?.length ?? 0) >= 2) {
    const points = drawingLine(leg.control_points.map(toLngLat), lngLat.lng)
    const { insertAfter } = nearestPointOnPolyline([lngLat.lng, lngLat.lat], points)
    planner.insertControlPoint?.({ from: leg.from_waypoint, to: leg.to_waypoint }, insertAfter, latlng)
  }
}

// ── Main hook ────────────────────────────────────────────────────────────────
export function useRouteEditor(
  mapRef: React.RefObject<maplibregl.Map | null>,
  planner: RoutePlannerState,
  active: boolean,
  styleVersion: number,
  options: UseRouteEditorOptions = {},
) {
  const { t } = useTranslation()
  // Keep a stable ref to planner so event handlers don't need to re-register.
  const plannerRef = useRef(planner)
  plannerRef.current = planner

  const optionsRef = useRef(options)
  optionsRef.current = options

  const dragRef = useRef<PointDrag | null>(null)
  const [isPressed, setPressed] = useState(false)
  // What is dragged and where it is. The planner only learns of it when it is dropped.
  const draggedRef = useRef<Dragged | null>(null)
  // Drives the animation loop without a render for each movement.
  const [dragging, setDragging] = useState<Handle['kind'] | null>(null)
  const isDraggingWp = dragging === 'waypoint' || dragging === 'newWaypoint'

  // Track segment context menu popup.
  const segmentPopupRef = useRef<maplibregl.Popup | null>(null)

  // Track whether map sources have been added (guards GeoJSON sync).
  const sourcesReadyRef = useRef(false)

  // ── Layer setup / teardown ─────────────────────────────────────────────────
  const addLayers = useCallback((map: maplibregl.Map) => {
    // Route source (routed + offroad segments)
    if (!map.getSource(SOURCE_ROUTE)) {
      map.addSource(SOURCE_ROUTE, {
        type: 'geojson',
        data: { type: 'FeatureCollection', features: [] },
      })
    }

    // Waypoints source
    if (!map.getSource(SOURCE_WP)) {
      map.addSource(SOURCE_WP, {
        type: 'geojson',
        data: { type: 'FeatureCollection', features: [] },
      })
    }

    // Control points source (offroad segments)
    if (!map.getSource(SOURCE_CP)) {
      map.addSource(SOURCE_CP, {
        type: 'geojson',
        data: { type: 'FeatureCollection', features: [] },
      })
    }

    // Approach lines source (snap distance > threshold)
    if (!map.getSource(SOURCE_APPROACH)) {
      map.addSource(SOURCE_APPROACH, {
        type: 'geojson',
        data: { type: 'FeatureCollection', features: [] },
      })
    }

    // Calculating segments source (straight placeholder lines while routing is in progress)
    if (!map.getSource(SOURCE_CALCULATING)) {
      map.addSource(SOURCE_CALCULATING, {
        type: 'geojson',
        data: { type: 'FeatureCollection', features: [] },
      })
    }

    // Sources are now ready — sync any already-available planner data immediately.
    // This covers the case where the GeoJSON-sync effect fired before sources existed
    // (Bug 1 fix: sources created after the sync effect already ran).
    sourcesReadyRef.current = true
    pushPlannerData(map, shownRoute(plannerRef, draggedRef))

    // Calculating segments — glow + dashed line for in-progress route computations
    if (!map.getLayer(LAYER_CALCULATING_GLOW)) {
      map.addLayer({
        id: LAYER_CALCULATING_GLOW,
        type: 'line',
        source: SOURCE_CALCULATING,
        layout: { 'line-join': 'round', 'line-cap': 'round' },
        paint: {
          'line-color': '#F97316',
          'line-width': 10,
          'line-opacity': 0.15,
          'line-blur': 4,
        },
      })
    }

    if (!map.getLayer(LAYER_CALCULATING)) {
      map.addLayer({
        id: LAYER_CALCULATING,
        type: 'line',
        source: SOURCE_CALCULATING,
        layout: { 'line-join': 'round', 'line-cap': 'round' },
        paint: {
          'line-color': '#F97316',
          'line-width': 2.5,
          'line-dasharray': [2, 2],
          'line-opacity': 0.6,
        },
      })
    }

    // Routed segments — solid orange line with white casing
    if (!map.getLayer(LAYER_ROUTED)) {
      map.addLayer({
        id: LAYER_ROUTED,
        type: 'line',
        source: SOURCE_ROUTE,
        filter: ['==', ['get', 'mode'], 'routed'],
        layout: { 'line-join': 'round', 'line-cap': 'round' },
        paint: {
          'line-color': '#F97316',
          'line-width': 4,
          'line-opacity': 0.9,
        },
      })

      // White casing below the orange line
      map.addLayer(
        {
          id: LAYER_ROUTED + '-casing',
          type: 'line',
          source: SOURCE_ROUTE,
          filter: ['==', ['get', 'mode'], 'routed'],
          layout: { 'line-join': 'round', 'line-cap': 'round' },
          paint: {
            'line-color': '#FFFFFF',
            'line-width': 7,
            'line-opacity': 0.7,
          },
        },
        LAYER_ROUTED, // insert below the orange line
      )
    }

    // Offroad segments — dashed purple line
    if (!map.getLayer(LAYER_OFFROAD)) {
      map.addLayer({
        id: LAYER_OFFROAD,
        type: 'line',
        source: SOURCE_ROUTE,
        filter: ['==', ['get', 'mode'], 'offroad'],
        layout: { 'line-join': 'round', 'line-cap': 'round' },
        paint: {
          'line-color': '#A855F7',
          'line-width': 3,
          'line-dasharray': [4, 3],
          'line-opacity': 0.9,
        },
      })
    }

    // Approach lines — dashed violet, thinner than offroad
    if (!map.getLayer(LAYER_APPROACH)) {
      map.addLayer({
        id: LAYER_APPROACH,
        type: 'line',
        source: SOURCE_APPROACH,
        layout: { 'line-join': 'round', 'line-cap': 'round' },
        paint: {
          'line-color': '#A855F7',
          'line-width': 2,
          'line-dasharray': [3, 3],
          'line-opacity': 0.7,
        },
      })
    }

    // Invisible wide hit area on route line for inserting waypoints
    if (!map.getLayer(LAYER_ROUTED + '-hit')) {
      map.addLayer({
        id: LAYER_ROUTED + '-hit',
        type: 'line',
        source: SOURCE_ROUTE,
        layout: { 'line-join': 'round', 'line-cap': 'round' },
        paint: {
          'line-color': 'transparent',
          'line-width': 20,
          'line-opacity': 0,
        },
      })
    }

    // Control point circles (offroad segments — orange, smaller than waypoints)
    if (!map.getLayer(LAYER_CP_CIRCLE)) {
      map.addLayer({
        id: LAYER_CP_CIRCLE,
        type: 'circle',
        source: SOURCE_CP,
        paint: {
          'circle-radius': 5,
          'circle-color': '#F97316',
          'circle-opacity': 0.7,
          'circle-stroke-color': '#FFFFFF',
          'circle-stroke-width': 1.5,
        },
      })
    }

    // Waypoint circles
    if (!map.getLayer(LAYER_WP_CIRCLE)) {
      map.addLayer({
        id: LAYER_WP_CIRCLE,
        type: 'circle',
        source: SOURCE_WP,
        paint: {
          'circle-radius': ['get', 'size'],
          'circle-color': ['match', ['get', 'type'], 'start', '#22C55E', 'end', '#EF4444', /* via */ '#F97316'],
          'circle-stroke-color': '#FFFFFF',
          'circle-stroke-width': 2,
          'circle-opacity': 1,
        },
      })
    }

    // Highlight overlay (yellow sub-segments on hover/pin — rendered on top of route)
    if (!map.getSource(SOURCE_HIGHLIGHT)) {
      map.addSource(SOURCE_HIGHLIGHT, { type: 'geojson', data: { type: 'FeatureCollection', features: [] } })
    }
    if (!map.getLayer(LAYER_HIGHLIGHT)) {
      map.addLayer({
        id: LAYER_HIGHLIGHT,
        type: 'line',
        source: SOURCE_HIGHLIGHT,
        layout: { 'line-join': 'round', 'line-cap': 'round' },
        paint: { 'line-color': '#FACC15', 'line-width': 6, 'line-opacity': 0.9 },
      })
    }

    // Waypoint labels (A / B)
    if (!map.getLayer(LAYER_WP_LABEL)) {
      map.addLayer({
        id: LAYER_WP_LABEL,
        type: 'symbol',
        source: SOURCE_WP,
        filter: ['in', ['get', 'type'], ['literal', ['start', 'end']]],
        layout: {
          'text-field': ['get', 'label'],
          'text-size': 11,
          'text-font': ['Noto Sans Regular'],
          'text-anchor': 'center',
          'text-allow-overlap': true,
          'text-ignore-placement': true,
        },
        paint: {
          'text-color': '#FFFFFF',
          'text-halo-color': 'transparent',
          'text-halo-width': 0,
        },
      })
    }

    // Names of waypoints. Labels that would overlap appear when zooming in.
    if (!map.getLayer(LAYER_WP_NAME)) {
      map.addLayer({
        id: LAYER_WP_NAME,
        type: 'symbol',
        source: SOURCE_WP,
        filter: ['has', 'name'],
        layout: {
          'text-field': ['get', 'name'],
          'text-size': 11,
          'text-font': ['Noto Sans Regular'],
          'text-anchor': 'top',
          'text-offset': [0, 1.5],
        },
        paint: {
          'text-color': '#1a1a1a',
          'text-halo-color': '#ffffff',
          'text-halo-width': 2,
        },
      })
    }
  }, [])

  const removeLayers = useCallback((map: maplibregl.Map) => {
    const layers = [
      LAYER_HIGHLIGHT,
      LAYER_WP_NAME,
      LAYER_WP_LABEL,
      LAYER_WP_CIRCLE,
      LAYER_CP_CIRCLE,
      LAYER_ROUTED + '-hit',
      LAYER_OFFROAD,
      LAYER_APPROACH,
      LAYER_ROUTED,
      LAYER_ROUTED + '-casing',
      LAYER_CALCULATING,
      LAYER_CALCULATING_GLOW,
    ]
    for (const id of layers) {
      if (map.getLayer(id)) map.removeLayer(id)
    }
    if (map.getSource(SOURCE_ROUTE)) map.removeSource(SOURCE_ROUTE)
    if (map.getSource(SOURCE_WP)) map.removeSource(SOURCE_WP)
    if (map.getSource(SOURCE_CP)) map.removeSource(SOURCE_CP)
    if (map.getSource(SOURCE_APPROACH)) map.removeSource(SOURCE_APPROACH)
    if (map.getSource(SOURCE_CALCULATING)) map.removeSource(SOURCE_CALCULATING)
    if (map.getSource(SOURCE_HIGHLIGHT)) map.removeSource(SOURCE_HIGHLIGHT)
    sourcesReadyRef.current = false
  }, [])

  // ── Style-switch recovery: re-add layers after setStyle() wipes everything ──
  // map.setStyle() removes all custom sources/layers. The style.load handler in
  // MapPage increments styleVersion, which triggers this effect to call addLayers
  // again. addLayers is idempotent (guarded by getSource/getLayer checks) and
  // pushes the current planner data immediately from plannerRef.
  useEffect(() => {
    const map = mapRef.current
    if (!map || !active || styleVersion === 0) return
    addLayers(map)
  }, [active, styleVersion, mapRef, addLayers])

  // ── Sync GeoJSON data whenever planner state changes ──────────────────────
  // Perf (Wave 3, Fix 2): Source-Sync in 4 schmalere Effects gesplittet, damit
  // ein waypoints-Change nicht mehr cpSrc/approachSrc/routeSrc neu setzt (und
  // umgekehrt). Bug 1 fix bleibt: sourcesReadyRef guardet alle Effects, der
  // initiale Push erfolgt nach wie vor in addLayers() direkt nach Source-Anlage.
  // Hinweis: planner.isCalculating ist KEIN Dep — die calc-Source spiegelt die
  // segments/waypoints und der Animation-Loop unten reagiert separat auf
  // isCalculating.

  // 2a — Route-Linie (Routed/Offroad): segments only.
  useEffect(() => {
    const map = mapRef.current
    if (!map || !active || !sourcesReadyRef.current) return
    const src = map.getSource(SOURCE_ROUTE) as maplibregl.GeoJSONSource | undefined
    if (src) src.setData(buildRouteGeoJSON(shownRoute(plannerRef, draggedRef).segments))
  }, [active, planner.segments, mapRef])

  // 2b — Waypoint-Marker: waypoints only.
  useEffect(() => {
    const map = mapRef.current
    if (!map || !active || !sourcesReadyRef.current) return
    const src = map.getSource(SOURCE_WP) as maplibregl.GeoJSONSource | undefined
    if (src) src.setData(buildWaypointGeoJSON(shownRoute(plannerRef, draggedRef).waypoints))
  }, [active, planner.waypoints, mapRef])

  // 2c — Control-Points (offroad): segments only.
  useEffect(() => {
    const map = mapRef.current
    if (!map || !active || !sourcesReadyRef.current) return
    const src = map.getSource(SOURCE_CP) as maplibregl.GeoJSONSource | undefined
    if (src) src.setData(buildControlPointGeoJSON(shownRoute(plannerRef, draggedRef).segments))
  }, [active, planner.segments, mapRef])

  // 2d — Approach-Linien (snap > threshold): segments only.
  useEffect(() => {
    const map = mapRef.current
    if (!map || !active || !sourcesReadyRef.current) return
    const src = map.getSource(SOURCE_APPROACH) as maplibregl.GeoJSONSource | undefined
    if (src) src.setData(buildApproachGeoJSON(shownRoute(plannerRef, draggedRef).segments))
  }, [active, planner.segments, mapRef])

  // 2e — Placeholder lines while a way is calculated: both. A drag also draws
  // them with every movement.
  useEffect(() => {
    const map = mapRef.current
    if (!map || !active || !sourcesReadyRef.current) return
    const src = map.getSource(SOURCE_CALCULATING) as maplibregl.GeoJSONSource | undefined
    const { segments, waypoints } = shownRoute(plannerRef, draggedRef)
    if (src) src.setData(buildCalculatingGeoJSON(segments, waypoints))
  }, [active, planner.segments, planner.waypoints, mapRef])

  // ── Highlight overlay: yellow sub-segments on hover/pin, red warning on protected GPX edits ──
  useEffect(() => {
    const map = mapRef.current
    if (!map || !active || !sourcesReadyRef.current) return
    const src = map.getSource(SOURCE_HIGHLIGHT) as maplibregl.GeoJSONSource | undefined
    if (!src) return

    const ht = planner.highlightedType
    const hlLines = planner.highlightedLines
    src.setData(buildHighlightGeoJSON(shownRoute(plannerRef, draggedRef).segments, ht, hlLines))
    if (!ht && !hlLines?.length) return

    const hlMap = mapRef.current
    if (hlMap && hlMap.getLayer(LAYER_HIGHLIGHT)) {
      const DEFAULT_HL_COLOR = '#FACC15'
      let color = DEFAULT_HL_COLOR
      let dash: number[] | undefined
      if (hlLines?.length) {
        color = '#DC2626'
      } else if (ht?.kind === 'descriptor') {
        switch (ht.descriptorKey) {
          case 'mtb_technical':
            color = '#F59E0B'
            break
          case 'alpine_hiking':
            color = '#DC2626'
            break
          case 'exposed':
            color = '#9333EA'
            break
          case 'low_visibility':
            color = '#6B7280'
            dash = [2, 2]
            break
        }
      }
      hlMap.setPaintProperty(LAYER_HIGHLIGHT, 'line-color', color)
      // undefined unsets the property so MapLibre falls back to a solid line (NOT [1] which = dotted)
      hlMap.setPaintProperty(LAYER_HIGHLIGHT, 'line-dasharray', dash)
    }
  }, [active, planner.highlightedType, planner.highlightedLines, planner.segments])

  // ── Animation loop: pulse glow on calculating layer ──────────────────────────
  // Runs during active route calculation AND during waypoint drag (so the triangle
  // animates live while the user is dragging before mouseup triggers _calculateSegment).
  const isCalculating = planner.isCalculating ?? false
  useEffect(() => {
    const map = mapRef.current
    if (!map || !active || (!isCalculating && !isDraggingWp)) return

    let animFrame: number | null = null

    const animate = () => {
      if (!map.getLayer(LAYER_CALCULATING_GLOW) || !map.getLayer(LAYER_CALCULATING)) return
      const t = performance.now() / 1000
      // Pulse glow opacity between 0.08 and 0.25
      const glowOpacity = 0.08 + 0.17 * (0.5 + 0.5 * Math.sin(t * Math.PI * 1.5))
      map.setPaintProperty(LAYER_CALCULATING_GLOW, 'line-opacity', glowOpacity)
      // Shift dash pattern to simulate marching ants (cycle through 4 dash-phase variants)
      const phase = Math.floor(t * 6) % 4
      // Each phase shifts the dash array by 1 unit, creating a crawling effect
      const dashArrays: number[][] = [
        [2, 2],
        [1, 2, 1, 0],
        [0, 1, 2, 1],
        [0, 2, 2, 0],
      ]
      map.setPaintProperty(LAYER_CALCULATING, 'line-dasharray', dashArrays[phase])
      animFrame = requestAnimationFrame(animate)
    }

    animFrame = requestAnimationFrame(animate)

    return () => {
      if (animFrame !== null) cancelAnimationFrame(animFrame)
    }
  }, [active, isCalculating, isDraggingWp])

  /** Puts a pressed point back to its place. Tells whether there was one; releasing it then does nothing. */
  const cancelDrag = useCallback(() => dragRef.current?.cancel() ?? false, [])

  // The layers belong to the draft, even while another tool handles gestures.
  useEffect(() => {
    const map = mapRef.current
    if (!map || !active) return

    // Add layers — wait until map style is loaded
    const setupLayers = () => addLayers(map)
    if (map.isStyleLoaded()) {
      setupLayers()
    } else {
      map.once('style.load', setupLayers)
    }
    return () => {
      map.off('style.load', setupLayers)
      removeLayers(map)
    }
  }, [active, mapRef, addLayers, removeLayers])

  // ── Map interactions (click, drag, context menu) ──────────────────────────
  const interactive = active && !options.paused
  // The other tool may close while a button or finger is still down. The map
  // can then send the click or context menu to the newly attached editor.
  const awaitingPress = useRef(false)
  useLayoutEffect(() => {
    if (options.paused) awaitingPress.current = true
  }, [options.paused])

  // Release the cursor before the next tool sets its own in a layout effect.
  useLayoutEffect(() => {
    if (!interactive) return
    return () => {
      dragRef.current?.cancel()
      if (mapRef.current) mapRef.current.getCanvas().style.cursor = ''
    }
  }, [interactive, mapRef])

  useEffect(() => {
    const map = mapRef.current
    if (!map || !interactive) return

    // Set default cursor to crosshair when planner is active
    map.getCanvas().style.cursor = 'crosshair'

    // ── Hover over what can be dragged or clicked ──────────────────────────
    const hoverLayers = [LAYER_ROUTED + '-hit', LAYER_WP_CIRCLE, LAYER_CP_CIRCLE]
    const setHoverCursor = (cursor: string) => {
      if (!drag.isDragging()) map.getCanvas().style.cursor = cursor
    }
    const onEnter = () => setHoverCursor('grab')
    const onLeave = () => setHoverCursor('crosshair')
    for (const layer of hoverLayers) {
      map.on('mouseenter', layer, onEnter)
      map.on('mouseleave', layer, onLeave)
    }

    // A waypoint or control point takes precedence over the line below it.
    const isOnPoint = ({ point }: maplibregl.MapMouseEvent) =>
      nearestWaypoint(map, point, plannerRef.current.waypoints) !== null ||
      (map.getLayer(LAYER_CP_CIRCLE) !== undefined &&
        map.queryRenderedFeatures(point, { layers: [LAYER_CP_CIRCLE] }).length > 0)

    // ── Drag and click ─────────────────────────────────────────────────────
    const showDragged = () => {
      const { waypoints, segments } = shownRoute(plannerRef, draggedRef)
      if (draggedRef.current?.handle.kind === 'controlPoint') {
        push(map, SOURCE_CP, buildControlPointGeoJSON(segments))
      } else {
        push(map, SOURCE_WP, buildWaypointGeoJSON(waypoints))
        push(map, SOURCE_CALCULATING, buildCalculatingGeoJSON(segments, waypoints))
      }
    }
    const endDrag = () => {
      const dragged = draggedRef.current
      draggedRef.current = null
      setDragging(null)
      map.getCanvas().style.cursor = 'crosshair'
      return dragged
    }
    const onMouseDown = (e: maplibregl.MapMouseEvent) => {
      // A touch that ended after resuming can generate a whole mouse sequence.
      if (!drag.isFromTouch(e)) awaitingPress.current = false
    }
    const onTouchStart = (e: maplibregl.MapTouchEvent) => {
      if (e.originalEvent.targetTouches.length === 1) awaitingPress.current = false
    }
    map.on('mousedown', onMouseDown)
    map.on('touchstart', onTouchStart)
    const drag = attachPointDrag<Handle>(map, {
      canStartMouseDrag: () => !awaitingPress.current,
      onPressChange: setPressed,
      pointAt: (at, touch) => {
        const point = pointHandleAt(map, plannerRef.current, at, touch)
        if (point) return { id: point.handle, lngLat: point.lngLat }
        // On a line a finger moves the map. Close to a waypoint the mouse does so too.
        if (touch || nearestWaypoint(map, at, plannerRef.current.waypoints)) return null
        const leg = lineAt(map, plannerRef.current, at)?.leg
        if (!leg || isDrawn(leg)) return null
        return { id: { kind: 'newWaypoint', afterId: leg.from_waypoint }, lngLat: map.unproject(at) }
      },
      onDragStart: handle => {
        map.getCanvas().style.cursor = 'grabbing'
        setDragging(handle.kind)
      },
      onDrag: (handle, { lat, lng }) => {
        const isFirst = draggedRef.current === null
        draggedRef.current = { handle, latlng: [lat, normalizeLng(lng)] }
        // The leg that a new waypoint divides disappears.
        if (isFirst && handle.kind === 'newWaypoint') pushPlannerData(map, shownRoute(plannerRef, draggedRef))
        else showDragged()
      },
      onDragEnd: () => {
        const dragged = endDrag()
        if (!dragged) return
        const { handle, latlng } = dragged
        const { moveWaypoint, insertWaypoint, updateControlPoint } = plannerRef.current
        if (handle.kind === 'waypoint') moveWaypoint(handle.id, latlng)
        else if (handle.kind === 'newWaypoint') insertWaypoint(handle.afterId, latlng)
        else updateControlPoint?.(handle.key, handle.cpIndex, latlng)
        // Restore the committed route immediately if the edit awaits confirmation.
        pushPlannerData(map, plannerRef.current)
      },
      onDragCancel: () => {
        endDrag()
        pushPlannerData(map, plannerRef.current)
      },
      onClick: (e, handle) => {
        if (awaitingPress.current) return
        // A click on or close to a point adds no other one.
        const isAtPoint = handle && handle.kind !== 'newWaypoint'
        if (isPrimaryButton(e) && !isAtPoint) addPointAt(map, plannerRef.current, e)
      },
      onLongPress: (handle, { clientX: screenX, clientY: screenY }) => {
        if (handle.kind === 'waypoint') optionsRef.current.onContextMenu?.({ waypointId: handle.id, screenX, screenY })
        else if (handle.kind === 'controlPoint') plannerRef.current.removeControlPoint?.(handle.key, handle.cpIndex)
      },
    })
    dragRef.current = drag
    const opensMenu = (e: maplibregl.MapMouseEvent) => !awaitingPress.current && drag.opensMenu(e)

    // ── Right-click on control point → delete ─────────────────────────────
    const onCpContextMenu = (e: maplibregl.MapMouseEvent & { features?: maplibregl.MapGeoJSONFeature[] }) => {
      e.preventDefault()
      // A waypoint takes precedence over a control point below it, as in a drag. One close by does not.
      if (!opensMenu(e) || map.queryRenderedFeatures(e.point, { layers: [LAYER_WP_CIRCLE] }).length > 0) return
      const features = e.features ?? map.queryRenderedFeatures(e.point, { layers: [LAYER_CP_CIRCLE] })
      if (features.length === 0) return
      const props = features[0].properties
      if (!props) return

      const segFrom = props['segment_from'] as string
      const segTo = props['segment_to'] as string
      const cpIndex = props['cp_index'] as number

      plannerRef.current.removeControlPoint?.({ from: segFrom, to: segTo }, cpIndex)
    }
    map.on('contextmenu', LAYER_CP_CIRCLE, onCpContextMenu)

    // ── Right-click on route line → segment context menu (toggle offroad) ─
    const onSegmentContextMenu = (e: maplibregl.MapMouseEvent & { features?: maplibregl.MapGeoJSONFeature[] }) => {
      if (!opensMenu(e) || isOnPoint(e)) return

      const features = e.features ?? []
      if (features.length === 0) return
      const props = features[0].properties
      if (!props) return

      const segFrom = props['segment_from'] as string
      const segTo = props['segment_to'] as string
      const mode = props['mode'] as string

      e.preventDefault()

      // Close any existing popup
      segmentPopupRef.current?.remove()

      const label = mode === 'routed' ? t('mapEditor.routeEditor.drawOffroad') : t('mapEditor.routeEditor.routeOnRoads')

      const container = document.createElement('div')
      container.className = 'flex flex-col gap-1 p-1'
      const btn = document.createElement('button')
      btn.textContent = label
      btn.className =
        'text-sm px-3 py-1.5 rounded hover:bg-neutral-100 dark:hover:bg-neutral-700 text-left whitespace-nowrap cursor-pointer'
      btn.addEventListener('click', () => {
        if (dragRef.current !== drag) return
        const key = { from: segFrom, to: segTo }
        // The segment may have changed while the menu was open.
        if (mode === 'routed') plannerRef.current.makeSegmentOffroad?.(key)
        else plannerRef.current.putSegmentOnWays?.(key)
        segmentPopupRef.current?.remove()
        segmentPopupRef.current = null
      })
      container.appendChild(btn)

      const popup = new maplibregl.Popup({ closeButton: false, closeOnClick: true })
        .setLngLat(e.lngLat)
        .setDOMContent(container)
        .addTo(map)
      segmentPopupRef.current = popup
    }
    map.on('contextmenu', LAYER_ROUTED + '-hit', onSegmentContextMenu)
    map.on('contextmenu', LAYER_OFFROAD, onSegmentContextMenu)

    // ── Right-click on waypoint → context menu ─────────────────────────────
    const onContextMenu = (e: maplibregl.MapMouseEvent) => {
      const { waypoints: wps } = plannerRef.current
      const nearestWp = nearestWaypoint(map, e.point, wps)
      if (!nearestWp || !opensMenu(e)) return

      e.preventDefault()
      optionsRef.current.onContextMenu?.({
        waypointId: nearestWp.id,
        screenX: e.originalEvent.clientX,
        screenY: e.originalEvent.clientY,
      })
    }
    map.on('contextmenu', onContextMenu)

    return () => {
      map.off('mousedown', onMouseDown)
      map.off('touchstart', onTouchStart)
      drag.detach()
      dragRef.current = null
      for (const layer of hoverLayers) {
        map.off('mouseenter', layer, onEnter)
        map.off('mouseleave', layer, onLeave)
      }
      map.off('contextmenu', LAYER_CP_CIRCLE, onCpContextMenu)
      map.off('contextmenu', LAYER_ROUTED + '-hit', onSegmentContextMenu)
      map.off('contextmenu', LAYER_OFFROAD, onSegmentContextMenu)
      map.off('contextmenu', onContextMenu)
      segmentPopupRef.current?.remove()
      segmentPopupRef.current = null
    }
  }, [interactive, mapRef, t])

  return { isPressed, isDragging: dragging !== null, cancelDrag }
}
