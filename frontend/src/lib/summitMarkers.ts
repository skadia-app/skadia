// Shared summit and pass marker look for every map that draws summits.
//
// The shapes live here once as SVG path strings. MapLibre maps get them as
// style images through the map's missing-image resolver, which MapLibre
// awaits before it answers a tile's image request (the `styleimagemissing`
// event fires only after that answer, too late for the requesting tile). The
// resolver is kept across full and diffing setStyle; the summit collection map
// renders the same paths as DOM SVG markers.
import type * as maplibregl from 'maplibre-gl'

export type SummitMarkerKind = 'summit' | 'pass'

/** One drawable path of a marker, in a 24×24 view box. */
export interface SummitMarkerPart {
  d: string
  fill?: string
  stroke?: string
  strokeWidth?: number
}

export const SUMMIT_MARKER_VIEWBOX = 24

/** Base fill of the marker shapes (visited summits, activity-independent DOM markers). */
export const SUMMIT_MARKER_FILL = '#475569'
/** Fill of summits the user has not visited (main map overlay, activity-bound maps). */
export const SUMMIT_MARKER_UNVISITED_FILL = '#94a3b8'
export const SUMMIT_MARKER_UNVISITED_OPACITY = 0.85
/** Fill of the selected marker on the summit collection map. */
export const SUMMIT_MARKER_SELECTED_FILL = '#f97316'

const OUTLINE = '#ffffff'
const SNOW_CAP = '#f8fafc'

// Summit: triangle with a snow cap. Pass/saddle: diamond with a dip.
const SUMMIT_BODY = 'M12 3L3 21H21Z'
const SUMMIT_CAP = 'M12 3L8 11H16Z'
const PASS_BODY = 'M12 2L22 12L12 22L2 12Z'
const PASS_DIP = 'M6.5 9.5Q12 16 17.5 9.5'

/** Paths of one marker shape with the given body fill. */
export function summitMarkerParts(kind: SummitMarkerKind, fill: string): SummitMarkerPart[] {
  if (kind === 'pass') {
    return [
      { d: PASS_BODY, fill, stroke: OUTLINE, strokeWidth: 1.5 },
      { d: PASS_DIP, stroke: OUTLINE, strokeWidth: 1.8 },
    ]
  }
  return [
    { d: SUMMIT_BODY, fill, stroke: OUTLINE, strokeWidth: 2 },
    { d: SUMMIT_CAP, fill: SNOW_CAP },
  ]
}

/** Standalone SVG markup of a marker (DOM markers). */
export function summitMarkerSvg(
  kind: SummitMarkerKind,
  options: { fill: string; size: number; opacity?: number },
): string {
  const opacity = options.opacity != null && options.opacity < 1 ? ` opacity="${options.opacity}"` : ''
  const paths = summitMarkerParts(kind, options.fill)
    .map(p => {
      const attrs = [
        `d="${p.d}"`,
        `fill="${p.fill ?? 'none'}"`,
        p.stroke ? `stroke="${p.stroke}" stroke-width="${p.strokeWidth ?? 1}"` : '',
        'stroke-linejoin="round" stroke-linecap="round"',
      ]
        .filter(Boolean)
        .join(' ')
      return `<path ${attrs}/>`
    })
    .join('')
  return (
    `<svg xmlns="http://www.w3.org/2000/svg" width="${options.size}" height="${options.size}" ` +
    `viewBox="0 0 ${SUMMIT_MARKER_VIEWBOX} ${SUMMIT_MARKER_VIEWBOX}"${opacity}>${paths}</svg>`
  )
}

// ── MapLibre style images ─────────────────────────────────────────────────────

export const SUMMIT_IMAGE_UNVISITED = 'summit-unvisited'
export const SUMMIT_IMAGE_VISITED = 'summit-visited'
export const PASS_IMAGE_UNVISITED = 'pass-unvisited'
export const PASS_IMAGE_VISITED = 'pass-visited'

interface MarkerImageDef {
  kind: SummitMarkerKind
  fill: string
  opacity: number
}

const MARKER_IMAGES: Record<string, MarkerImageDef> = {
  [SUMMIT_IMAGE_UNVISITED]: {
    kind: 'summit',
    fill: SUMMIT_MARKER_UNVISITED_FILL,
    opacity: SUMMIT_MARKER_UNVISITED_OPACITY,
  },
  [SUMMIT_IMAGE_VISITED]: { kind: 'summit', fill: SUMMIT_MARKER_FILL, opacity: 1 },
  [PASS_IMAGE_UNVISITED]: {
    kind: 'pass',
    fill: SUMMIT_MARKER_UNVISITED_FILL,
    opacity: SUMMIT_MARKER_UNVISITED_OPACITY,
  },
  [PASS_IMAGE_VISITED]: { kind: 'pass', fill: SUMMIT_MARKER_FILL, opacity: 1 },
}

export const SUMMIT_MARKER_IMAGE_IDS: readonly string[] = Object.keys(MARKER_IMAGES)

/** Images are 24 CSS px; they are rasterised at this ratio for sharp edges. */
export const SUMMIT_MARKER_PIXEL_RATIO = 2

export interface RasterisedMarker {
  width: number
  height: number
  data: Uint8Array | Uint8ClampedArray
}

export interface MarkerRasteriseOptions {
  /** Edge length in device pixels. */
  pixels: number
  opacity: number
}

/** Turns marker paths into RGBA pixels; null when no drawing surface is available. */
export type SummitMarkerRasteriser = (
  parts: readonly SummitMarkerPart[],
  options: MarkerRasteriseOptions,
) => RasterisedMarker | null

/** Default rasteriser: draws the paths synchronously on a 2D canvas. */
export const canvasSummitMarkerRasteriser: SummitMarkerRasteriser = (parts, { pixels, opacity }) => {
  if (typeof document === 'undefined' || typeof Path2D === 'undefined') return null
  const canvas = document.createElement('canvas')
  canvas.width = pixels
  canvas.height = pixels
  const ctx = canvas.getContext('2d')
  if (!ctx) return null
  const scale = pixels / SUMMIT_MARKER_VIEWBOX
  ctx.scale(scale, scale)
  ctx.lineJoin = 'round'
  ctx.lineCap = 'round'
  for (const part of parts) {
    const path = new Path2D(part.d)
    if (part.fill) {
      ctx.fillStyle = part.fill
      ctx.fill(path)
    }
    if (part.stroke) {
      ctx.strokeStyle = part.stroke
      ctx.lineWidth = part.strokeWidth ?? 1
      ctx.stroke(path)
    }
  }
  const image = ctx.getImageData(0, 0, pixels, pixels)
  // Apply the opacity to the finished icon (like SVG group opacity), so the
  // outline does not show the fill through where both overlap.
  if (opacity < 1) {
    const data = image.data
    for (let i = 3; i < data.length; i += 4) data[i] = Math.round(data[i] * opacity)
  }
  return image
}

/** Builds the pixels of one marker style image, or null for an unknown id. */
export function rasteriseSummitMarkerImage(
  id: string,
  rasterise: SummitMarkerRasteriser = canvasSummitMarkerRasteriser,
): RasterisedMarker | null {
  const def = MARKER_IMAGES[id]
  if (!def) return null
  return rasterise(summitMarkerParts(def.kind, def.fill), {
    pixels: SUMMIT_MARKER_VIEWBOX * SUMMIT_MARKER_PIXEL_RATIO,
    opacity: def.opacity,
  })
}

type ImageResolverMap = Pick<maplibregl.Map, 'setMissingStyleImageResolver' | 'hasImage' | 'addImage'>

/**
 * Creates the summit and pass style images on demand whenever the map's style
 * asks for one, through the map's missing-image resolver. Register once per
 * map instance (the map has one resolver); returns the cleanup.
 */
export function registerSummitMarkerImages(
  map: ImageResolverMap,
  rasterise: SummitMarkerRasteriser = canvasSummitMarkerRasteriser,
): () => void {
  map.setMissingStyleImageResolver((id: string) => {
    if (!(id in MARKER_IMAGES) || map.hasImage(id)) return
    const image = rasteriseSummitMarkerImage(id, rasterise)
    if (!image) return
    map.addImage(id, image, { pixelRatio: SUMMIT_MARKER_PIXEL_RATIO })
  })
  return () => {
    map.setMissingStyleImageResolver(null)
  }
}

/** icon-image expression over normalised features (`kind`, `visited`). */
export const SUMMIT_ICON_IMAGE_EXPRESSION: maplibregl.ExpressionSpecification = [
  'case',
  ['==', ['get', 'kind'], 'pass'],
  ['case', ['==', ['get', 'visited'], true], PASS_IMAGE_VISITED, PASS_IMAGE_UNVISITED],
  ['case', ['==', ['get', 'visited'], true], SUMMIT_IMAGE_VISITED, SUMMIT_IMAGE_UNVISITED],
]

/**
 * icon-image expression for summits and passes on a track (activity map,
 * fullscreen, planned route): they lie on that track, so they always use the
 * full slate look; only the shape follows `kind`.
 */
export const TRACK_SUMMIT_ICON_IMAGE_EXPRESSION: maplibregl.ExpressionSpecification = [
  'case',
  ['==', ['get', 'kind'], 'pass'],
  PASS_IMAGE_VISITED,
  SUMMIT_IMAGE_VISITED,
]

// ── Feature normalisation ─────────────────────────────────────────────────────

/** Properties every summit marker feature carries, whatever map it is drawn on. */
export interface SummitMarkerProperties {
  kind: SummitMarkerKind
  name: string
  /** Elevation in metres, or null when unknown. */
  ele: number | null
  visited: boolean
}

/** Raw summit properties as the different maps carry them. */
export interface RawSummitProperties {
  kind?: unknown
  category?: unknown
  name?: unknown
  ele?: unknown
  eleM?: unknown
  ele_m?: unknown
  visited?: unknown
}

function finiteNumber(value: unknown): number | null {
  if (typeof value === 'number') return Number.isFinite(value) ? value : null
  if (typeof value === 'string' && value.trim() !== '') {
    const n = Number(value)
    return Number.isFinite(n) ? n : null
  }
  return null
}

/**
 * Normalises one map's summit properties to `{ kind, name, ele, visited }`.
 * The kind comes from `kind` or the geo-tag `category`; the elevation from
 * `ele_m`, `eleM` or `ele` (first finite value).
 */
export function normaliseSummitProperties(raw: RawSummitProperties): SummitMarkerProperties {
  const kindSource = raw.kind === 'summit' || raw.kind === 'pass' ? raw.kind : raw.category
  return {
    kind: kindSource === 'pass' ? 'pass' : 'summit',
    name: typeof raw.name === 'string' ? raw.name : '',
    ele: finiteNumber(raw.ele_m) ?? finiteNumber(raw.eleM) ?? finiteNumber(raw.ele),
    visited: raw.visited === true,
  }
}
