// Reads the capabilities of a map service (WMS 1.1.1 and 1.3.0) and turns
// chosen layers into the settings of a map layer.
import type { MapLayerRole } from '@/api/mapLayers'
import type { MapArea } from '@/lib/mapLayerArea'
import type { MapLayerForm } from '@/lib/mapLayerForm'
import { addressText, imageAddress } from '@/lib/mapServiceAddress'
import {
  boundingArea,
  children,
  type ChosenLayer,
  type Credit,
  descend,
  identifier,
  isShownImage,
  isWebAddress,
  type LayerProblem,
  link,
  onlyOpaque,
  type MapService,
  type MapServiceLayer,
  PIXEL,
  positive,
  preferredFormat,
  rasterForm,
  terms,
  text,
  uniqueStyles,
} from '@/lib/serviceCapabilities'
import { DEFAULT_MAX_ZOOM, isWebMercator, metresPerPixel } from '@/lib/tileTemplate'
import { wmsTileTemplate } from '@/lib/wmsAddress'

interface WmsLayer extends MapServiceLayer {
  /** Codes under which the service offers the projection of the map, the usual one first. */
  projections: string[]
  area: MapArea | null
  minZoom: number
  maxZoom: number
  credit: Credit | null
}

/** What the address of every map of a service is made of. */
interface WmsRequests {
  version: '1.1.1' | '1.3.0'
  provider: string | null
  /** Where images are requested. */
  address: string
  formats: string[]
  tileSize: 256 | 512
  /** The service draws no images as large as a tile. */
  tooSmall: boolean
}

/** The area of a layer inside the map, undefined when the layer names none. */
function ownArea(layer: Element): MapArea | null | undefined {
  const box = descend(layer, 'EX_GeographicBoundingBox')
  if (box) {
    const sides = ['westBoundLongitude', 'southBoundLatitude', 'eastBoundLongitude', 'northBoundLatitude']
    return boundingArea(sides.map(side => text(box, side)))
  }
  const oldBox = descend(layer, 'LatLonBoundingBox')
  return oldBox ? boundingArea(['minx', 'miny', 'maxx', 'maxy'].map(side => oldBox.getAttribute(side))) : undefined
}

/** Metres that one pixel covers at the ends of the scale range, null for no limit. */
interface Resolutions {
  finest: number | null
  coarsest: number | null
}

function ownResolutions(layer: Element): Partial<Resolutions> {
  // The older version names the diagonal of a pixel.
  const [hint] = children(layer, 'ScaleHint')
  if (hint) {
    const side = (name: string) => {
      const diagonal = positive(hint.getAttribute(name))
      return diagonal && diagonal / Math.SQRT2
    }
    return { finest: side('min'), coarsest: side('max') }
  }
  const own: Partial<Resolutions> = {}
  for (const [key, name] of [
    ['finest', 'MinScaleDenominator'],
    ['coarsest', 'MaxScaleDenominator'],
  ] as const) {
    if (descend(layer, name) === null) continue
    const scale = positive(text(layer, name))
    own[key] = scale && scale * PIXEL
  }
  return own
}

/** Zoom levels at which the service draws, null when none lies in its range. */
function zoomRange({ finest, coarsest }: Resolutions, tileSize: number): [min: number, max: number] | null {
  // Rounding must not cost the level that a limit lies on.
  const tolerance = 1e-6
  const zoom = (resolution: number) => Math.log2(metresPerPixel(tileSize) / resolution)
  const min = coarsest === null ? 0 : Math.max(0, Math.ceil(zoom(coarsest) - tolerance))
  const max = finest === null ? DEFAULT_MAX_ZOOM : Math.min(DEFAULT_MAX_ZOOM, Math.floor(zoom(finest) + tolerance))
  return min <= max ? [min, max] : null
}

/** What a layer takes over from the groups it is in. */
interface Inherited {
  groups: string[]
  /** Only names of the projection of the map, the usual one first. */
  projections: string[]
  styles: MapServiceLayer['styles']
  legend: string | undefined
  opaque: boolean
  /** The service only draws the whole layer. */
  whole: boolean
  /** Width and height that the service draws the layer in, null for any. */
  fixedSize: [width: number | null, height: number | null]
  area: MapArea | null
  resolutions: Resolutions
  times: string | null
  credit: Credit | null
}

function ownCredit(layer: Element): Credit | null {
  const attribution = descend(layer, 'Attribution')
  const title = attribution && text(attribution, 'Title')
  if (!title) return null
  const url = link(descend(attribution, 'OnlineResource'))
  return { title, url: url && isWebAddress(url) ? url : null }
}

/** The values of the time dimension. The older version writes them in an element of their own. */
function ownTimes(layer: Element): string | null {
  const [values] = children(layer, 'Extent', 'Dimension').filter(
    dimension => dimension.getAttribute('name')?.toLowerCase() === 'time' && dimension.textContent?.trim(),
  )
  return values?.textContent?.trim() ?? null
}

const isUsual = (code: string) => code.toUpperCase() === 'EPSG:3857'

function withOwnProjections(layer: Element, inherited: string[]): string[] {
  // Version 1.1.1 may list several in one element.
  const own = children(layer, 'CRS', 'SRS')
    .flatMap(code => (code.textContent ?? '').trim().split(/\s+/))
    .filter(isWebMercator)
  if (own.length === 0) return inherited
  return [...new Set([...inherited, ...own])].sort((a, b) => Number(isUsual(b)) - Number(isUsual(a)))
}

/** Address of the image with the legend of a style. */
function legendOf(style: Element): string | undefined {
  const image = children(style, 'LegendURL').find(legend => isShownImage(text(legend, 'Format') ?? ''))
  return (image && link(descend(image, 'OnlineResource'))) || undefined
}

function withOwnStyles(layer: Element, inherited: Inherited['styles']): Inherited['styles'] {
  const own = children(layer, 'Style').flatMap(style => {
    const name = identifier(style, 'Name')
    return name ? [{ name, title: text(style, 'Title') ?? name, legend: legendOf(style) }] : []
  })
  return own.length === 0 ? inherited : uniqueStyles([...inherited, ...own])
}

/** Value of a yes or no attribute, undefined when the layer does not have it. */
function flag(layer: Element, name: string): boolean | undefined {
  const value = layer.getAttribute(name)
  return value === null ? undefined : /^(?:1|true)$/i.test(value)
}

function ownSize(layer: Element, name: string, inherited: number | null): number | null {
  const own = layer.getAttribute(name)
  return own === null ? inherited : positive(own)
}

/** What a layer has together with what it takes over from the groups it is in. */
function inherit(layer: Element, from: Inherited): Inherited {
  const area = ownArea(layer)
  // Services usually draw a layer in the first of its styles.
  const [first] = children(layer, 'Style')
  return {
    groups: from.groups,
    projections: withOwnProjections(layer, from.projections),
    styles: withOwnStyles(layer, from.styles),
    legend: first ? legendOf(first) : from.legend,
    opaque: flag(layer, 'opaque') ?? from.opaque,
    whole: flag(layer, 'noSubsets') ?? from.whole,
    // Zero stands for any size.
    fixedSize: [ownSize(layer, 'fixedWidth', from.fixedSize[0]), ownSize(layer, 'fixedHeight', from.fixedSize[1])],
    area: area === undefined ? from.area : area,
    resolutions: { ...from.resolutions, ...ownResolutions(layer) },
    times: ownTimes(layer) ?? from.times,
    credit: ownCredit(layer) ?? from.credit,
  }
}

/** Collects the layers that can be requested, a group before what it contains. */
function readLayer(layer: Element, from: Inherited, requests: WmsRequests, found: WmsLayer[]): void {
  const name = identifier(layer, 'Name')
  const title = text(layer, 'Title') ?? name ?? ''
  const here = inherit(layer, from)
  const inside = children(layer, 'Layer')
  if (name) {
    const zoom = zoomRange(here.resolutions, requests.tileSize)
    const problems: [LayerProblem, boolean][] = [
      ['format', preferredFormat(requests.formats, 'overlay') === undefined],
      ['size', here.whole || here.fixedSize.some(side => side !== null) || requests.tooSmall],
      ['projection', here.projections.length === 0],
      ['scale', zoom === null],
    ]
    found.push({
      name,
      title,
      groups: here.groups,
      isGroup: inside.length > 0,
      styles: here.styles,
      legend: here.legend,
      opaque: here.opaque || onlyOpaque(requests.formats),
      projections: here.projections,
      area: here.area,
      minZoom: zoom?.[0] ?? 0,
      maxZoom: zoom?.[1] ?? DEFAULT_MAX_ZOOM,
      credit: here.credit,
      times: here.times,
      problem: problems.find(([, applies]) => applies)?.[0] ?? null,
    })
  }
  const outermost = layer.parentElement?.localName === 'Capability'
  const groups = outermost || !title ? here.groups : [...here.groups, title]
  for (const child of inside) readLayer(child, { ...here, groups }, requests, found)
}

/** Versions and what their documents are called. */
const DOCUMENTS: Record<string, { version: WmsRequests['version']; pattern: RegExp } | undefined> = {
  WMS_Capabilities: { version: '1.3.0', pattern: /^1\.3\.\d$/ },
  WMT_MS_Capabilities: { version: '1.1.1', pattern: /^1\.1\.\d$/ },
}

const NOTHING_INHERITED: Inherited = {
  groups: [],
  projections: [],
  styles: [],
  legend: undefined,
  opaque: false,
  whole: false,
  fixedSize: [null, null],
  area: null,
  resolutions: { finest: null, coarsest: null },
  times: null,
  credit: null,
}

/** The service that `root` describes, null when it is not a supported one. */
export function parseWmsCapabilities(root: Element, entered: URL): MapService | null {
  const document = DOCUMENTS[root.localName]
  if (!document?.pattern.test(root.getAttribute('version') ?? '')) return null
  const getMap = descend(root, 'Capability', 'Request', 'GetMap')
  const formats = getMap ? children(getMap, 'Format').map(format => (format.textContent ?? '').trim()) : []
  const provider =
    text(root, 'Service', 'ContactInformation', 'ContactPersonPrimary', 'ContactOrganization') ??
    text(root, 'Service', 'Title')
  const largest = Math.min(
    ...['MaxWidth', 'MaxHeight'].map(name => positive(text(root, 'Service', name)) ?? Number.POSITIVE_INFINITY),
  )
  const images = getMap && link(descend(getMap, 'DCPType', 'HTTP', 'Get', 'OnlineResource'))
  const requests: WmsRequests = {
    version: document.version,
    provider,
    address: addressText(imageAddress(images, entered)),
    formats,
    tileSize: largest < 512 ? 256 : 512,
    tooSmall: largest < 256,
  }
  const layers: WmsLayer[] = []
  const outermost = descend(root, 'Capability', 'Layer')
  if (outermost) readLayer(outermost, NOTHING_INHERITED, requests, layers)
  return {
    title: text(root, 'Service', 'Title') ?? entered.host,
    fees: terms(root, 'Service', 'Fees'),
    accessConstraints: terms(root, 'Service', 'AccessConstraints'),
    layers,
    layerLimit: positive(text(root, 'Service', 'LayerLimit')) ?? Number.POSITIVE_INFINITY,
    form: (chosen, role) => layerForm(requests, layers, chosen, role),
  }
}

function unionArea(areas: (MapArea | null)[]): MapArea | null {
  return areas.reduce(
    (all, area) =>
      all &&
      area && [
        Math.min(all[0], area[0]),
        Math.min(all[1], area[1]),
        Math.max(all[2], area[2]),
        Math.max(all[3], area[3]),
      ],
  )
}

function layerForm(
  service: WmsRequests,
  all: WmsLayer[],
  chosen: ChosenLayer[],
  role: MapLayerRole,
): MapLayerForm<'raster_tiles'> | null {
  const layers = chosen.map(({ layer }) => all[layer])
  const projection = layers[0].projections.find(code => layers.every(layer => layer.projections.includes(code)))
  if (projection === undefined) return null
  return rasterForm({
    titles: layers.map(layer => layer.title),
    role,
    address: wmsTileTemplate(service.address, {
      version: service.version,
      layers: layers.map(layer => layer.name),
      styles: chosen.map(({ style }) => style),
      projection,
      format: preferredFormat(service.formats, role),
      transparent: role === 'overlay',
      withTime: role === 'overlay' && layers.some(layer => layer.times !== null),
    }),
    provider: service.provider,
    credits: layers.flatMap(layer => layer.credit ?? []),
    minZoom: Math.min(...layers.map(layer => layer.minZoom)),
    maxZoom: Math.max(...layers.map(layer => layer.maxZoom)),
    tileSize: service.tileSize,
    area: unionArea(layers.map(layer => layer.area)),
  })
}
