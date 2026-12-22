// Reads the public Editor Layer Index, a list of aerial images and maps for
// map editors, and turns its entries into settings of a map layer.
import type { MapLayerCategory, MapLayerRole } from '@/api/mapLayers'
import { isRecord } from '@/lib/isRecord'
import { type LoadProblem, loadLimited } from '@/lib/limitedLoad'
import type { MapArea } from '@/lib/mapLayerArea'
import type { MapLayerForm } from '@/lib/mapLayerForm'
import { boundingArea, type Credit, isWebAddress, rasterForm, readable } from '@/lib/serviceCapabilities'
import {
  DEFAULT_MAX_ZOOM,
  hasTileZoomRange,
  isWebMercator,
  MAX_LENGTH,
  MAX_ZOOM_LIMIT,
  TILE_SIZE,
  tileTemplateError,
  translateTileTemplate,
  usesTime,
} from '@/lib/tileTemplate'

export const IMAGERY_INDEX = {
  address: 'https://osmlab.github.io/editor-layer-index/imagery.geojson',
  page: 'https://osmlab.github.io/editor-layer-index/',
  /** Size in megabytes that the form names before it loads the index. */
  megabytes: 7,
}
const MAX_BYTES = 30 * 1024 * 1024
const TIMEOUT_MS = 60_000

/** Kinds of maps in the index, in the order in which they are listed. */
const CATEGORIES = ['photo', 'map', 'osmbasedmap', 'elevation', 'other', 'historicphoto', 'historicmap', 'qa'] as const

/** The category a layer made from an entry belongs to. */
const LAYER_CATEGORY: Record<(typeof CATEGORIES)[number], MapLayerCategory> = {
  photo: 'aerial',
  map: 'topographic',
  osmbasedmap: 'topographic',
  elevation: 'relief',
  other: 'other',
  historicphoto: 'aerial',
  historicmap: 'topographic',
  qa: 'other',
}

type Ring = [longitude: number, latitude: number][]

export interface ImageryEntry {
  id: string
  name: string
  description: string | null
  category: (typeof CATEGORIES)[number]
  /** Year or years the images are from. */
  years: string | null
  license: string | null
  credit: Credit | null
  /** The permission of the provider may be for OpenStreetMap only. */
  maybeOnlyForOsm: boolean
  /** The index recommends it for its area. */
  best: boolean
  role: MapLayerRole
  template: string
  minZoom: number
  maxZoom: number
  tileSize: 256 | 512
  /** Outlines of the parts it covers, none for the whole world. */
  parts: Ring[]
}

export type ImageryIndexProblem = LoadProblem | 'changed'

export class ImageryIndexError extends Error {
  readonly problem: ImageryIndexProblem

  constructor(problem: ImageryIndexProblem) {
    super(`imagery index: ${problem}`)
    this.name = 'ImageryIndexError'
    this.problem = problem
  }
}

const textOf = (value: unknown): string | null => (typeof value === 'string' && readable(value)) || null

const addressOf = (value: unknown): string | null => (typeof value === 'string' && isWebAddress(value) ? value : null)

function creditOf(value: unknown): Credit | null {
  if (!isRecord(value)) return null
  const title = textOf(value.text)
  return title === null ? null : { title, url: addressOf(value.url) }
}

function yearsOf(start: unknown, end: unknown): string | null {
  const [first, last] = [start, end].map(date => (typeof date === 'string' && /^\d{4}/.exec(date)?.[0]) || null)
  return first && last && first !== last ? `${first}–${last}` : (last ?? first)
}

const isRing = (value: unknown): value is Ring =>
  Array.isArray(value) && value.every(point => Array.isArray(point) && point.slice(0, 2).every(Number.isFinite))

/**
 * Outer outlines, null for a geometry that cannot be read. An entry is also
 * offered for a section that lies in a hole of its outline.
 */
function partsOf(geometry: unknown): Ring[] | null {
  if (geometry === null) return []
  if (!isRecord(geometry) || !Array.isArray(geometry.coordinates)) return null
  const polygons = geometry.type === 'Polygon' ? [geometry.coordinates] : geometry.coordinates
  if (geometry.type !== 'Polygon' && geometry.type !== 'MultiPolygon') return null
  const rings = polygons.map(polygon => (Array.isArray(polygon) ? polygon[0] : null))
  return rings.length > 0 && rings.every(isRing) ? rings : null
}

/** A key in the address belongs to somebody else, and a placeholder for one cannot be filled in. */
const HAS_KEY = /[?&](?:api|appid|sig|tk|[^=?&]*(?:key|token|signature))=|\/(?:api_?)?(?:key|token)\/[^/{]/i

/** The address of an entry in Skadia's notation, null when a browser cannot load it for the map. */
function templateOf(entry: Record<string, unknown>): string | null {
  const { type, url, available_projections: projections } = entry
  if ((type !== 'tms' && type !== 'wms') || typeof url !== 'string') return null
  if (url.length > MAX_LENGTH || HAS_KEY.test(url) || entry['custom-http-headers'] !== undefined) return null
  let address = url
  if (/\{(?:proj|wkid)\}/.test(url)) {
    const offered: unknown[] = Array.isArray(projections) ? projections : []
    const names = offered.filter((name): name is string => typeof name === 'string' && isWebMercator(name))
    if (names.length === 0) return null
    const name = names.includes('EPSG:3857') ? 'EPSG:3857' : names[0]
    address = url.replaceAll('{proj}', name).replaceAll('{wkid}', name.replace(/^.*:/, ''))
  }
  const { template } = translateTileTemplate(address)
  return tileTemplateError(template, false) === null && !usesTime(template) ? template : null
}

/** The index also links pages and files with a permission that was given to OpenStreetMap. */
function maybeOnlyForOsm({ permission_osm: permission, category }: Record<string, unknown>, license: string | null) {
  if (permission === 'explicit' || permission === 'implicit') return true
  // A map made from its data links there for another reason.
  return category !== 'osmbasedmap' && /openstreetmap|osm/i.test(license?.replace('osmlab.github.io', '') ?? '')
}

function readEntry(feature: unknown): ImageryEntry | null {
  if (!isRecord(feature) || !isRecord(feature.properties)) return null
  const entry = feature.properties
  const id = textOf(entry.id)
  const name = textOf(entry.name)
  const template = templateOf(entry)
  const parts = partsOf(feature.geometry)
  if (id === null || name === null || template === null || parts === null) return null
  const minZoom = typeof entry.min_zoom === 'number' ? entry.min_zoom : 0
  const maxZoom = typeof entry.max_zoom === 'number' ? Math.min(entry.max_zoom, MAX_ZOOM_LIMIT) : DEFAULT_MAX_ZOOM
  if (!hasTileZoomRange(template, minZoom, maxZoom)) return null
  const license = addressOf(entry.license_url)
  return {
    id,
    name,
    description: textOf(entry.description),
    category: CATEGORIES.find(category => category === entry.category) ?? 'other',
    years: yearsOf(entry.start_date, entry.end_date),
    license,
    credit: creditOf(entry.attribution),
    maybeOnlyForOsm: maybeOnlyForOsm(entry, license),
    best: entry.best === true,
    role: entry.overlay === true ? 'overlay' : 'base',
    template,
    minZoom,
    maxZoom,
    tileSize: entry['tile-size'] === 512 ? 512 : TILE_SIZE,
    parts,
  }
}

/** The entries a map layer can be made of, null when this is not the index as it is known. */
export function readImageryIndex(content: string): ImageryEntry[] | null {
  let index: unknown
  try {
    index = JSON.parse(content)
  } catch {
    return null
  }
  if (!isRecord(index) || !Array.isArray(index.features)) return null
  const entries = index.features.map(readEntry).filter(entry => entry !== null)
  return entries.length > 0 ? entries : null
}

export async function loadImageryIndex(signal: AbortSignal): Promise<ImageryEntry[]> {
  const timeout = AbortSignal.timeout(TIMEOUT_MS)
  const loaded = await loadLimited(IMAGERY_INDEX.address, { signal, maxBytes: MAX_BYTES, timeout })
  signal.throwIfAborted()
  if (loaded === null || 'problem' in loaded) throw new ImageryIndexError(loaded?.problem ?? 'unreachable')
  const entries = loaded.ok ? readImageryIndex(new TextDecoder().decode(loaded.bytes)) : null
  if (entries === null) throw new ImageryIndexError('changed')
  return entries
}

/** True when a part of the outline lies inside the area. */
function reaches(outline: Ring, [west, south, east, north]: MapArea): boolean {
  const insideBy: ((point: Ring[number]) => number)[] = [
    ([longitude]) => longitude - west,
    ([longitude]) => east - longitude,
    ([, latitude]) => latitude - south,
    ([, latitude]) => north - latitude,
  ]
  // Cuts the outline at one side of the area after the other.
  let rest = outline
  for (const inside of insideBy) {
    rest = rest.flatMap((to, i) => {
      const from = rest.at(i - 1) ?? to
      const [before, after] = [inside(from), inside(to)]
      if (before >= 0 === after >= 0) return after >= 0 ? [to] : []
      const share = before / (before - after)
      const crossing: Ring[number] = [from[0] + (to[0] - from[0]) * share, from[1] + (to[1] - from[1]) * share]
      return after >= 0 ? [crossing, to] : [crossing]
    })
  }
  // An outline around the area without touching it leaves only its border.
  const doubled = rest.reduce((sum, [x, y], i) => {
    const [previousX, previousY] = rest.at(i - 1) ?? [x, y]
    return sum + previousX * y - x * previousY
  }, 0)
  return Math.abs(doubled) > 1e-12
}

const rank = (entry: ImageryEntry): number[] => [
  CATEGORIES.indexOf(entry.category),
  entry.best ? 0 : 1,
  -Number(entry.years?.slice(-4) ?? 0),
]

export interface ImageryChoice {
  /** Entries for an area. */
  local: ImageryEntry[]
  /** Entries for the whole world. */
  worldwide: ImageryEntry[]
}

export function entriesInArea(entries: ImageryEntry[], area: MapArea): ImageryChoice {
  const sorted = entries
    .filter(({ parts }) => parts.length === 0 || parts.some(part => reaches(part, area)))
    .map(entry => ({ entry, order: rank(entry) }))
    .sort((a, b) => {
      const difference = a.order.map((value, i) => value - b.order[i]).find(value => value !== 0)
      return difference ?? a.entry.name.localeCompare(b.entry.name)
    })
    .map(({ entry }) => entry)
  return {
    local: sorted.filter(({ parts }) => parts.length > 0),
    worldwide: sorted.filter(({ parts }) => parts.length === 0),
  }
}

/** The form fields for an entry. Of several parts it covers those in the shown area. */
export function imageryForm(entry: ImageryEntry, shown: MapArea): MapLayerForm<'raster_tiles'> {
  const near = entry.parts.filter(part => reaches(part, shown)).flat()
  // Outlines can have more points than a function takes arguments.
  const sides = near.reduce(
    ([west, south, east, north], [x, y]) => [
      Math.min(west, x),
      Math.min(south, y),
      Math.max(east, x),
      Math.max(north, y),
    ],
    [Infinity, Infinity, -Infinity, -Infinity],
  )
  const area = near.length === 0 ? null : boundingArea(sides.map(String))
  return rasterForm({
    titles: [entry.name],
    category: LAYER_CATEGORY[entry.category],
    role: entry.role,
    address: entry.template,
    provider: null,
    credits: entry.credit ? [entry.credit] : [],
    minZoom: entry.minZoom,
    maxZoom: entry.maxZoom,
    tileSize: entry.tileSize,
    area,
  })
}
