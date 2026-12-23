// The only place that knows the placeholders of a raster tile address.
// Support for a further placeholder is added here and nowhere else in the web
// interface. The API checks new addresses by the same rules with the same codes
// (services/api/internal/model/tile_template.go).
import type { MapLayerRole } from '@/api/mapLayers'
import { queryValue } from '@/lib/wmsAddress'

/** Tile column, row and zoom, counted from the north-west corner. */
export interface TileCoordinate {
  z: number
  x: number
  y: number
}

/**
 * Edge length in pixels of the tiles most servers send, and of the grid that
 * zoom levels of this module count in.
 */
export const TILE_SIZE = 256

const ROW_FROM_BOTTOM = '{-y}'
const EXTENT = '{bbox-epsg-3857}'
const SECRET = '{secret}'
const TIME = '{time}'
const PLACEHOLDER = /\{[^}]*\}/g
const SWITCH = /\{switch:([a-z0-9]+(?:,[a-z0-9]+)*)\}/
const MAX_SERVERS = 20
export const MAX_LENGTH = 2048

/** Expand `{switch:a,b,c}` to a `tiles` array, returning N URLs. */
export function expandSwitch(template: string): string[] {
  const m = template.match(SWITCH)
  if (!m) return [template]
  const tokens = m[1].split(',')
  return tokens.map(t => template.replace(m[0], t))
}

/** Scheme, host and port of every server of a template, none for one that is not an address. */
export function tileServers(template: string): string[] {
  return expandSwitch(template)
    .filter(address => URL.canParse(address))
    .map(address => new URL(address).origin)
}

/** Half the circumference of the Web Mercator world in metres. */
export const HALF_WORLD = 20037508.342789244

/** Metres of the projection that one pixel covers at zoom 0. */
export const metresPerPixel = (tileSize: number): number => (2 * HALF_WORLD) / tileSize

/** Extent of a tile in EPSG:3857: west, south, east, north. */
function tileExtent({ z, x, y }: TileCoordinate): string {
  const size = (2 * HALF_WORLD) / 2 ** z
  const rowFromBottom = 2 ** z - 1 - y
  return [x * size, rowFromBottom * size, (x + 1) * size, (rowFromBottom + 1) * size]
    .map(value => value - HALF_WORLD)
    .join(',')
}

function quadkey({ z, x, y }: TileCoordinate): string {
  let key = ''
  for (let level = z - 1; level >= 0; level--) {
    key += ((x >> level) & 1) + 2 * ((y >> level) & 1)
  }
  return key
}

/** Value of each supported placeholder for one tile. */
const PLACEHOLDER_VALUES = new Map<string, (tile: TileCoordinate, tileSize: number) => string>([
  ['{z}', tile => String(tile.z)],
  ['{x}', tile => String(tile.x)],
  ['{y}', tile => String(tile.y)],
  [ROW_FROM_BOTTOM, tile => String(2 ** tile.z - 1 - tile.y)],
  ['{quadkey}', quadkey],
  [EXTENT, tileExtent],
  ['{width}', (_, tileSize) => String(tileSize)],
  ['{height}', (_, tileSize) => String(tileSize)],
  // Standard resolution.
  ['{ratio}', () => ''],
  // Only the Skadia server knows the key and fills it in. This stands for it when
  // an address is checked.
  [SECRET, () => 'key'],
  // `withTime` replaces it before an address is filled.
  [TIME, () => ''],
])

/** Splits an address before the `?`, in the parts of its query and before the `#`; no parts without a query. */
function splitQuery(address: string): { start: string; parts: string[]; fragment: string } {
  const [, start, query, fragment] = /^([^?#]*)(\?[^#]*)?(.*)$/s.exec(address)!
  return { start, parts: query ? query.slice(1).split('&') : [], fragment }
}

const isTimeParameter = (part: string): boolean => /^[Tt][Ii][Mm][Ee]=\{time\}$/.test(part)

/** True when the user can choose the time a map shows. */
export const usesTime = (template: string): boolean => template.includes(TIME)

/** The address for one time. Without one the parameter is left out, and a map service shows its current state. */
export function withTime(template: string, time: string | null): string {
  if (!usesTime(template)) return template
  if (time !== null) return template.replaceAll(TIME, () => queryValue(time))
  const { start, parts, fragment } = splitQuery(template)
  return `${start}?${parts.filter(part => !isTimeParameter(part)).join('&')}${fragment}`
}

/**
 * Fills a template with one tile. Neighbouring tiles are spread over the
 * servers of a `{switch:…}`. `tileSize` is the edge length of the image to
 * request. A map with a choice of times shows its current state unless
 * `withTime` has filled one in. Returns null when the template contains a placeholder that is not
 * supported.
 */
export function fillTileTemplate(template: string, tile: TileCoordinate, tileSize: number): string | null {
  const servers = expandSwitch(withTime(template, null))
  let supported = true
  const url = servers[Math.abs(tile.x + tile.y) % servers.length].replace(PLACEHOLDER, match => {
    const value = PLACEHOLDER_VALUES.get(match)
    if (value) return value(tile, tileSize)
    supported = false
    return match
  })
  return supported ? url : null
}

/** Path and query as transmitted, without a host or a fragment. */
function tileAddressingPart(template: string): string {
  return template.split('#', 1)[0].replace(/^[a-z][a-z0-9+.-]*:\/\/[^/?]*/i, '')
}

/** True when the key of the layer is sent in the address, so not after a `#`. */
export function hasSecretPlaceholder(template: string): boolean {
  return template.split('#', 1)[0].includes(SECRET)
}

/** True for a map service address (WMS) that takes the extent of the tile. */
export function usesTileExtent(template: string): boolean {
  return tileAddressingPart(template).includes(EXTENT)
}

/**
 * Smallest zoom a layer has tiles for. Zoom 0 has no quadkey; its address
 * would be a file that does not exist.
 */
export function lowestTileZoom(template: string, minZoom: number | null | undefined): number {
  return Math.max(tileAddressingPart(template).includes('{quadkey}') ? 1 : 0, minZoom ?? 0)
}

/** The zoom level of the tiles a map shows at `mapZoom`, which counts in tiles of 512 pixels. Images round it. */
export function shownZoomLevel(mapZoom: number, tileSize: number, round: boolean): number {
  const zoom = mapZoom + Math.log2(512 / tileSize)
  return round ? Math.round(zoom) : Math.floor(zoom)
}

/** Whether the explicit range contains a zoom this template can request. */
export function hasTileZoomRange(
  template: string,
  minZoom: number | null | undefined,
  maxZoom: number | null | undefined,
): boolean {
  return (
    (minZoom == null || (Number.isInteger(minZoom) && minZoom >= 0 && minZoom <= MAX_ZOOM_LIMIT)) &&
    (maxZoom == null || (Number.isInteger(maxZoom) && maxZoom >= 0 && maxZoom <= MAX_ZOOM_LIMIT)) &&
    (maxZoom == null || lowestTileZoom(template, minZoom) <= maxZoom)
  )
}

/** Largest zoom tiles are loaded at when the layer sets no limit. */
export const DEFAULT_MAX_ZOOM = 22

/** The zoom within the limits of a layer that is closest to `zoom`. */
export function clampTileZoom(
  zoom: number,
  template: string,
  minZoom: number | null | undefined,
  maxZoom: number | null | undefined,
): number | null {
  if (!hasTileZoomRange(template, minZoom, maxZoom)) return null
  return Math.max(lowestTileZoom(template, minZoom), Math.min(maxZoom ?? DEFAULT_MAX_ZOOM, zoom))
}

/** Addresses and row order of a template as the map library takes them. `time` is null for the current state. */
export function mapTileAddresses(
  template: string,
  tileSize: number,
  time: string | null = null,
): { tiles: string[]; scheme: 'xyz' | 'tms' } {
  return {
    tiles: expandSwitch(withTime(template, time)).map(address =>
      address
        .replaceAll(ROW_FROM_BOTTOM, '{y}')
        .replaceAll('{width}', String(tileSize))
        .replaceAll('{height}', String(tileSize)),
    ),
    scheme: tileAddressingPart(template).includes(ROW_FROM_BOTTOM) ? 'tms' : 'xyz',
  }
}

const TILE_TEMPLATE_ERROR_CODES = [
  'url_template_too_long',
  'unsupported_placeholder',
  'invalid_switch',
  'multiple_switches',
  'multiple_secrets',
  'tile_address_missing',
  'tile_address_ambiguous',
  'size_without_bbox',
  'placeholder_in_host',
  'credentials_in_url',
  'unsupported_projection',
  'invalid_time_placeholder',
  'time_requires_direct_overlay',
  'https_required',
  'private_address_blocked',
  'proxy_required',
  'secret_requires_proxy',
  'invalid_url',
] as const

/** Why a tile address cannot be saved; the API uses the same codes. */
export type TileTemplateErrorCode = (typeof TILE_TEMPLATE_ERROR_CODES)[number]

const STYLE_ERROR_CODES: Record<string, TileTemplateErrorCode> = {
  invalid_style_url: 'invalid_url',
  style_url_too_long: 'url_template_too_long',
}

/** The code whose text explains why the API refused a tile or style address, null for other codes. */
export function addressErrorCode(code: string): TileTemplateErrorCode | null {
  return TILE_TEMPLATE_ERROR_CODES.find(known => known === code) ?? STYLE_ERROR_CODES[code] ?? null
}

const isSwitch = (placeholder: string) => placeholder.startsWith('{switch:')

function checkPlaceholders(placeholders: string[], template: string): TileTemplateErrorCode | null {
  let switches = 0
  let secrets = 0
  for (const placeholder of placeholders) {
    if (!isSwitch(placeholder)) {
      if (!PLACEHOLDER_VALUES.has(placeholder)) return 'unsupported_placeholder'
      if (placeholder === SECRET && ++secrets > 1) return 'multiple_secrets'
      continue
    }
    if (++switches > 1) return 'multiple_switches'
    const list = placeholder.match(SWITCH)
    if (list?.[0] !== placeholder || list[1].split(',').length > MAX_SERVERS) return 'invalid_switch'
  }
  return /[{}]/.test(template.replace(PLACEHOLDER, '')) ? 'unsupported_placeholder' : null
}

/** Requires exactly one way to name a tile: grid position, quadkey or extent. */
function checkAddressing(placeholders: string[]): TileTemplateErrorCode | null {
  const has = (placeholder: string) => placeholders.includes(placeholder)
  const row = has('{y}')
  const rowFromBottom = has(ROW_FROM_BOTTOM)
  const grid = has('{z}') || has('{x}') || row || rowFromBottom
  const ways = [grid, has('{quadkey}'), has(EXTENT)].filter(Boolean).length
  if (ways > 1 || (row && rowFromBottom)) return 'tile_address_ambiguous'
  if (ways === 0 || (grid && !(has('{z}') && has('{x}') && (row || rowFromBottom)))) return 'tile_address_missing'
  return (has('{width}') || has('{height}')) && !has(EXTENT) ? 'size_without_bbox' : null
}

/** `{time}` has to be the whole parameter `TIME={time}` of a map service, only once, so that it can be left out. */
function checkTime(template: string, placeholders: string[]): TileTemplateErrorCode | null {
  if (!usesTime(template)) return null
  const { parts } = splitQuery(template)
  const named = parts.filter(part => /^time(?:=|$)/i.test(part))
  const once = template.split(TIME).length === 2 && named.length === 1 && isTimeParameter(named[0])
  return once && placeholders.includes(EXTENT) ? null : 'invalid_time_placeholder'
}

// Web Mercator under its current code and the ones it had before, also as URN
// or address of the code.
const WEB_MERCATOR =
  /^(?:EPSG:|ESRI:|urn:ogc:def:crs:EPSG:[^:]*:|https?:\/\/www\.opengis\.net\/def\/crs\/EPSG\/[^/]+\/)?(?:3857|900913|102100|102113)$/i

/** True for the projection of the map, under any of its names. */
export const isWebMercator = (projection: string): boolean => WEB_MERCATOR.test(projection)

/** Rejects a map service that is asked for another projection than the map uses. */
function hasOtherProjection(address: URL): boolean {
  return [...address.searchParams].some(
    ([name, value]) => /^(?:crs|srs|bboxsr|imagesr)$/i.test(name) && !isWebMercator(value),
  )
}

// What browsers and the API read differently: a backslash, control characters
// and a percent sign that escapes nothing.
// biome-ignore lint/suspicious/noControlCharactersInRegex: control characters are what it looks for
const AMBIGUOUS_CHARACTERS = /[\\\x00-\x1f\x7f]|%(?![0-9a-f]{2})/i

/** Host name and port, without characters that a host name cannot contain and without port 0. */
const HOST =
  /^https?:\/\/(?:\[[0-9a-f:.]+\]|(?!\.+(?::|[/?#]|$))[^\s[\]:%<>^|"`/?#]+)(?::(?!0+(?:[/?#]|$))[0-9]*)?(?:[/?#]|$)/i

/**
 * The usual names of the own machine, from which neither the browser nor the
 * Skadia server loads maps. The API knows all such addresses.
 */
const OWN_MACHINE = /^(?:localhost|.+\.localhost|127\.[0-9.]+|0\.0\.0\.0|\[::1?\])\.?$/

const isOnOwnMachine = (address: string): boolean =>
  URL.canParse(address) && OWN_MACHINE.test(new URL(address).hostname)

function checkAddress(template: string, proxied: boolean): TileTemplateErrorCode | null {
  const [, scheme, host] = template.match(/^(https?):\/\/(?=[^/])([^/\\?#]*)/i) ?? []
  if (scheme === undefined) return 'invalid_url'
  if (host.match(PLACEHOLDER)?.some(placeholder => !isSwitch(placeholder))) return 'placeholder_in_host'
  if (host.includes('@')) return 'credentials_in_url'
  const samples = expandSwitch(template).map(server => fillTileTemplate(server, { z: 1, x: 0, y: 0 }, TILE_SIZE) ?? '')
  if (scheme.toLowerCase() === 'http' && !proxied) {
    return samples.some(isOnOwnMachine) ? 'private_address_blocked' : 'proxy_required'
  }
  if (AMBIGUOUS_CHARACTERS.test(template)) return 'invalid_url'
  if (!samples.every(sample => HOST.test(sample) && URL.canParse(sample))) return 'invalid_url'
  if (usesTileExtent(template) && samples.some(sample => hasOtherProjection(new URL(sample)))) {
    return 'unsupported_projection'
  }
  return hasSecretPlaceholder(template) && !proxied ? 'secret_requires_proxy' : null
}

/**
 * Checks the form of a new or changed tile address. Whether its server may be
 * used is decided by the API. `proxied` tells whether the Skadia server loads
 * the tiles, which it can also do over http.
 */
export function tileTemplateError(address: string, proxied: boolean): TileTemplateErrorCode | null {
  const template = address.trim()
  // Characters, not UTF-16 units, like the API and the database.
  if ([...template].length > MAX_LENGTH) return 'url_template_too_long'
  const placeholders = template.match(PLACEHOLDER) ?? []
  const addressing = tileAddressingPart(template).match(PLACEHOLDER) ?? []
  return (
    checkPlaceholders(placeholders, template) ??
    checkAddressing(addressing) ??
    checkTime(template, addressing) ??
    checkAddress(template, proxied)
  )
}

/** A tile address, who loads from it and what for. */
export interface TileSourceChoice {
  url_template?: string | null
  proxy_through_backend: boolean
  role: MapLayerRole
}

/**
 * Checks the address in a layer form as it will be saved: the form translates
 * other notations when the field is left. What the layer already has stays
 * valid even if a new address would not be. Null while nothing is entered.
 */
export function changedTileTemplateError(
  form: TileSourceChoice,
  stored: TileSourceChoice | null | undefined,
): TileTemplateErrorCode | null {
  const entered = form.url_template?.trim() ?? ''
  const proxied = form.proxy_through_backend
  const unchanged = entered === stored?.url_template?.trim() && proxied === stored.proxy_through_backend
  if (entered === '' || (unchanged && form.role === stored.role)) return null
  const { template } = translateTileTemplate(entered)
  if (usesTime(template) && (proxied || form.role === 'base')) return 'time_requires_direct_overlay'
  return unchanged ? null : tileTemplateError(template, proxied)
}

/** Notations of other map programs and what they mean here. */
const OTHER_NOTATIONS: readonly [string, string][] = [
  ['{zoom}', '{z}'],
  ['{r}', '{ratio}'],
  ['{bbox}', EXTENT],
  ['{w},{s},{e},{n}', EXTENT],
  ['{proj}', 'EPSG:3857'],
  ['{wkid}', '3857'],
]

/** Kind of server with optional zoom limits before the address: `tms[3,18]:`, `tms[3-18]:`, `wms:`. */
const KIND_PREFIX = /^\s*(?:tms|wms)(?:\[(?:(\d{1,2})[,-])?(\d{1,2})\])?:(?=https?:\/\/)/i

/** Largest zoom limit a layer can have. */
export const MAX_ZOOM_LIMIT = 24

/** Curly brackets as an address copied from a browser contains them. */
const ESCAPED_BRACKETS = /%7B([^{}%]+)%7D/gi

const KNOWN_PLACEHOLDERS = new Set([
  ...PLACEHOLDER_VALUES.keys(),
  ...OTHER_NOTATIONS.flatMap(([other]) => other.match(PLACEHOLDER) ?? []),
])

/** Restores the brackets of placeholders. Others belong to the address, for example around an ID. */
function unescapePlaceholders(address: string): string {
  return address.replace(ESCAPED_BRACKETS, (escaped, name) => {
    const placeholder = `{${name}}`
    return KNOWN_PLACEHOLDERS.has(placeholder) || isSwitch(placeholder) ? placeholder : escaped
  })
}

function zoomLimits(min: string | undefined, max: string | undefined): { minZoom?: number; maxZoom?: number } {
  const limits = {
    ...(min && { minZoom: Math.min(Number(min), MAX_ZOOM_LIMIT) }),
    ...(max && { maxZoom: Math.min(Number(max), MAX_ZOOM_LIMIT) }),
  }
  return (limits.minZoom ?? 0) > (limits.maxZoom ?? MAX_ZOOM_LIMIT) ? {} : limits
}

/**
 * Turns an address copied from another map program into the form Skadia uses.
 * An address that already has it comes back unchanged.
 */
export function translateTileTemplate(address: string): { template: string; minZoom?: number; maxZoom?: number } {
  const prefix = address.match(KIND_PREFIX)
  let template = unescapePlaceholders(prefix ? address.slice(prefix[0].length) : address)
  for (const [other, own] of OTHER_NOTATIONS) template = template.replaceAll(other, own)
  return { template, ...zoomLimits(prefix?.[1], prefix?.[2]) }
}
