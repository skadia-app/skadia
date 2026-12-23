// Loads an external vector style and takes over the parts of it that can lie
// on top of another map.
import type { SourceSpecification } from 'maplibre-gl'
import type { MapLayer } from '@/api/mapLayers'
import { isRecord } from '@/lib/isRecord'
import { type LoadProblem, loadLimited } from '@/lib/limitedLoad'
import { mapLayerId } from '@/lib/mapLayerSource'
import { type MapOverlay, OPACITY_PROPERTIES, type OverlayLayerSpecification, overlayPrefix } from '@/lib/mapOverlay'
import { mapRequestTransform } from '@/lib/mapRequestTransform'
import { scaleOpacity } from '@/lib/overlayOpacity'

const MAX_BYTES = 5 * 1024 * 1024
const MAX_LAYERS = 300
const TIMEOUT_MS = 20_000

/** Parts of a style that an overlay cannot show. A map has only one source for fonts and one for symbols. */
type MissingPart = 'background' | 'labels' | 'patterns' | 'relief'

export interface VectorOverlay extends MapOverlay {
  missing: MissingPart[]
  /** How many more layers of the style cannot be shown. */
  otherLayers: number
}

type VectorOverlayProblem =
  | LoadProblem
  | 'refused'
  /** Not a map style. */
  | 'no_style'
  | 'too_many_layers'
  /** The style has nothing an overlay can show. */
  | 'nothing_left'

/** What the layer list says about a vector overlay. */
export interface OverlayStatus {
  loading: boolean
  problem: VectorOverlayProblem | null
  missing: MissingPart[]
  otherLayers: number
}

export class VectorOverlayError extends Error {
  readonly problem: VectorOverlayProblem

  constructor(problem: VectorOverlayProblem) {
    super(`vector overlay: ${problem}`)
    this.name = 'VectorOverlayError'
    this.problem = problem
  }
}

type JsonObject = Record<string, unknown>

/** An address of the style, relative ones to that of the style. Null when it is not allowed. */
function resolved(address: unknown, base: string): string | null {
  if (typeof address !== 'string' || !URL.canParse(address, base)) return null
  const url = new URL(address, base)
  if (url.protocol !== 'https:' && url.origin !== window.location.origin) return null
  return url.href.replace(/%7B/gi, '{').replace(/%7D/gi, '}')
}

/** A source with absolute addresses, null when it cannot be used. */
function readSource(source: unknown, base: string): SourceSpecification | null {
  if (!isRecord(source)) return null
  const { type, url, tiles, data } = source
  const result: JsonObject = { ...source }
  if (type === 'geojson') {
    if (typeof data === 'string') result.data = resolved(data, base)
    return result.data ? (result as SourceSpecification) : null
  }
  if (type !== 'vector' && type !== 'raster') return null
  if (url !== undefined) result.url = resolved(url, base)
  if (tiles !== undefined) result.tiles = Array.isArray(tiles) ? tiles.map(tile => resolved(tile, base)) : null
  const addresses = [result.url, result.tiles].flat().filter(address => address !== undefined)
  return addresses.length > 0 && !addresses.includes(null) ? (result as SourceSpecification) : null
}

const MISSING_TYPES: Record<string, MissingPart | undefined> = {
  background: 'background',
  symbol: 'labels',
  hillshade: 'relief',
  'color-relief': 'relief',
  'fill-extrusion': 'relief',
}

type LayerResult = { layer: OverlayLayerSpecification } | { missing: MissingPart | 'other' } | 'hidden'

const isOverlayType = (type: unknown): type is keyof typeof OPACITY_PROPERTIES =>
  typeof type === 'string' && Object.hasOwn(OPACITY_PROPERTIES, type)

function readLayer(layer: unknown, prefix: string): LayerResult {
  if (!isRecord(layer) || typeof layer.id !== 'string' || typeof layer.type !== 'string') return { missing: 'other' }
  const { id, type, source } = layer
  const { layout = {}, paint = {} } = layer
  if (!isRecord(layout) || !isRecord(paint)) return { missing: 'other' }
  if (layout.visibility === 'none') return 'hidden'
  if (!isOverlayType(type)) {
    return { missing: (Object.hasOwn(MISSING_TYPES, type) && MISSING_TYPES[type]) || 'other' }
  }
  if (paint['fill-pattern'] !== undefined || paint['line-pattern'] !== undefined) return { missing: 'patterns' }
  const scalable = OPACITY_PROPERTIES[type].every(name => scaleOpacity(paint[name], 1) !== null)
  // Values that belong to the style as a whole are not known to the map.
  if (typeof source !== 'string' || !scalable || JSON.stringify(layer).includes('"global-state"')) {
    return { missing: 'other' }
  }
  return {
    layer: { ...layer, id: `${prefix}${id}`, source: `${prefix}${source}`, layout, paint } as OverlayLayerSpecification,
  }
}

type Sources = Map<string, SourceSpecification | null>

/** The layers an overlay can show, and what is missing without the others. */
function readLayers(entries: unknown[], sources: Sources, prefix: string) {
  const layers = new Map<string, OverlayLayerSpecification>()
  const missing = new Set<MissingPart>()
  let otherLayers = 0
  for (const entry of entries) {
    const result = readLayer(entry, prefix)
    if (result === 'hidden') continue
    if ('layer' in result && !layers.has(result.layer.id) && sources.get(result.layer.source)) {
      layers.set(result.layer.id, result.layer)
    } else if ('missing' in result && result.missing !== 'other') missing.add(result.missing)
    else otherLayers++
  }
  return { layers: [...layers.values()], missing, otherLayers }
}

/** Turns a style into an overlay whose ids all start with `prefix`. */
export function readVectorOverlay(style: unknown, styleUrl: string, prefix: string): VectorOverlay {
  if (!isRecord(style) || style.version !== 8 || !isRecord(style.sources) || !Array.isArray(style.layers)) {
    throw new VectorOverlayError('no_style')
  }
  const sources: Sources = new Map(
    Object.entries(style.sources).map(([id, source]) => [`${prefix}${id}`, readSource(source, styleUrl)]),
  )
  const result = readLayers(style.layers, sources, prefix)
  if (result.layers.length === 0) throw new VectorOverlayError('nothing_left')
  if (result.layers.length > MAX_LAYERS) throw new VectorOverlayError('too_many_layers')
  const used = new Set(result.layers.map(({ source }) => source))
  if (isRecord(style.terrain) || isRecord(style.sky)) result.missing.add('relief')
  return {
    ...result,
    missing: [...result.missing],
    sources: Object.fromEntries([...used].map(id => [id, sources.get(id)!])),
  }
}

function parseStyle(bytes: Uint8Array): unknown {
  try {
    return JSON.parse(new TextDecoder().decode(bytes))
  } catch {
    throw new VectorOverlayError('no_style')
  }
}

/** Loads the style of a layer directly in the browser. */
export async function loadVectorOverlay(
  layer: Pick<MapLayer, 'scope' | 'key'>,
  styleUrl: string,
  signal: AbortSignal,
): Promise<VectorOverlay> {
  const address = new URL(styleUrl, window.location.href).href
  // A style of the Skadia server itself needs the login, like for a base map.
  const { url, headers } = mapRequestTransform(address)
  const loaded = await loadLimited(url, {
    signal,
    maxBytes: MAX_BYTES,
    timeout: AbortSignal.timeout(TIMEOUT_MS),
    headers,
  })
  signal.throwIfAborted()
  if (loaded === null || 'problem' in loaded) throw new VectorOverlayError(loaded?.problem ?? 'unreachable')
  if (!loaded.ok) throw new VectorOverlayError('refused')
  return readVectorOverlay(parseStyle(loaded.bytes), address, overlayPrefix(mapLayerId(layer)))
}
