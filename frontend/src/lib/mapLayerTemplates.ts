// Ready-made settings for official map services. A template only fills in the
// layer form; what is saved is a normal layer without a link to its template.
//
// Every entry needs a license that allows showing the map in other
// applications. License, attribution, extent and zoom range come from the
// service or its product page. `checked` records when this catalog metadata
// was checked; it does not certify current availability or browser access for
// every template.
import type { TFunction } from 'i18next'
import type { UserMapLayer } from '@/api/mapLayers'
import { escapeHtml } from '@/lib/html'
import type { AreaField, MapArea } from '@/lib/mapLayerArea'
import { layerToForm, type MapLayerForm } from '@/lib/mapLayerForm'

type TemplateLayer = Required<
  Pick<
    UserMapLayer,
    | 'role'
    | 'url_template'
    | 'attribution'
    | 'min_zoom'
    | 'max_zoom'
    | 'tile_size'
    | 'default_opacity'
    | 'labels_peaks'
    | AreaField
  >
>

export interface MapLayerTemplate {
  /** Also the key of its translated name. */
  id: string
  region: 'bavaria'
  topic: 'base' | 'relief' | 'routes' | 'nature' | 'hazards'
  layer: TemplateLayer
  license: { name: string; url: string }
  /** The service refuses requests of pages opened without HTTPS. */
  httpsOnly?: true
  /** Page that describes the service. */
  source: string
  /** Day of the last check, YYYY-MM-DD. */
  checked: string
}

const CC_BY = { name: 'CC BY 4.0', url: 'https://creativecommons.org/licenses/by/4.0/' }

/** Attribution with the rights holder linked to its page and the license to its text. */
const attribution = (holder: string, page: string) =>
  `<a href="${page}">${escapeHtml(holder)}</a>, <a href="${CC_BY.url}">${escapeHtml(CC_BY.name)}</a>`

function area([west, south, east, north]: MapArea): Record<AreaField, number> {
  return { bounds_west: west, bounds_south: south, bounds_east: east, bounds_north: north }
}

/**
 * A map service (WMS) as an overlay with transparent background and tiles of
 * 512 pixels. The service draws the first of the layers at the bottom.
 */
function wmsOverlay(
  service: string,
  layers: string[],
  options: Partial<TemplateLayer> & Pick<TemplateLayer, 'min_zoom'>,
) {
  return {
    role: 'overlay' as const,
    url_template:
      `${service}?SERVICE=WMS&VERSION=1.3.0&REQUEST=GetMap&LAYERS=${layers.join(',')}&STYLES=&CRS=EPSG:3857` +
      '&BBOX={bbox-epsg-3857}&WIDTH={width}&HEIGHT={height}&FORMAT=image/png&TRANSPARENT=TRUE',
    max_zoom: 17,
    tile_size: 512,
    default_opacity: 100,
    labels_peaks: false,
    ...options,
  }
}

const SURVEY_HOME = 'https://www.geodaten.bayern.de'

/** Page of a product with its license, services and terms of use. */
const surveyProduct = (name: string) => `https://geodaten.bayern.de/opengeodata/OpenDataDetail.html?pn=${name}`

function surveyBaseMap(
  id: string,
  tiles: string,
  product: string,
  sources: string,
  labelsPeaks: boolean,
): MapLayerTemplate {
  return {
    id,
    region: 'bavaria',
    topic: 'base',
    layer: {
      role: 'base',
      url_template: `https://wmtsod1.bayernwolke.de/wmts/${tiles}/smerc/{z}/{x}/{y}`,
      attribution: attribution(`© Datenquellen: Bayerische Vermessungsverwaltung, ${sources}`, SURVEY_HOME),
      min_zoom: 0,
      max_zoom: 19,
      tile_size: 256,
      default_opacity: 100,
      labels_peaks: labelsPeaks,
      ...area([8.945, 47.248, 13.909, 50.58]),
    },
    license: CC_BY,
    source: surveyProduct(product),
    checked: '2026-12-22',
  }
}

function surveyOverlay(
  id: string,
  topic: MapLayerTemplate['topic'],
  service: string,
  layers: string[],
  product: string,
  options: Partial<TemplateLayer> = {},
): MapLayerTemplate {
  return {
    id,
    region: 'bavaria',
    topic,
    layer: {
      // The services draw nothing or only parts at smaller scales.
      ...wmsOverlay(`https://geoservices.bayern.de/od/wms/${service}`, layers, { min_zoom: 7, ...options }),
      attribution: attribution('Bayerische Vermessungsverwaltung – www.geodaten.bayern.de', SURVEY_HOME),
      ...area([8.891, 46.98, 14.194, 50.716]),
    },
    license: CC_BY,
    source: surveyProduct(product),
    checked: '2026-12-22',
  }
}

function environmentOverlay(
  id: string,
  topic: MapLayerTemplate['topic'],
  service: string,
  layers: string[],
  entry: string,
  bounds: MapArea,
  options: Partial<TemplateLayer> = {},
): MapLayerTemplate {
  return {
    id,
    region: 'bavaria',
    topic,
    layer: {
      // Drawn at every scale; from this zoom on the areas are large enough to be seen.
      ...wmsOverlay(`https://www.lfu.bayern.de/gdi/wms/${service}`, layers, { min_zoom: 5, ...options }),
      attribution: attribution(
        'Datenquelle: Bayerisches Landesamt für Umwelt, www.lfu.bayern.de',
        'https://www.lfu.bayern.de',
      ),
      ...area(bounds),
    },
    license: CC_BY,
    httpsOnly: true,
    source: `https://www.lfu.bayern.de/umweltdaten/geodatendienste/index_wms.htm#${entry}`,
    checked: '2026-12-22',
  }
}

const protectedArea = (id: string, layer: string) =>
  environmentOverlay(
    id,
    'nature',
    'natur/schutzgebiete',
    [layer],
    'a1e025cc4-d4b1-378e-9924-45950aef2334',
    [8.799, 47.156, 14.056, 50.671],
  )

/**
 * The hazard maps start at a scale of about 1:236,000. `layers` goes from the
 * lower hazard class to the higher one, so the higher one is drawn on top.
 */
const groundHazard = (id: string, layers: string[]) =>
  environmentOverlay(
    id,
    'hazards',
    'geologie/georisiken',
    layers,
    'a03f453e2-198a-3fed-b690-5650053ee4fe',
    [8.976, 47.179, 14.016, 50.571],
    { min_zoom: 11, default_opacity: 60 },
  )

const RELIEF = 'dgm/v1/relief'
const ROUTES = 'atkis/v1/freizeitwege'

export const MAP_LAYER_TEMPLATES: readonly MapLayerTemplate[] = [
  surveyBaseMap(
    'bavariaAerial',
    'by_dop',
    'dop20rgb',
    'Europäische Union, enthält Copernicus Sentinel-2 Daten 2018, verarbeitet durch das Bundesamt für Kartographie und Geodäsie (BKG)',
    false,
  ),
  surveyBaseMap('bavariaTopographic', 'by_amtl_karte', 'dtk25', 'GeoBasis-DE / BKG 2021/2023 – Daten verändert', true),
  surveyBaseMap('bavariaWebMap', 'by_webkarte', 'webkarte', 'GeoBasis-DE / BKG 2023 – Daten verändert', true),
  surveyOverlay('bavariaReliefHillshade', 'relief', RELIEF, ['by_relief_schraeglicht'], 'gelaenderelief', {
    default_opacity: 50,
  }),
  surveyOverlay('bavariaReliefCombined', 'relief', RELIEF, ['by_relief_kombiniert'], 'gelaenderelief', {
    default_opacity: 50,
  }),
  surveyOverlay(
    'bavariaHiking',
    'routes',
    ROUTES,
    ['by_fzw_oertliche_wanderwege', 'by_fzw_wanderwege', 'by_fzw_fernwanderwege'],
    'bvv_wanderwege',
  ),
  surveyOverlay(
    'bavariaCycling',
    'routes',
    ROUTES,
    ['by_fzw_radwege', 'by_fzw_fernradwege', 'by_fzw_bfr'],
    'bvv_radwege',
  ),
  surveyOverlay('bavariaMountainbike', 'routes', ROUTES, ['by_fzw_mountainbikewege'], 'bvv_radwege'),
  protectedArea('bavariaNatureReserves', 'naturschutzgebiet'),
  protectedArea('bavariaLandscapeAreas', 'landschaftsschutzgebiet'),
  protectedArea('bavariaHabitats', 'fauna_flora_habitat_gebiet'),
  protectedArea('bavariaBirds', 'vogelschutzgebiet'),
  protectedArea('bavariaNationalParks', 'nationalpark'),
  environmentOverlay(
    'bavariaAvalanches',
    'hazards',
    'wasser/lawinenkataster',
    ['ueberwachte_lawinenstriche', 'nicht_ueberwachte_lawinenstriche'],
    'a0711e8d5-ca37-4d06-b1e7-4d9c8b2c713b',
    [10.012, 47.209, 13.083, 47.844],
  ),
  groundHazard('bavariaRockfall', ['ghk_sturz_o_wald', 'ghk_sturz_m_wald']),
  // Deep landslides are filled areas, shallow ones hatched: first the orange
  // class of both, then the red one, so no fill hides a higher class.
  groundHazard('bavariaLandslides', ['ghk_rutschanf', 'ghk_hang_extrem', 'ghk_tief_rutsch', 'ghk_hang']),
]

/** The template whose address a form contains. */
export function findMapLayerTemplate(
  form: Pick<MapLayerForm, 'source_kind' | 'url_template'>,
): MapLayerTemplate | undefined {
  // The form for administrators keeps the address while another kind of source is selected.
  if (form.source_kind !== 'raster_tiles') return undefined
  return MAP_LAYER_TEMPLATES.find(template => template.layer.url_template === form.url_template)
}

/** Topics whose maps can be taken for more than they are. */
const LIMITED_TOPICS: readonly MapLayerTemplate['topic'][] = ['nature', 'hazards']

/** Key of the text that says what the map of a template cannot tell: in full for the form, short for the map. */
export function mapLayerTemplateNote(
  { topic }: Pick<MapLayerTemplate, 'topic'>,
  length: 'full' | 'short',
): string | null {
  return LIMITED_TOPICS.includes(topic) ? `mapLayerTemplates.notes.${topic}.${length}` : null
}

/**
 * The form fields a template fills in, with its name in the language of the
 * user. What the map cannot tell stands next to the attribution, where everyone
 * who uses the layer sees it. Like the name it stays in the language of the
 * user who creates the layer.
 */
export function mapLayerTemplateForm(template: MapLayerTemplate, t: TFunction): MapLayerForm<'raster_tiles'> {
  const { attribution } = template.layer
  const note = mapLayerTemplateNote(template, 'short')
  return layerToForm({
    ...template.layer,
    attribution: note ? `${attribution}. ${escapeHtml(t(note))}` : attribution,
    source_kind: 'raster_tiles',
    name: t(`mapLayerTemplates.names.${template.id}`),
  })
}
