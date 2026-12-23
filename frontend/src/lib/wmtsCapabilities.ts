// Reads the capabilities of a tile service (WMTS 1.0.0) and turns a layer into
// the settings of a map layer. Its tiles have to lie in the grid of the map.
import type { MapLayerRole } from '@/api/mapLayers'
import type { MapArea } from '@/lib/mapLayerArea'
import type { MapLayerForm } from '@/lib/mapLayerForm'
import { addressText, imageAddress, isDocument, tileAddress } from '@/lib/mapServiceAddress'
import {
  boundingArea,
  children,
  descend,
  identifier,
  type LayerProblem,
  link,
  type MapService,
  type MapServiceLayer,
  onlyOpaque,
  PIXEL,
  positive,
  preferredFormat,
  rasterForm,
  terms,
  text,
  uniqueStyles,
} from '@/lib/serviceCapabilities'
import { HALF_WORLD, isWebMercator, MAX_ZOOM_LIMIT, metresPerPixel, tileTemplateError } from '@/lib/tileTemplate'
import { addParameters, queryValue } from '@/lib/wmsAddress'

/** A level of a tile grid that is the same as a zoom level of the map. */
interface Level {
  name: string
  zoom: number
  tileSize: 256 | 512
}

/** The part of a tile grid that the map can use. */
interface Grid {
  name: string
  /** What stands before the zoom level in the names of the levels. */
  prefix: string
  tileSize: 256 | 512
  minZoom: number
  maxZoom: number
}

type GridResult = { grid: Grid } | { problem: LayerProblem }

/** The level of the map that a level of the grid is the same as, null for none. */
function mapLevel(level: Element): Level | null {
  const scale = positive(text(level, 'ScaleDenominator'))
  const [left, top] = (text(level, 'TopLeftCorner') ?? '').split(' ').map(Number)
  const [width, height] = ['TileWidth', 'TileHeight'].map(side => Number(text(level, side)))
  if (scale === null || (width !== 256 && width !== 512) || height !== width) return null
  const resolution = scale * PIXEL
  const exact = Math.log2(metresPerPixel(width) / resolution)
  const zoom = Math.round(exact)
  // Services round scales to two decimals, which is most for the finest level.
  const sameScale = Math.abs(exact - zoom) < 1e-5
  // A corner that is off by a tenth of a pixel cannot be seen.
  const tolerance = Math.max(1, resolution / 10)
  const sameCorner = Math.abs(left + HALF_WORLD) < tolerance && Math.abs(top - HALF_WORLD) < tolerance
  if (zoom < 0 || zoom > MAX_ZOOM_LIMIT || !sameScale || !sameCorner) return null
  return { name: identifier(level, 'Identifier') ?? '', zoom, tileSize: width }
}

/** What stands before the zoom level in the names of the levels, null when they are not built like that. */
function namePrefix(levels: Level[]): string | null {
  const [{ zoom: first, name }] = levels
  const prefix = name.endsWith(String(first)) ? name.slice(0, -String(first).length) : ''
  return levels.every(level => level.name === `${prefix}${level.zoom}`) ? prefix : null
}

/** The longest run of levels without a gap and with tiles of one size. */
function longestRun(levels: Level[]): Level[] {
  let longest: Level[] = []
  let run: Level[] = []
  for (const level of [...levels].sort((a, b) => a.tileSize - b.tileSize || a.zoom - b.zoom)) {
    const last = run.at(-1)
    const continues = last && last.tileSize === level.tileSize && last.zoom + 1 === level.zoom
    run = continues ? [...run, level] : [level]
    if (run.length > longest.length) longest = run
  }
  return longest
}

/** A tile grid of the service as far as it matches the one of the map. */
interface TileSet {
  name: string
  /** Null in another projection. */
  levels: Level[] | null
}

function readTileSet(set: Element): TileSet {
  // The name of the projection can contain a version, which can contain a colon itself. Some
  // services leave it out together with its colon. With WMS the name is part of the address,
  // so only a short one works there.
  const projection = text(set, 'SupportedCRS')?.replace(/^urn:(?:x-)?ogc:def:crs:EPSG:(?:.*:)?(?=\d+$)/i, 'EPSG:')
  const levels = projection && isWebMercator(projection) ? children(set, 'TileMatrix').map(mapLevel) : null
  return { name: identifier(set, 'Identifier') ?? '', levels: levels?.filter(level => level !== null) ?? null }
}

/** The levels of a grid that a layer has tiles for. */
function layerGrid(set: TileSet | undefined, linked: Element): GridResult {
  if (!set?.levels) return { problem: 'projection' }
  if (set.levels.length === 0) return { problem: 'grid' }
  const limits = descend(linked, 'TileMatrixSetLimits')
  const names = limits && new Set(children(limits, 'TileMatrixLimits').map(level => identifier(level, 'TileMatrix')))
  const levels = longestRun(set.levels.filter(({ name }) => names === null || names.has(name)))
  if (levels.length === 0) return { problem: 'scale' }
  const prefix = namePrefix(levels)
  if (prefix === null) return { problem: 'levelNames' }
  const [{ zoom: minZoom, tileSize }] = levels
  return { grid: { name: set.name, prefix, tileSize, minZoom, maxZoom: minZoom + levels.length - 1 } }
}

/** How close a problem is to a layer that can be shown; the reason that helps most is named. */
const CLOSENESS: LayerProblem[] = ['projection', 'grid', 'scale', 'levelNames']

function chooseGrid(layer: Element, sets: Map<string, TileSet>): GridResult {
  const usable: Grid[] = []
  let problem: LayerProblem = 'projection'
  for (const linked of children(layer, 'TileMatrixSetLink')) {
    const result = layerGrid(sets.get(identifier(linked, 'TileMatrixSet') ?? ''), linked)
    if ('grid' in result) usable.push(result.grid)
    else if (CLOSENESS.indexOf(result.problem) > CLOSENESS.indexOf(problem)) problem = result.problem
  }
  // The grid with the most levels, then tiles of the usual size.
  const levels = ({ minZoom, maxZoom }: Grid) => maxZoom - minZoom
  usable.sort((a, b) => levels(b) - levels(a) || a.tileSize - b.tileSize)
  return usable.length > 0 ? { grid: usable[0] } : { problem }
}

/** Fills in the placeholders of a tile template, null when the value of one is unknown. */
function fillResource(template: string, values: Map<string, string | null>): string | null {
  let known = true
  const filled = template.replace(/\{([^{}]*)\}/g, (placeholder, name: string) => {
    const value = values.get(name.toLowerCase())
    if (value == null) known = false
    return value ?? placeholder
  })
  return known ? filled : null
}

interface Dimension {
  name: string
  /** Value that the service uses on its own. */
  usual: string | null
}

/** A date is the newest one at the moment. This word asks for the newest one at any time. */
const lasting = (value: string | null): string | null =>
  value && /^(?:19|20)\d{2}-?(?:0[1-9]|1[0-2])/.test(value) ? 'default' : value

/** Where the tiles of a layer are and what the form says about them. */
interface TileLayer extends MapServiceLayer {
  /** Address for a style, null when the service needs values that nobody knows. */
  address: (style: string, role: MapLayerRole) => string | null
  grid: Grid | null
  area: MapArea | null
}

/** What all layers of a service share. */
interface TileRequests {
  entered: URL
  sets: Map<string, TileSet>
  /** Where tiles are requested with parameters, null when the service only has templates. */
  address: URL | null
  /** Where to try it for layers without a template when the service does not say how it is asked. */
  guess: URL | null
}

/** What the address of a tile is made of. */
interface TileParts {
  layer: string
  style: string
  format: string
  grid: Grid
  dimensions: Dimension[]
}

/** Address from the templates of a layer, null when none can be filled in. */
function resourceAddress(templates: string[], entered: URL, parts: TileParts): string | null {
  const { layer, style, grid, dimensions } = parts
  const values = new Map([
    ...dimensions.map(({ name, usual }) => {
      const value = lasting(usual)
      return [name.toLowerCase(), value && encodeURIComponent(value)] as const
    }),
    ['layer', encodeURIComponent(layer)] as const,
    ['style', encodeURIComponent(style)] as const,
    ['tilematrixset', encodeURIComponent(grid.name)] as const,
    ['tilematrix', `${encodeURIComponent(grid.prefix)}{z}`] as const,
    ['tilerow', '{y}'] as const,
    ['tilecol', '{x}'] as const,
  ])
  for (const template of templates) {
    const filled = fillResource(template, values)
    const address = filled && tileAddress(filled, entered)
    if (address && isTileAddress(address)) return address
  }
  return null
}

/** Address with parameters. The service itself uses the usual value of a dimension that is not named. */
function requestAddress(service: URL, { layer, style, format, grid, dimensions }: TileParts): string | null {
  if (dimensions.some(({ usual }) => usual === null)) return null
  const address = addParameters(addressText(service), [
    'SERVICE=WMTS',
    'REQUEST=GetTile',
    'VERSION=1.0.0',
    `LAYER=${queryValue(layer)}`,
    `STYLE=${queryValue(style)}`,
    `FORMAT=${queryValue(format)}`,
    `TILEMATRIXSET=${queryValue(grid.name)}`,
    `TILEMATRIX=${queryValue(grid.prefix)}{z}`,
    'TILEROW={y}',
    'TILECOL={x}',
  ])
  return isTileAddress(address) ? address : null
}

/** False for an address a map cannot use. One that is only too long is explained when it is chosen. */
function isTileAddress(address: string): boolean {
  const error = tileTemplateError(address, false)
  return error === null || error === 'url_template_too_long'
}

function readLayer(layer: Element, name: string, service: TileRequests): TileLayer {
  const ownStyles = children(layer, 'Style').map(style => ({
    name: identifier(style, 'Identifier') ?? '',
    title: text(style, 'Title'),
    isDefault: /^(?:1|true)$/.test(style.getAttribute('isDefault') ?? ''),
  }))
  const defaultStyle = (ownStyles.find(({ isDefault }) => isDefault) ?? ownStyles[0])?.name ?? ''
  const templates = children(layer, 'ResourceURL')
    .filter(resource => resource.getAttribute('resourceType') === 'tile')
    .map(resource => ({
      format: resource.getAttribute('format') ?? '',
      template: resource.getAttribute('template') ?? '',
    }))
  const dimensions = children(layer, 'Dimension').map(dimension => ({
    name: identifier(dimension, 'Identifier') ?? '',
    usual: identifier(dimension, 'Default'),
  }))
  const listed = children(layer, 'Format').map(format => (format.textContent ?? '').trim())
  const parameters = service.address ?? (templates.length === 0 ? service.guess : null)
  const requested = parameters ? listed : []
  const formats = [...new Set([...templates.map(({ format }) => format), ...requested])]
  const chosenGrid = chooseGrid(layer, service.sets)
  const grid = 'grid' in chosenGrid ? chosenGrid.grid : null
  const box = descend(layer, 'WGS84BoundingBox')

  function address(style: string, role: MapLayerRole): string | null {
    if (grid === null) return null
    // A format can be listed without a way to request it.
    const left = [...formats]
    for (let format = preferredFormat(left, role); format; format = preferredFormat(left, role)) {
      const parts: TileParts = { layer: name, style: style || defaultStyle, format, grid, dimensions }
      const ofFormat = templates.filter(resource => resource.format === format).map(({ template }) => template)
      const found =
        resourceAddress(ofFormat, service.entered, parts) ??
        (parameters && requested.includes(format) ? requestAddress(parameters, parts) : null)
      if (found) return found
      left.splice(left.indexOf(format), 1)
    }
    return null
  }

  function problem(): LayerProblem | null {
    // Without a way to request tiles their formats do not matter.
    if (preferredFormat([...formats, ...listed], 'overlay') === undefined) return 'format'
    if ('problem' in chosenGrid) return chosenGrid.problem
    return address('', 'overlay') === null ? 'parameters' : null
  }

  return {
    name,
    title: text(layer, 'Title') ?? name,
    groups: [],
    isGroup: false,
    styles: uniqueStyles(
      ownStyles.filter(style => style.name).map(style => ({ name: style.name, title: style.title ?? style.name })),
    ),
    problem: problem(),
    address,
    grid,
    area: box && boundingArea([...corner(box, 'LowerCorner'), ...corner(box, 'UpperCorner')]),
    opaque: onlyOpaque(formats),
    times: null,
  }
}

const corner = (box: Element, name: string): (string | undefined)[] => {
  const [longitude, latitude] = (text(box, name) ?? '').split(' ')
  return [longitude, latitude]
}

/** The ways a service names for requests of an operation; without any it takes parameters. */
const encodings = (get: Element): string[] =>
  children(get, 'Constraint')
    .filter(constraint => constraint.getAttribute('name') === 'GetEncoding')
    .flatMap(constraint => children(constraint, 'AllowedValues'))
    .flatMap(values => children(values, 'Value'))
    .map(value => (value.textContent ?? '').trim().toUpperCase())

/** Where the service takes requests for tiles with parameters, null for nowhere. */
function parameterAddress(root: Element, entered: URL): URL | null {
  const operations = descend(root, 'OperationsMetadata')
  const get = (operations ? children(operations, 'Operation') : [])
    .filter(operation => operation.getAttribute('name') === 'GetTile')
    .flatMap(operation => children(operation, 'DCP'))
    .flatMap(platform => children(platform, 'HTTP'))
    .flatMap(http => children(http, 'Get'))
    .find(candidate => encodings(candidate).length === 0 || encodings(candidate).includes('KVP'))
  return get ? imageAddress(link(get), entered) : null
}

function layerForm(
  provider: string | null,
  { title, address, grid, area }: TileLayer,
  style: string,
  role: MapLayerRole,
): MapLayerForm<'raster_tiles'> | null {
  const url = address(style, role)
  if (url === null || grid === null) return null
  const { tileSize, minZoom, maxZoom } = grid
  return rasterForm({ titles: [title], role, address: url, provider, credits: [], tileSize, minZoom, maxZoom, area })
}

/** The service that `root` describes, null when it is not a tile service. */
export function parseWmtsCapabilities(root: Element, entered: URL): MapService | null {
  if (root.localName !== 'Capabilities' || !root.namespaceURI?.startsWith('http://www.opengis.net/wmts/')) return null
  const contents = descend(root, 'Contents')
  const sets = contents ? children(contents, 'TileMatrixSet') : []
  const service: TileRequests = {
    entered,
    sets: new Map(sets.map(readTileSet).map(set => [set.name, set])),
    address: parameterAddress(root, entered),
    // The address of a file does not take requests.
    guess: descend(root, 'OperationsMetadata') || isDocument(entered) ? null : entered,
  }
  const layers = (contents ? children(contents, 'Layer') : []).flatMap(layer => {
    const name = identifier(layer, 'Identifier')
    return name ? [readLayer(layer, name, service)] : []
  })
  const title = text(root, 'ServiceIdentification', 'Title')
  const provider = text(root, 'ServiceProvider', 'ProviderName') ?? title
  return {
    title: title ?? entered.host,
    fees: terms(root, 'ServiceIdentification', 'Fees'),
    accessConstraints: terms(root, 'ServiceIdentification', 'AccessConstraints'),
    layers,
    layerLimit: 1,
    form: ([{ layer, style }], role) => layerForm(provider, layers[layer], style, role),
  }
}
