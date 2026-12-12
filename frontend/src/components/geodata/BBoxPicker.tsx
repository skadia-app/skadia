// Rectangle picker for geodata areas: a map with the user's base layer, the
// outlines of existing areas, a draw mode, corner handles to resize, and
// numeric W/S/E/N fields kept in sync with the map. The fields are the
// keyboard alternative to drawing.
import { useEffect, useId, useMemo, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { Maximize2, Minimize2, Square, SquareDashed } from 'lucide-react'
import * as maplibregl from '@/lib/maplibre'
import 'maplibre-gl/dist/maplibre-gl.css'
import { mapRequestTransform } from '@/lib/mapRequestTransform'
import { useBaseMapStyle } from '@/hooks/useBaseMapStyle'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { localeForLanguage } from '@/i18n/languages'

export interface BBox {
  min_lon: number
  min_lat: number
  max_lon: number
  max_lat: number
}

export interface BBoxPickerProps {
  /** Current rectangle; null while none is drawn or the fields are incomplete. */
  value: BBox | null
  /**
   * Called with every rectangle the user finishes (drawing, moving, resizing, or four
   * parseable fields), also when it breaks a constraint: check it with
   * `validateBBox` before submitting. Null when the fields are incomplete or
   * not numbers.
   */
  onChange: (bbox: BBox | null) => void
  /** Outlines of existing areas, drawn for orientation. */
  areas?: { id: string; label: string; bbox: BBox }[]
  /** Setting geodata.max_bbox_sq_deg (default 25). */
  maxSqDeg: number
  disabled?: boolean
}

export type BBoxRule = 'range' | 'side' | 'area'

/** Shortest allowed side of a rectangle in degrees. */
export const BBOX_MIN_SIDE_DEG = 0.05
/** Latitude limit of rectangles (the map projection ends near ±85°). */
export const BBOX_MAX_LAT = 85
export const BBOX_MAX_LON = 180
// Tolerance for float noise in differences such as 11.30 − 11.25.
const EPSILON = 1e-9
// Decimals kept for coordinates taken from the map (about 100 m).
const DRAW_DECIMALS = 3

/**
 * Checks a rectangle against the rules the server applies (error code
 * `bbox_invalid` with the same `rule`): `range` = coordinates outside
 * −180…180 / −85…85 or min not below max, `side` = a side shorter than
 * 0.05°, `area` = larger than `maxSqDeg` square degrees.
 */
export function validateBBox(b: BBox, maxSqDeg: number): { rule: BBoxRule; max_sq_deg?: number } | null {
  const { min_lon, min_lat, max_lon, max_lat } = b
  if (![min_lon, min_lat, max_lon, max_lat].every(Number.isFinite)) return { rule: 'range' }
  if (
    min_lon < -BBOX_MAX_LON ||
    max_lon > BBOX_MAX_LON ||
    min_lat < -BBOX_MAX_LAT ||
    max_lat > BBOX_MAX_LAT ||
    min_lon >= max_lon ||
    min_lat >= max_lat
  ) {
    return { rule: 'range' }
  }
  if (max_lon - min_lon < BBOX_MIN_SIDE_DEG - EPSILON || max_lat - min_lat < BBOX_MIN_SIDE_DEG - EPSILON) {
    return { rule: 'side' }
  }
  if (bboxAreaSqDeg(b) > maxSqDeg + EPSILON) return { rule: 'area', max_sq_deg: maxSqDeg }
  return null
}

/** Area of a rectangle in square degrees (width × height in degrees). */
export function bboxAreaSqDeg(b: BBox): number {
  return (b.max_lon - b.min_lon) * (b.max_lat - b.min_lat)
}

// Float noise (47.1 − 0.2 = 46.9000…01) must not move a coordinate by a step.
const scaled = (n: number) => Math.round(n * 10 ** DRAW_DECIMALS * 1e6) / 1e6
/** Rounds a coordinate down to the decimals of drawn rectangles. */
export const floorCoordinate = (n: number) => Math.floor(scaled(n)) / 10 ** DRAW_DECIMALS
/** Rounds a coordinate up to the decimals of drawn rectangles. */
export const ceilCoordinate = (n: number) => Math.ceil(scaled(n)) / 10 ** DRAW_DECIMALS

const floorTo = (n: number, decimals: number) => Math.floor(n * 10 ** decimals) / 10 ** decimals
const roundTo = (n: number, decimals: number) => Math.round(n * 10 ** decimals) / 10 ** decimals

/**
 * Fits a rectangle into the rules of `validateBBox`: cut to the coordinate
 * range, then, when larger than `maxSqDeg`, shrunk around its centre (a side
 * that fits is kept, otherwise a square). Null when nothing of the rectangle
 * lies in the range. The result can still break the `side` rule.
 */
export function clampBBox(b: BBox, maxSqDeg: number): BBox | null {
  const r: BBox = {
    min_lon: Math.max(b.min_lon, -BBOX_MAX_LON),
    min_lat: Math.max(b.min_lat, -BBOX_MAX_LAT),
    max_lon: Math.min(b.max_lon, BBOX_MAX_LON),
    max_lat: Math.min(b.max_lat, BBOX_MAX_LAT),
  }
  if (![r.min_lon, r.min_lat, r.max_lon, r.max_lat].every(Number.isFinite)) return null
  if (r.min_lon >= r.max_lon || r.min_lat >= r.max_lat) return null
  if (!(maxSqDeg > 0) || bboxAreaSqDeg(r) <= maxSqDeg + EPSILON) return r
  const w = r.max_lon - r.min_lon
  const h = r.max_lat - r.min_lat
  const side = Math.sqrt(maxSqDeg)
  let nw = side
  let nh = side
  if (w <= side) {
    nw = w
    nh = maxSqDeg / w
  } else if (h <= side) {
    nh = h
    nw = maxSqDeg / h
  }
  nw = floorTo(nw, DRAW_DECIMALS)
  nh = floorTo(nh, DRAW_DECIMALS)
  // Centred inside the cut rectangle, so it stays in the range.
  const min_lon = Math.max(r.min_lon, roundTo((r.min_lon + r.max_lon - nw) / 2, DRAW_DECIMALS))
  const min_lat = Math.max(r.min_lat, roundTo((r.min_lat + r.max_lat - nh) / 2, DRAW_DECIMALS))
  return {
    min_lon,
    min_lat,
    max_lon: Math.min(r.max_lon, roundTo(min_lon + nw, DRAW_DECIMALS)),
    max_lat: Math.min(r.max_lat, roundTo(min_lat + nh, DRAW_DECIMALS)),
  }
}

/**
 * Parses a coordinate typed in any UI language: comma or point as decimal
 * separator, optional leading minus (also U+2212), no grouping. Returns null
 * for anything else.
 */
export function parseCoordinate(text: string): number | null {
  const s = text.trim().replace(/^−/, '-')
  if (!/^[-+]?(\d+([.,]\d*)?|[.,]\d+)$/.test(s)) return null
  const n = Number(s.replace(',', '.'))
  return Number.isFinite(n) ? n : null
}

/** Formats a coordinate for the fields in the given locale, without grouping. */
export function formatCoordinate(n: number, locale: string): string {
  return new Intl.NumberFormat(locale, { maximumFractionDigits: 4, useGrouping: false }).format(n)
}

type Field = 'w' | 's' | 'e' | 'n'
type Drafts = Record<Field, string>
type Corner = 'sw' | 'se' | 'ne' | 'nw'

const FIELDS: Field[] = ['w', 's', 'e', 'n']
const EMPTY_DRAFTS: Drafts = { w: '', s: '', e: '', n: '' }

function toDrafts(b: BBox | null, locale: string): Drafts {
  if (!b) return EMPTY_DRAFTS
  return {
    w: formatCoordinate(b.min_lon, locale),
    s: formatCoordinate(b.min_lat, locale),
    e: formatCoordinate(b.max_lon, locale),
    n: formatCoordinate(b.max_lat, locale),
  }
}

export function sameBBox(a: BBox | null | undefined, b: BBox | null | undefined): boolean {
  if (!a || !b) return a === b
  return a.min_lon === b.min_lon && a.min_lat === b.min_lat && a.max_lon === b.max_lon && a.max_lat === b.max_lat
}

function round(n: number): number {
  const f = 10 ** DRAW_DECIMALS
  return Math.round(n * f) / f
}

function clamp(n: number, limit: number): number {
  return Math.min(limit, Math.max(-limit, n))
}

/** Rectangle spanned by two map points, clamped to the allowed range. */
function spanned(a: [number, number], b: [number, number]): BBox {
  const lon1 = round(clamp(a[0], BBOX_MAX_LON))
  const lon2 = round(clamp(b[0], BBOX_MAX_LON))
  const lat1 = round(clamp(a[1], BBOX_MAX_LAT))
  const lat2 = round(clamp(b[1], BBOX_MAX_LAT))
  return {
    min_lon: Math.min(lon1, lon2),
    min_lat: Math.min(lat1, lat2),
    max_lon: Math.max(lon1, lon2),
    max_lat: Math.max(lat1, lat2),
  }
}

// Translate the original edges by one common offset per axis. Rounding
// each edge separately could change the size of a hand-entered rectangle.
function translateBBox(b: BBox, dx: number, dy: number): BBox {
  const x = Math.max(-BBOX_MAX_LON - b.min_lon, Math.min(BBOX_MAX_LON - b.max_lon, dx))
  const y = Math.max(-BBOX_MAX_LAT - b.min_lat, Math.min(BBOX_MAX_LAT - b.max_lat, dy))
  return {
    min_lon: clamp(roundTo(b.min_lon + x, 12), BBOX_MAX_LON),
    max_lon: clamp(roundTo(b.max_lon + x, 12), BBOX_MAX_LON),
    min_lat: clamp(roundTo(b.min_lat + y, 12), BBOX_MAX_LAT),
    max_lat: clamp(roundTo(b.max_lat + y, 12), BBOX_MAX_LAT),
  }
}

function cornerPoint(b: BBox, c: Corner): [number, number] {
  switch (c) {
    case 'sw':
      return [b.min_lon, b.min_lat]
    case 'se':
      return [b.max_lon, b.min_lat]
    case 'ne':
      return [b.max_lon, b.max_lat]
    case 'nw':
      return [b.min_lon, b.max_lat]
  }
}

const OPPOSITE: Record<Corner, Corner> = { sw: 'ne', se: 'nw', ne: 'sw', nw: 'se' }

function isCorner(v: unknown): v is Corner {
  return v === 'sw' || v === 'se' || v === 'ne' || v === 'nw'
}

function rectFeature(b: BBox, properties: Record<string, string> = {}): GeoJSON.Feature<GeoJSON.Polygon> {
  return {
    type: 'Feature',
    properties,
    geometry: {
      type: 'Polygon',
      coordinates: [
        [
          [b.min_lon, b.min_lat],
          [b.max_lon, b.min_lat],
          [b.max_lon, b.max_lat],
          [b.min_lon, b.max_lat],
          [b.min_lon, b.min_lat],
        ],
      ],
    },
  }
}

function selectionData(b: BBox | null): GeoJSON.FeatureCollection {
  return { type: 'FeatureCollection', features: b ? [rectFeature(b)] : [] }
}

function handleData(b: BBox | null, show: boolean): GeoJSON.FeatureCollection {
  if (!b || !show) return { type: 'FeatureCollection', features: [] }
  return {
    type: 'FeatureCollection',
    features: (['sw', 'se', 'ne', 'nw'] as Corner[]).map(c => ({
      type: 'Feature' as const,
      properties: { corner: c },
      geometry: { type: 'Point' as const, coordinates: cornerPoint(b, c) },
    })),
  }
}

function areaData(areas: BBoxPickerProps['areas']): GeoJSON.FeatureCollection {
  return {
    type: 'FeatureCollection',
    features: (areas ?? []).map(a => rectFeature(a.bbox, { id: a.id, label: a.label })),
  }
}

const SRC_AREAS = 'bbox-picker-areas'
const SRC_SELECTION = 'bbox-picker-selection'
const SRC_HANDLES = 'bbox-picker-handles'
const LAYER_AREAS = 'bbox-picker-areas-line'
const LAYER_SELECTION_FILL = 'bbox-picker-selection-fill'
const LAYER_SELECTION_LINE = 'bbox-picker-selection-line'
const LAYER_HANDLES = 'bbox-picker-handles-circle'
const SELECTION_COLOR = '#F97316'
const AREA_COLOR = '#6B7280'

function setData(map: maplibregl.Map, id: string, data: GeoJSON.FeatureCollection) {
  const src = map.getSource(id) as maplibregl.GeoJSONSource | undefined
  src?.setData(data)
}

function fitTo(map: maplibregl.Map, b: BBox, animate: boolean) {
  map.fitBounds(
    [
      [b.min_lon, b.min_lat],
      [b.max_lon, b.max_lat],
    ],
    { padding: 40, animate, maxZoom: 12 },
  )
}

function unionOf(boxes: BBox[]): BBox | null {
  if (boxes.length === 0) return null
  return boxes.reduce((u, b) => ({
    min_lon: Math.min(u.min_lon, b.min_lon),
    min_lat: Math.min(u.min_lat, b.min_lat),
    max_lon: Math.max(u.max_lon, b.max_lon),
    max_lat: Math.max(u.max_lat, b.max_lat),
  }))
}

const inputClass =
  'w-full rounded-md border bg-white dark:bg-neutral-900 px-2 py-1 text-sm tabular-nums text-neutral-900 dark:text-neutral-100 disabled:opacity-50 disabled:cursor-not-allowed'
const inputOkClass = 'border-neutral-300 dark:border-neutral-700'
const inputErrClass = 'border-red-500 dark:border-red-500'

// Focusable elements of the fullscreen map, for the Tab loop.
const FOCUSABLE = 'button:not([disabled]), [tabindex]:not([tabindex="-1"])'

export default function BBoxPicker({ value, onChange, areas, maxSqDeg, disabled = false }: BBoxPickerProps) {
  const { t, i18n } = useTranslation()
  const locale = localeForLanguage(supportedLanguageFrom(i18n.language))
  const baseId = useId()
  const messageId = `${baseId}-message`

  // ── Fields ────────────────────────────────────────────────────────────────
  // The fields keep the typed text; they are rewritten from `value` only when
  // the value comes from elsewhere (map, parent) or the language changes, so
  // half-typed input such as "11," survives the round trip through the parent.
  const [drafts, setDrafts] = useState<Drafts>(() => toDrafts(value, locale))
  const [emitted, setEmitted] = useState<BBox | null>(value)
  const [syncedValue, setSyncedValue] = useState<BBox | null>(value)
  const [syncedLocale, setSyncedLocale] = useState(locale)
  if (!sameBBox(value, syncedValue) || locale !== syncedLocale) {
    setSyncedValue(value)
    setSyncedLocale(locale)
    if (locale !== syncedLocale || !sameBBox(value, emitted)) {
      setDrafts(toDrafts(value, locale))
      setEmitted(value)
    }
  }

  const parsed = useMemo(() => {
    const out: Partial<Record<Field, number | null>> = {}
    for (const f of FIELDS) out[f] = drafts[f].trim() === '' ? undefined : parseCoordinate(drafts[f])
    return out
  }, [drafts])

  const emit = (b: BBox | null) => {
    setEmitted(b)
    onChange(b)
  }

  const onFieldChange = (field: Field, text: string) => {
    const next = { ...drafts, [field]: text }
    setDrafts(next)
    const nums = FIELDS.map(f => (next[f].trim() === '' ? null : parseCoordinate(next[f])))
    if (nums.every((n): n is number => n !== null)) {
      const [w, s, e, n] = nums
      emit({ min_lon: w, min_lat: s, max_lon: e, max_lat: n })
    } else if (value !== null) {
      emit(null)
    }
  }

  // ── Map ───────────────────────────────────────────────────────────────────
  const { style: resolvedStyle, styleKey: resolvedStyleKey } = useBaseMapStyle()
  const resolvedStyleRef = useRef(resolvedStyle)
  const resolvedStyleKeyRef = useRef(resolvedStyleKey)
  resolvedStyleRef.current = resolvedStyle
  resolvedStyleKeyRef.current = resolvedStyleKey
  const hasStyle = resolvedStyle !== null
  const appliedStyleKeyRef = useRef<string | null>(null)
  const containerRef = useRef<HTMLDivElement>(null)
  const mapRef = useRef<maplibregl.Map | null>(null)
  const [mapFailed, setMapFailed] = useState(false)
  const [drawMode, setDrawMode] = useState(false)
  const [hoveredArea, setHoveredArea] = useState<string | null>(null)
  const [fullscreen, setFullscreen] = useState(false)
  const mapBoxRef = useRef<HTMLDivElement>(null)
  const fullscreenToggleRef = useRef<HTMLButtonElement>(null)

  // Map event handlers are registered once; they read the latest props here.
  const valueRef = useRef(value)
  const areasRef = useRef(areas)
  const disabledRef = useRef(disabled)
  const maxSqDegRef = useRef(maxSqDeg)
  const cancelDragRef = useRef<(() => void) | null>(null)
  const drawModeRef = useRef(drawMode)
  const emitRef = useRef(emit)
  // Rectangle the map was last fitted to or drawn as: typing the same one again does not move the map.
  const lastFittedRef = useRef<BBox | null>(null)
  const setDraftsFromMapRef = useRef((b: BBox | null) => setDrafts(toDrafts(b, locale)))
  valueRef.current = value
  areasRef.current = areas
  disabledRef.current = disabled
  maxSqDegRef.current = maxSqDeg
  drawModeRef.current = drawMode
  emitRef.current = emit
  setDraftsFromMapRef.current = (b: BBox | null) => setDrafts(toDrafts(b, locale))

  useEffect(() => {
    const el = containerRef.current
    const initStyle = resolvedStyleRef.current
    if (!el || mapRef.current || !initStyle) return
    appliedStyleKeyRef.current = resolvedStyleKeyRef.current

    let map: maplibregl.Map
    try {
      map = new maplibregl.Map({
        container: el,
        style: initStyle,
        center: [0, 30],
        zoom: 1,
        renderWorldCopies: false,
        attributionControl: { compact: true },
        transformRequest: mapRequestTransform,
      })
    } catch {
      // No WebGL (old browser, test environment): the fields still work.
      setMapFailed(true)
      return
    }
    mapRef.current = map

    const initial = valueRef.current ?? unionOf((areasRef.current ?? []).map(a => a.bbox))
    if (initial) fitTo(map, initial, false)
    lastFittedRef.current = valueRef.current
    // The container may still be laid out at its final size only after the
    // first load (dialog opening); refit a prefilled rectangle then, unless a
    // newer one was fitted or drawn in the meantime.
    const prefilled = valueRef.current
    map.once('load', () => {
      if (prefilled && sameBBox(lastFittedRef.current, prefilled)) {
        map.resize()
        fitTo(map, prefilled, false)
      }
    })

    const addOverlays = () => {
      if (!map.getSource(SRC_AREAS)) map.addSource(SRC_AREAS, { type: 'geojson', data: areaData(areasRef.current) })
      if (!map.getSource(SRC_SELECTION))
        map.addSource(SRC_SELECTION, { type: 'geojson', data: selectionData(valueRef.current) })
      if (!map.getSource(SRC_HANDLES))
        map.addSource(SRC_HANDLES, {
          type: 'geojson',
          data: handleData(valueRef.current, !disabledRef.current),
        })
      if (!map.getLayer(LAYER_AREAS))
        map.addLayer({
          id: LAYER_AREAS,
          type: 'line',
          source: SRC_AREAS,
          paint: { 'line-color': AREA_COLOR, 'line-width': 1.5, 'line-dasharray': [3, 2] },
        })
      if (!map.getLayer(LAYER_SELECTION_FILL))
        map.addLayer({
          id: LAYER_SELECTION_FILL,
          type: 'fill',
          source: SRC_SELECTION,
          paint: { 'fill-color': SELECTION_COLOR, 'fill-opacity': 0.15 },
        })
      if (!map.getLayer(LAYER_SELECTION_LINE))
        map.addLayer({
          id: LAYER_SELECTION_LINE,
          type: 'line',
          source: SRC_SELECTION,
          paint: { 'line-color': SELECTION_COLOR, 'line-width': 2 },
        })
      if (!map.getLayer(LAYER_HANDLES))
        map.addLayer({
          id: LAYER_HANDLES,
          type: 'circle',
          source: SRC_HANDLES,
          paint: {
            'circle-radius': 6,
            'circle-color': '#ffffff',
            'circle-stroke-color': SELECTION_COLOR,
            'circle-stroke-width': 2,
          },
        })
    }
    map.on('style.load', addOverlays)
    map.on('load', addOverlays)

    // Draw and resize use the fixed corner as their anchor. Moving uses the
    // grabbed point and original edges, never an accumulated screen delta.
    let drag: { anchor: [number, number]; moving?: BBox; current: BBox | null } | null = null
    const setCursor = (c: string) => {
      const canvas = map.getCanvas?.()
      if (canvas) canvas.style.cursor = c
    }
    const show = (b: BBox | null) => {
      setData(map, SRC_SELECTION, selectionData(b))
      setData(map, SRC_HANDLES, handleData(b, !disabledRef.current))
      setDraftsFromMapRef.current(b)
    }
    const startDrag = (anchor: [number, number], moving?: BBox) => {
      drag = { anchor, moving, current: null }
      map.dragPan.disable()
      if (moving) setCursor('move')
      window.addEventListener('mouseup', endDrag)
      window.addEventListener('blur', cancelDrag)
      window.addEventListener('keydown', escapeDrag, true)
    }
    function detachDrag() {
      drag = null
      window.removeEventListener('mouseup', endDrag)
      window.removeEventListener('blur', cancelDrag)
      window.removeEventListener('keydown', escapeDrag, true)
    }
    function escapeDrag(e: KeyboardEvent) {
      if (e.key !== 'Escape') return
      e.stopPropagation()
      e.preventDefault()
      cancelDrag()
    }
    function cancelDrag() {
      if (!drag) return
      detachDrag()
      show(valueRef.current)
      setDrawMode(false)
      map.dragPan.enable()
      setCursor('')
    }
    cancelDragRef.current = cancelDrag
    function endDrag() {
      if (!drag) return
      const { moving, current: b } = drag
      if (disabledRef.current || (moving && b && validateBBox(b, maxSqDegRef.current))) {
        cancelDrag()
        return
      }
      detachDrag()
      if (b && b.min_lon < b.max_lon && b.min_lat < b.max_lat) {
        lastFittedRef.current = b
        emitRef.current(b)
        setDrawMode(false)
        map.dragPan.enable()
        setCursor('')
        return
      }
      // A click without dragging leaves the previous rectangle in place.
      show(valueRef.current)
      if (!drawModeRef.current) map.dragPan.enable()
    }
    type DragEvent = maplibregl.MapMouseEvent | maplibregl.MapTouchEvent
    const primary = (e: DragEvent) =>
      !e.originalEvent ||
      ('touches' in e.originalEvent ? e.originalEvent.touches.length === 1 : e.originalEvent.button === 0)
    const onDown = (e: DragEvent) => {
      if (!primary(e)) {
        if (drag && 'touches' in e.originalEvent) cancelDrag()
        return
      }
      if (disabledRef.current || !drawModeRef.current || drag) return
      e.preventDefault()
      startDrag([e.lngLat.lng, e.lngLat.lat])
    }
    const onHandleDown = (e: maplibregl.MapLayerMouseEvent | maplibregl.MapLayerTouchEvent) => {
      const corner = e.features?.[0]?.properties?.corner
      const b = valueRef.current
      if (disabledRef.current || drawModeRef.current || drag || !b || !isCorner(corner) || !primary(e)) return
      e.preventDefault()
      startDrag(cornerPoint(b, OPPOSITE[corner]))
    }
    const onInteriorDown = (e: DragEvent) => {
      const b = valueRef.current
      if (
        disabledRef.current ||
        drawModeRef.current ||
        drag ||
        !b ||
        !primary(e) ||
        validateBBox(b, maxSqDegRef.current)
      )
        return
      e.preventDefault()
      startDrag([e.lngLat.lng, e.lngLat.lat], b)
    }
    const onMove = (e: DragEvent) => {
      if (!drag) return
      if (e.originalEvent && 'touches' in e.originalEvent && e.originalEvent.touches.length !== 1) {
        cancelDrag()
        return
      }
      const { lng, lat } = e.lngLat
      const { anchor, moving } = drag
      drag.current = moving ? translateBBox(moving, lng - anchor[0], lat - anchor[1]) : spanned(anchor, [lng, lat])
      show(drag.current)
    }

    map.on('mousedown', onDown)
    map.on('touchstart', onDown)
    // The handle listener claims the drag first where the layers overlap.
    map.on('mousedown', LAYER_HANDLES, onHandleDown)
    map.on('touchstart', LAYER_HANDLES, onHandleDown)
    map.on('mousedown', LAYER_SELECTION_FILL, onInteriorDown)
    map.on('touchstart', LAYER_SELECTION_FILL, onInteriorDown)
    map.on('mousemove', onMove)
    map.on('touchmove', onMove)
    map.on('mouseup', endDrag)
    map.on('touchend', endDrag)
    map.on('touchcancel', cancelDrag)
    for (const layer of [LAYER_HANDLES, LAYER_SELECTION_FILL]) {
      map.on('mouseenter', layer, () => {
        if (!disabledRef.current && !drawModeRef.current) setCursor('move')
      })
      map.on('mouseleave', layer, () => {
        if (!drag) setCursor(drawModeRef.current ? 'crosshair' : '')
      })
    }
    map.on('mousemove', LAYER_AREAS, (e: maplibregl.MapLayerMouseEvent) => {
      const label = e.features?.[0]?.properties?.label
      setHoveredArea(typeof label === 'string' ? label : null)
    })
    map.on('mouseleave', LAYER_AREAS, () => setHoveredArea(null))

    return () => {
      detachDrag()
      cancelDragRef.current = null
      map.remove()
      mapRef.current = null
    }
  }, [hasStyle])

  // Theme or base layer switch: setStyle wipes the overlays, style.load re-adds them.
  useEffect(() => {
    const map = mapRef.current
    if (!map || !resolvedStyle || !resolvedStyleKey || appliedStyleKeyRef.current === resolvedStyleKey) return
    appliedStyleKeyRef.current = resolvedStyleKey
    cancelDragRef.current?.()
    map.setStyle(resolvedStyle)
  }, [resolvedStyle, resolvedStyleKey])

  useEffect(() => {
    const map = mapRef.current
    if (!map) return
    setData(map, SRC_SELECTION, selectionData(value))
    setData(map, SRC_HANDLES, handleData(value, !disabled))
  }, [value, disabled])

  useEffect(() => {
    const map = mapRef.current
    if (map) setData(map, SRC_AREAS, areaData(areas))
  }, [areas])

  // Draw mode owns the mouse drag: panning is off while it is on.
  useEffect(() => {
    const map = mapRef.current
    if (!map) return
    if (drawMode) map.dragPan.disable()
    else map.dragPan.enable()
    const canvas = map.getCanvas?.()
    if (canvas) canvas.style.cursor = drawMode ? 'crosshair' : ''
  }, [drawMode])

  useEffect(() => {
    if (disabled) {
      cancelDragRef.current?.()
      setDrawMode(false)
    }
  }, [disabled])

  // The map box changes size with fullscreen: the map takes the new size.
  const wasFullscreenRef = useRef(false)
  useEffect(() => {
    cancelDragRef.current?.()
    mapRef.current?.resize()
    // The toggle takes the focus back when fullscreen ends (also after Escape).
    if (wasFullscreenRef.current && !fullscreen) fullscreenToggleRef.current?.focus()
    wasFullscreenRef.current = fullscreen
  }, [fullscreen])

  // Escape ends fullscreen and nothing else: the dialog around the picker
  // must not see it, so it is taken before any other handler.
  useEffect(() => {
    if (!fullscreen) return
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key !== 'Escape') return
      e.stopPropagation()
      e.preventDefault()
      setFullscreen(false)
    }
    document.addEventListener('keydown', onKeyDown, true)
    return () => document.removeEventListener('keydown', onKeyDown, true)
  }, [fullscreen])

  // The dialog around the picker keeps Tab inside the dialog, which would
  // reach the fields behind the fullscreen map; Tab loops over the map box.
  const onFullscreenKeyDown = (e: React.KeyboardEvent<HTMLDivElement>) => {
    if (!fullscreen || e.key !== 'Tab') return
    e.stopPropagation()
    const items = Array.from(mapBoxRef.current?.querySelectorAll<HTMLElement>(FOCUSABLE) ?? [])
    if (items.length === 0) return
    const first = items[0]
    const last = items[items.length - 1]
    if (e.shiftKey && document.activeElement === first) {
      e.preventDefault()
      last.focus()
    } else if (!e.shiftKey && document.activeElement === last) {
      e.preventDefault()
      first.focus()
    }
  }

  /** Commit of typed coordinates (blur or Enter): fit the map to a usable rectangle. */
  const revealValue = () => {
    const map = mapRef.current
    if (!map || !value || validateBBox(value, Number.POSITIVE_INFINITY)?.rule === 'range') return
    if (sameBBox(lastFittedRef.current, value)) return
    lastFittedRef.current = value
    const reduceMotion = window.matchMedia?.('(prefers-reduced-motion: reduce)').matches ?? false
    fitTo(map, value, !reduceMotion)
  }

  // ── Messages ──────────────────────────────────────────────────────────────
  const fmt = (n: number, digits = 2) => new Intl.NumberFormat(locale, { maximumFractionDigits: digits }).format(n)
  // Small rectangles would round to "0" with one decimal; keep two significant digits below 1.
  const fmtSize = (n: number) =>
    n > 0 && n < 1 ? new Intl.NumberFormat(locale, { maximumSignificantDigits: 2 }).format(n) : fmt(n, 1)
  const badFields = FIELDS.filter(f => parsed[f] === null)
  const filled = FIELDS.filter(f => parsed[f] !== undefined).length
  const violation = value ? validateBBox(value, maxSqDeg) : null

  let message: string | null = null
  if (badFields.length > 0) {
    message = t('geodata.bboxPicker.errors.number', { example: formatCoordinate(11.3, locale) })
  } else if (filled > 0 && filled < 4) {
    message = t('geodata.bboxPicker.errors.incomplete')
  } else if (violation?.rule === 'range') {
    message = t('geodata.bboxPicker.errors.range', {
      lon: fmt(BBOX_MAX_LON),
      lat: fmt(BBOX_MAX_LAT),
    })
  } else if (violation?.rule === 'side') {
    message = t('geodata.bboxPicker.errors.side', { min: fmt(BBOX_MIN_SIDE_DEG) })
  } else if (violation?.rule === 'area' && value) {
    message = t('geodata.bboxPicker.errors.area', {
      area: fmt(bboxAreaSqDeg(value), 1),
      max: fmt(maxSqDeg, 1),
    })
  }

  const fieldInvalid = (f: Field) =>
    parsed[f] === null || (violation !== null && badFields.length === 0 && filled === 4)

  const fieldLabels: Record<Field, { short: string; long: string }> = {
    w: { short: t('geodata.bboxPicker.westShort'), long: t('geodata.bboxPicker.west') },
    s: { short: t('geodata.bboxPicker.southShort'), long: t('geodata.bboxPicker.south') },
    e: { short: t('geodata.bboxPicker.eastShort'), long: t('geodata.bboxPicker.east') },
    n: { short: t('geodata.bboxPicker.northShort'), long: t('geodata.bboxPicker.north') },
  }

  return (
    <div className="flex flex-col gap-2" data-testid="bbox-picker">
      <div
        ref={mapBoxRef}
        onKeyDown={onFullscreenKeyDown}
        role={fullscreen ? 'dialog' : undefined}
        aria-modal={fullscreen || undefined}
        aria-label={fullscreen ? t('geodata.bboxPicker.fullscreenLabel') : undefined}
        className={
          fullscreen
            ? 'fixed inset-0 z-20 overflow-hidden bg-neutral-100 dark:bg-neutral-800'
            : 'relative h-72 sm:h-80 overflow-hidden rounded-md border border-neutral-300 dark:border-neutral-700 bg-neutral-100 dark:bg-neutral-800'
        }
      >
        <div ref={containerRef} className="h-full w-full" role="region" aria-label={t('geodata.bboxPicker.mapLabel')} />
        {(!hasStyle || mapFailed) && (
          <div className="absolute inset-0 flex items-center justify-center p-4 text-center text-sm text-neutral-500 dark:text-neutral-400">
            {mapFailed ? t('geodata.bboxPicker.mapUnavailable') : t('geodata.bboxPicker.mapLoading')}
          </div>
        )}
        {hasStyle && !mapFailed && (
          <div className="absolute left-2 top-2 flex flex-col items-start gap-1">
            <button
              type="button"
              onClick={() => {
                cancelDragRef.current?.()
                setDrawMode(!drawMode)
              }}
              disabled={disabled}
              aria-pressed={drawMode}
              className={`inline-flex items-center gap-1.5 rounded-md border px-2.5 py-1 text-xs font-medium shadow-sm cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed ${
                drawMode
                  ? 'border-accent-DEFAULT bg-accent-DEFAULT text-white'
                  : 'border-neutral-300 dark:border-neutral-700 bg-white dark:bg-neutral-900 text-neutral-700 dark:text-neutral-200 hover:bg-neutral-100 dark:hover:bg-neutral-800'
              }`}
            >
              {drawMode ? <SquareDashed className="h-3.5 w-3.5" /> : <Square className="h-3.5 w-3.5" />}
              {t('geodata.bboxPicker.draw')}
            </button>
            {drawMode && (
              <span className="rounded bg-white/90 dark:bg-neutral-900/90 px-2 py-0.5 text-xs text-neutral-700 dark:text-neutral-200">
                {t('geodata.bboxPicker.drawHint')}
              </span>
            )}
          </div>
        )}
        {hasStyle && !mapFailed && (
          <button
            ref={fullscreenToggleRef}
            type="button"
            onClick={() => setFullscreen(f => !f)}
            aria-pressed={fullscreen}
            aria-label={t(fullscreen ? 'geodata.bboxPicker.fullscreenExit' : 'geodata.bboxPicker.fullscreenEnter')}
            title={t(fullscreen ? 'geodata.bboxPicker.fullscreenExit' : 'geodata.bboxPicker.fullscreenEnter')}
            className="absolute right-2 top-2 inline-flex h-7 w-7 items-center justify-center rounded-md border border-neutral-300 dark:border-neutral-700 bg-white dark:bg-neutral-900 text-neutral-700 dark:text-neutral-200 shadow-sm hover:bg-neutral-100 dark:hover:bg-neutral-800 cursor-pointer"
          >
            {fullscreen ? <Minimize2 className="h-3.5 w-3.5" /> : <Maximize2 className="h-3.5 w-3.5" />}
          </button>
        )}
        {(hoveredArea || fullscreen) && (
          <div className="pointer-events-none absolute bottom-2 left-2 flex flex-col items-start gap-1">
            {fullscreen && (
              // The fields are behind the map: the size and the rule it breaks stay in view.
              <span className="rounded bg-white/90 dark:bg-neutral-900/90 px-2 py-0.5 text-xs text-neutral-700 dark:text-neutral-200">
                {message ??
                  (value
                    ? t('geodata.bboxPicker.size', { area: fmtSize(bboxAreaSqDeg(value)), max: fmt(maxSqDeg, 1) })
                    : t('geodata.bboxPicker.empty'))}
              </span>
            )}
            {hoveredArea && (
              <span className="rounded bg-white/90 dark:bg-neutral-900/90 px-2 py-0.5 text-xs text-neutral-700 dark:text-neutral-200">
                {t('geodata.bboxPicker.existingArea', { label: hoveredArea })}
              </span>
            )}
          </div>
        )}
      </div>

      <fieldset disabled={disabled} className="min-w-0">
        <legend className="mb-1 text-xs text-neutral-500 dark:text-neutral-400">
          {t('geodata.bboxPicker.fieldsLegend')}
        </legend>
        <div className="grid grid-cols-2 gap-2 sm:grid-cols-4">
          {FIELDS.map(f => {
            const id = `${baseId}-${f}`
            const invalid = fieldInvalid(f)
            return (
              <div key={f} className="flex items-center gap-1.5">
                <label
                  htmlFor={id}
                  className="w-4 shrink-0 text-xs font-semibold text-neutral-600 dark:text-neutral-300"
                >
                  <span aria-hidden="true">{fieldLabels[f].short}</span>
                  <span className="sr-only">{fieldLabels[f].long}</span>
                </label>
                <input
                  id={id}
                  type="text"
                  inputMode="decimal"
                  autoComplete="off"
                  spellCheck={false}
                  value={drafts[f]}
                  onChange={e => onFieldChange(f, e.target.value)}
                  onBlur={revealValue}
                  onKeyDown={e => {
                    if (e.key === 'Enter') revealValue()
                  }}
                  aria-invalid={invalid || undefined}
                  aria-describedby={message ? messageId : undefined}
                  className={`${inputClass} ${invalid ? inputErrClass : inputOkClass}`}
                />
              </div>
            )
          })}
        </div>
      </fieldset>

      <div id={messageId} aria-live="polite" className="min-h-[1.25rem] text-xs">
        {message ? (
          <span className="text-red-600 dark:text-red-400">{message}</span>
        ) : value ? (
          <span className="text-neutral-500 dark:text-neutral-400">
            {t('geodata.bboxPicker.size', { area: fmtSize(bboxAreaSqDeg(value)), max: fmt(maxSqDeg, 1) })}
          </span>
        ) : (
          <span className="text-neutral-500 dark:text-neutral-400">{t('geodata.bboxPicker.empty')}</span>
        )}
      </div>
    </div>
  )
}
