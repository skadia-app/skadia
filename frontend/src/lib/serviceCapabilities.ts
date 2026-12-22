// What the capabilities of all kinds of map services have in common: how they
// are read and what the list of their layers needs.
import { areaFields, type MapArea, MAX_LATITUDE, MAX_LONGITUDE } from '@/lib/mapLayerArea'
import { escapeHtml, htmlLink } from '@/lib/html'
import {
  ATTRIBUTION_LINK_ADDITION,
  ATTRIBUTION_MAX_LENGTH,
  layerToForm,
  type MapLayerForm,
  NAME_MAX_LENGTH,
} from '@/lib/mapLayerForm'
import type { MapLayerCategory, MapLayerRole } from '@/api/mapLayers'

/** Why the map cannot show a layer. */
export type LayerProblem = 'projection' | 'scale' | 'format' | 'size' | 'grid' | 'levelNames' | 'parameters'

export interface MapServiceLayer {
  /** Name in requests. */
  name: string
  title: string
  /** Titles of the groups it is in, without the outermost. */
  groups: string[]
  /** Contains further layers of the list. Some services draw nothing for it. */
  isGroup: boolean
  /** Styles to choose from besides the one the service uses on its own. */
  styles: { name: string; title: string /** Address of its image, as the service writes it. */; legend?: string }[]
  /** The same for the style the service uses on its own. */
  legend?: string
  /** Hides everything below it, so it is meant as a base map. */
  opaque: boolean
  /** The times it can be drawn for, as the service lists them; null when it has none. */
  times: string | null
  problem: LayerProblem | null
}

/** A layer by its place in the list, and the style to draw it in; an empty one leaves that to the service. */
export interface ChosenLayer {
  layer: number
  style: string
}

export interface MapService {
  title: string
  /** Terms in the words of the provider. */
  fees: string | null
  accessConstraints: string | null
  layers: MapServiceLayer[]
  /** Most layers one map can have. */
  layerLimit: number
  /** The form fields for the chosen layers, the first one at the bottom; null when they cannot be combined. */
  form: (chosen: ChosenLayer[], role: MapLayerRole) => MapLayerForm<'raster_tiles'> | null
}

/** Children by name without prefix, in the order of the document. */
export const children = (element: Element, ...names: string[]): Element[] =>
  [...element.children].filter(child => names.includes(child.localName))

export function descend(element: Element, ...path: string[]): Element | null {
  let current: Element | null = element
  for (const name of path) current = current ? (children(current, name)[0] ?? null) : null
  return current
}

/** Most characters shown of a text. Services can send texts of any length. */
const MAX_TEXT = 2000

/** Text without line breaks and repeated spaces, shortened when it is too long. */
export function readable(found: string, longest = MAX_TEXT): string {
  const plain = found
    .trim()
    .slice(0, 10 * longest)
    .replace(/\s+/g, ' ')
    .trimEnd()
  return plain.length > longest ? `${plain.slice(0, longest)}…` : plain
}

/** Text to show, null when there is none. */
export const text = (element: Element, ...path: string[]): string | null =>
  readable(descend(element, ...path)?.textContent ?? '') || null

/** A name for requests, exactly as the service writes it. */
export const identifier = (element: Element, ...path: string[]): string | null =>
  descend(element, ...path)?.textContent?.replace(/^[ \t\r\n]+|[ \t\r\n]+$/g, '') || null

/** Terms of the provider, null when it names none or only a word or dash for that. */
export function terms(element: Element, ...path: string[]): string | null {
  const found = text(element, ...path)
  return found && /^(?:none|-)$/i.test(found) ? null : found
}

/** Address that an element links to. */
export const link = (element: Element | null): string | null =>
  element?.getAttributeNS('http://www.w3.org/1999/xlink', 'href') || element?.getAttribute('xlink:href') || null

/** A finite positive number, null for everything else. */
export function positive(value: string | null | undefined): number | null {
  const number = value ? Number(value) : Number.NaN
  return Number.isFinite(number) && number > 0 ? number : null
}

/** Size of a pixel in metres that scales refer to. */
export const PIXEL = 0.00028

/** Image formats that browsers show and that can be transparent, in the order of preference. */
const TRANSPARENT = [/^image\/png$/i, /^image\/png/i, /^image\/webp/i, /^image\/gif/i]
const OPAQUE = [/^image\/jpe?g/i]

const findFormat = (formats: string[], wanted: RegExp[]): string | undefined =>
  wanted.map(pattern => formats.find(format => pattern.test(format))).find(Boolean)

/** True when all maps in these formats hide what is below them. */
export const onlyOpaque = (formats: string[]): boolean => findFormat(formats, TRANSPARENT) === undefined

/** The format to request, undefined when browsers can show none. A base map is much smaller as a photo. */
export const preferredFormat = (formats: string[], role: MapLayerRole): string | undefined =>
  findFormat(formats, role === 'base' ? [...OPAQUE, ...TRANSPARENT] : [...TRANSPARENT, ...OPAQUE])

/** True for an image that browsers show. */
export const isShownImage = (format: string): boolean =>
  /^image\/svg/i.test(format) || findFormat([format], [...TRANSPARENT, ...OPAQUE]) !== undefined

/** The area inside the map, null when the sides are no valid one or it is the whole world. */
export function boundingArea(sides: (string | null | undefined)[]): MapArea | null {
  const [west, south, east, north] = sides.map(side => (side ? Number(side) : Number.NaN))
  // Rounded outwards to about ten metres.
  const down = (value: number, limit: number) => Math.max(-limit, Math.floor(value * 1e4) / 1e4)
  const up = (value: number, limit: number) => Math.min(limit, Math.ceil(value * 1e4) / 1e4)
  const area: MapArea = [
    down(west, MAX_LONGITUDE),
    down(south, MAX_LATITUDE),
    up(east, MAX_LONGITUDE),
    up(north, MAX_LATITUDE),
  ]
  // Degrees from 0 to 360 or on both sides of the date line have no place in one area.
  if (!(west >= -181 && east <= 181)) return null
  const wholeWorld = area.every(side => Math.abs(side) >= MAX_LATITUDE)
  return area[0] < area[2] && area[1] < area[3] && !wholeWorld ? area : null
}

/** Name of a map with the given layers. */
const layerName = (titles: string[]): string => [...titles.join(', ')].slice(0, NAME_MAX_LENGTH).join('')

/** True for an address a text can link to. */
export const isWebAddress = (address: string): boolean => /^https?:\/\//i.test(address) && URL.canParse(address)

/** Source of a layer. */
export interface Credit {
  title: string
  url: string | null
}

/** Sources of a map, linked when they fit. Without any the provider is named. */
function attributionOf(provider: string | null, sources: Credit[]): string {
  const named = new Map<string, Credit>()
  for (const credit of sources) {
    if (!named.get(credit.title)?.url) named.set(credit.title, credit)
  }
  const credits = [...named.values()]
  if (credits.length === 0 && provider) credits.push({ title: provider, url: null })
  const linked = credits.map(({ title, url }) => (url ? htmlLink(title, url) : escapeHtml(title))).join(', ')
  const added = credits.filter(({ url }) => url).length * ATTRIBUTION_LINK_ADDITION.length
  if (linked.length + added <= ATTRIBUTION_MAX_LENGTH) return linked
  const plain = credits.map(credit => credit.title).join(', ')
  if (escapeHtml(plain).length <= ATTRIBUTION_MAX_LENGTH) return escapeHtml(plain)
  // Shortened before escaping, which can make the text longer.
  const characters = [...plain].slice(0, ATTRIBUTION_MAX_LENGTH - 1)
  while (escapeHtml(characters.join('')).length >= ATTRIBUTION_MAX_LENGTH) characters.pop()
  return `${escapeHtml(characters.join('').trimEnd())}…`
}

/** Styles without repeated names; of those with the same name the last one counts. */
export const uniqueStyles = (styles: MapServiceLayer['styles']): MapServiceLayer['styles'] => [
  ...new Map(styles.map(style => [style.name, style])).values(),
]

interface RasterMap {
  /** Titles of the layers it shows. */
  titles: string[]
  category?: MapLayerCategory
  role: MapLayerRole
  address: string
  provider: string | null
  credits: Credit[]
  minZoom: number
  maxZoom: number
  tileSize: 256 | 512
  area: MapArea | null
}

/** The form fields for a map found in a service or list. */
export function rasterForm(map: RasterMap): MapLayerForm<'raster_tiles'> {
  return layerToForm({
    name: layerName(map.titles),
    category: map.category,
    role: map.role,
    source_kind: 'raster_tiles' as const,
    url_template: map.address,
    attribution: attributionOf(map.provider, map.credits),
    min_zoom: map.minZoom,
    max_zoom: map.maxZoom,
    tile_size: map.tileSize,
    default_opacity: 100,
    labels_peaks: false,
    ...(map.area && areaFields(map.area)),
  })
}
