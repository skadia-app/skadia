// How the map draws notices about closed trails: which of them apply now or
// soon, their lines, areas and symbols.
import type * as maplibregl from 'maplibre-gl'
import type { GeoNotice, NoticeSourceStatus } from '@/api/geoNotices'
import { fmtDate } from '@/lib/format'
import { escapeHtml } from '@/lib/html'
import { overlayPrefix } from '@/lib/mapOverlay'
import { canvasSummitMarkerRasteriser, SUMMIT_MARKER_PIXEL_RATIO, SUMMIT_MARKER_VIEWBOX } from '@/lib/summitMarkers'
import type { SummitMarkerPart } from '@/lib/summitMarkers'

type Expression = maplibregl.ExpressionSpecification
type ClosureLayer = Extract<maplibregl.LayerSpecification, { type: 'fill' | 'line' | 'symbol' }> & {
  filter: maplibregl.FilterSpecification
}

/** The source, and the id under which the menu moves its lines and areas. */
export const TRAIL_CLOSURES = 'trail-closures'

const FILL = `${overlayPrefix(TRAIL_CLOSURES)}areas`
const CASING = `${overlayPrefix(TRAIL_CLOSURES)}casing`
const SOON = `${overlayPrefix(TRAIL_CLOSURES)}soon`
const LINES = `${overlayPrefix(TRAIL_CLOSURES)}lines`

/** What a click on a line or the edge of an area hits. The inside of an area stays free. */
export const CLOSURE_LINE_LAYERS = [SOON, LINES] as const

/** The symbols are above a planned route, in drawing order. */
export const CLOSURE_SYMBOL_LAYERS = ['trail-closure-symbols-along', 'trail-closure-symbols'] as const

/** Lines and areas are part of the tiles from this zoom level on. */
const SHAPES_FROM_ZOOM = 8
const SYMBOLS_ALONG_FROM_ZOOM = 13
const MAX_TILE_ZOOM = 14

const DAY_S = 24 * 60 * 60
/** Notices that start later than this are not shown yet. */
const PREVIEW_DAYS = 14

export const RED = '#c81e1e'
const HINT = '#5b7083'

const isClosure: Expression = ['==', ['get', 'kind'], 'closure']
const started = (now: number): Expression => ['<=', ['get', 'from'], now]
const applies = (now: number): Expression => [
  'all',
  started(now),
  ['any', ['!', ['has', 'until']], ['>', ['get', 'until'], now]],
]
const startsSoon = (now: number): Expression => [
  'all',
  ['!', started(now)],
  ['<=', ['get', 'from'], now + PREVIEW_DAYS * DAY_S],
]

/** The same rule for a single notice. Null: it has ended, or starts later than notices are shown. */
export function closurePhase(
  { from, until, end_provisional }: Pick<GeoNotice, 'from' | 'until' | 'end_provisional'>,
  now: number,
): 'applies' | 'soon' | null {
  const start = Date.parse(from) / 1000
  if (start > now) return start <= now + PREVIEW_DAYS * DAY_S ? 'soon' : null
  return end_provisional || Date.parse(until) / 1000 > now ? 'applies' : null
}

/** The text for each day on which a notice that starts soon can start. */
function startLabels(now: number, label: (date: string) => string): Expression {
  const pairs: string[] = []
  // A day more at both ends: the first day is the one at the place of the notice.
  for (let day = -1; day <= PREVIEW_DAYS + 1; day++) {
    const date = new Date((now + day * DAY_S) * 1000)
    pairs.push(date.toISOString().slice(0, 10), label(fmtDate(date, { day: 'numeric', month: 'short' }, 'UTC')))
  }
  return ['match', ['get', 'first_day'], ...pairs, ''] as unknown as Expression
}

/** The images of the symbols by kind, with a paler one for notices that start soon. */
export const CLOSED_SIGN: SummitMarkerPart[] = [
  { d: 'M12 2A10 10 0 1 0 12 22A10 10 0 1 0 12 2Z', fill: RED, stroke: '#ffffff', strokeWidth: 2 },
  { d: 'M6.5 12H17.5', stroke: '#ffffff', strokeWidth: 3.5 },
]
const HINT_SIGN: SummitMarkerPart[] = [
  { d: 'M12 2A10 10 0 1 0 12 22A10 10 0 1 0 12 2Z', fill: HINT, stroke: '#ffffff', strokeWidth: 2 },
  { d: 'M12 11V17', stroke: '#ffffff', strokeWidth: 2.6 },
  { d: 'M12 7.2V7.3', stroke: '#ffffff', strokeWidth: 3 },
]
const IMAGES: Record<string, { parts: SummitMarkerPart[]; opacity: number }> = {
  'notice-closure': { parts: CLOSED_SIGN, opacity: 1 },
  'notice-closure-soon': { parts: CLOSED_SIGN, opacity: 0.6 },
  'notice-hint': { parts: HINT_SIGN, opacity: 1 },
  'notice-hint-soon': { parts: HINT_SIGN, opacity: 0.6 },
}

export function addClosureImages(map: Pick<maplibregl.Map, 'hasImage' | 'addImage'>): void {
  for (const [id, { parts, opacity }] of Object.entries(IMAGES)) {
    if (map.hasImage(id)) continue
    const pixels = SUMMIT_MARKER_VIEWBOX * SUMMIT_MARKER_PIXEL_RATIO
    const image = canvasSummitMarkerRasteriser(parts, { pixels, opacity })
    if (image) map.addImage(id, image, { pixelRatio: SUMMIT_MARKER_PIXEL_RATIO })
  }
}

/** The names the map has to show, as HTML. They come from outside, so only as text. */
export function closureAttribution(sources: readonly Pick<NoticeSourceStatus, 'name' | 'credits'>[]): string {
  const names = sources.flatMap(({ name, credits }) => [
    name,
    ...credits.filter(({ required }) => required).map(({ author }) => author.name),
  ])
  return [...new Set(names)].map(name => escapeHtml(name)).join(', ')
}

export const closureTiles = (tileState: string): [string] => [
  `${window.location.origin}/api/v1/geo-notices/tiles/{z}/{x}/{y}?state=${encodeURIComponent(tileState)}`,
]

export const closureSource = (tileState: string, attribution: string): maplibregl.VectorSourceSpecification => ({
  type: 'vector',
  tiles: closureTiles(tileState),
  maxzoom: MAX_TILE_ZOOM,
  attribution,
})

export interface ClosureView {
  /** Time of the server in seconds. */
  now: number
  /** Whether closed climbing rocks are shown as well. */
  climbing: boolean
  /** "from 4 Jan" for a date. */
  startLabel: (date: string) => string
}

/** The layers in drawing order. */
export function closureLayers({ now, climbing, startLabel }: ClosureView): ClosureLayer[] {
  const shown = (...conditions: Expression[]): maplibregl.FilterSpecification => [
    'all',
    ...conditions,
    ...(climbing ? [] : [['!', ['get', 'climbing_only']] as Expression]),
  ]
  const soon = startsSoon(now)
  const shapes = { source: TRAIL_CLOSURES, 'source-layer': 'shapes', minzoom: SHAPES_FROM_ZOOM }
  const joined = { 'line-cap': 'round', 'line-join': 'round' } as const
  const widths = (closure: number, hint: number): Expression => ['case', isClosure, closure, hint]
  const color: Expression = ['case', isClosure, RED, HINT]
  const icon: Expression = ['concat', 'notice-', ['get', 'kind'], ['case', soon, '-soon', '']]
  // Lower values get their place first: closures before hints, current ones before later ones.
  const rank: Expression = ['+', ['case', isClosure, 0, 2], ['case', soon, 1, 0]]
  return [
    {
      ...shapes,
      id: FILL,
      type: 'fill',
      filter: shown(['==', ['geometry-type'], 'Polygon'], isClosure, applies(now)),
      paint: { 'fill-color': RED, 'fill-opacity': 0.14 },
    },
    {
      ...shapes,
      id: CASING,
      type: 'line',
      filter: shown(['any', applies(now), soon]),
      layout: joined,
      paint: { 'line-color': '#ffffff', 'line-width': widths(8, 5), 'line-opacity': ['case', soon, 0.5, 0.85] },
    },
    {
      ...shapes,
      id: SOON,
      type: 'line',
      filter: shown(soon),
      layout: { 'line-join': 'round' },
      paint: { 'line-color': color, 'line-width': widths(3.5, 2), 'line-opacity': 0.65, 'line-dasharray': [2.5, 1.5] },
    },
    {
      ...shapes,
      id: LINES,
      type: 'line',
      filter: shown(applies(now)),
      layout: joined,
      paint: { 'line-color': color, 'line-width': widths(4.5, 2) },
    },
    {
      ...shapes,
      id: CLOSURE_SYMBOL_LAYERS[0],
      type: 'symbol',
      minzoom: SYMBOLS_ALONG_FROM_ZOOM,
      filter: shown(['==', ['geometry-type'], 'LineString'], ['any', applies(now), soon]),
      layout: {
        'symbol-placement': 'line',
        'symbol-spacing': 220,
        'symbol-sort-key': rank,
        'icon-image': icon,
        'icon-size': 0.75,
        'icon-rotation-alignment': 'viewport',
      },
    },
    {
      id: CLOSURE_SYMBOL_LAYERS[1],
      type: 'symbol',
      source: TRAIL_CLOSURES,
      'source-layer': 'symbols',
      filter: shown(['any', applies(now), soon]),
      layout: {
        'symbol-sort-key': rank,
        'icon-image': icon,
        'icon-size': ['interpolate', ['linear'], ['zoom'], 4, 0.6, 10, 0.85, 13, 1],
        'text-field': ['case', soon, startLabels(now, startLabel), ''],
        'text-font': ['Noto Sans Regular'],
        'text-size': 11,
        'text-anchor': 'top',
        'text-offset': [0, 1.1],
        'text-optional': true,
      },
      paint: { 'text-color': color, 'text-halo-color': '#ffffff', 'text-halo-width': 1.5 },
    },
  ]
}
