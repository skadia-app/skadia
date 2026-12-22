import type { TFunction } from 'i18next'
import { ApiError } from '@/api/client'
import type { MapLayer, MapLayerRole, MapLayerSourceKind, UserMapLayer } from '@/api/mapLayers'
import { AREA_FIELDS, type AreaField, parseArea } from '@/lib/mapLayerArea'
import { layerTileSize, layerTileTemplate } from '@/lib/mapLayerSource'
import { addressErrorCode, lowestTileZoom, MAX_ZOOM_LIMIT, TILE_SIZE, translateTileTemplate } from '@/lib/tileTemplate'

/** What the forms for maps of the installation and for own maps have in common. */
export interface MapLayerForm<SourceKind extends MapLayerSourceKind = MapLayerSourceKind>
  extends Record<AreaField, string> {
  name: string
  role: MapLayerRole
  source_kind: SourceKind
  url_template: string
  style_url: string
  attribution: string
  min_zoom: string
  max_zoom: string
  tile_size: number
  default_opacity_pct: string
  labels_peaks: boolean
  /** Only raster tiles can be loaded through the Skadia server. */
  proxy_through_backend: boolean
}

export function emptyLayerForm(role: MapLayerRole): MapLayerForm<'raster_tiles'> {
  return {
    name: '',
    role,
    source_kind: 'raster_tiles',
    url_template: '',
    style_url: '',
    attribution: '',
    min_zoom: '0',
    max_zoom: '22',
    tile_size: TILE_SIZE,
    bounds_west: '',
    bounds_south: '',
    bounds_east: '',
    bounds_north: '',
    default_opacity_pct: '100',
    labels_peaks: false,
    proxy_through_backend: false,
  }
}

/** What a layer needs to be shown in a form. */
type FormLayer = Pick<
  MapLayer,
  | 'name'
  | 'role'
  | 'source_kind'
  | 'url_template'
  | 'style_url'
  | 'attribution'
  | 'min_zoom'
  | 'max_zoom'
  | 'tile_size'
  | 'default_opacity'
  | 'labels_peaks'
  | AreaField
> &
  // A template is a map the browser loads.
  Partial<Pick<MapLayer, 'proxy_through_backend'>>

export function layerToForm<Layer extends FormLayer>(layer: Layer): MapLayerForm<Layer['source_kind']> {
  return {
    name: layer.name,
    role: layer.role,
    source_kind: layer.source_kind,
    url_template: layer.url_template ?? '',
    style_url: layer.style_url ?? '',
    attribution: layer.attribution ?? '',
    min_zoom: layer.min_zoom?.toString() ?? '',
    max_zoom: layer.max_zoom?.toString() ?? '',
    tile_size: layerTileSize(layer),
    bounds_west: layer.bounds_west?.toString() ?? '',
    bounds_south: layer.bounds_south?.toString() ?? '',
    bounds_east: layer.bounds_east?.toString() ?? '',
    bounds_north: layer.bounds_north?.toString() ?? '',
    default_opacity_pct: String(layer.default_opacity ?? 100),
    labels_peaks: layer.labels_peaks ?? false,
    proxy_through_backend: layer.proxy_through_backend ?? false,
  }
}

/**
 * True when the zoom limits cannot be saved. The ones the layer already has are
 * left alone, so an older layer with swapped limits can still be edited.
 */
export function zoomLimitsInvalid(form: MapLayerForm, layer: MapLayer | UserMapLayer | null): boolean {
  const values = layerFormValues(form, layer?.url_template)
  const stored = layer && layerFormValues(layerToForm(layer), layer.url_template)
  const fields = ['source_kind', 'url_template', 'min_zoom', 'max_zoom'] as const
  if (stored && fields.every(field => stored[field] === values[field])) return false
  const min = values.min_zoom ?? 0
  const max = values.max_zoom ?? MAX_ZOOM_LIMIT
  const template = values.source_kind === 'raster_tiles' ? (values.url_template ?? '') : ''
  const rangeChanged = !stored || stored.min_zoom !== values.min_zoom || stored.max_zoom !== values.max_zoom
  const invalidRange =
    rangeChanged && !(Number.isInteger(min) && Number.isInteger(max) && min >= 0 && min <= max && max <= MAX_ZOOM_LIMIT)
  // The generic ordering rule does not retroactively block an unchanged old range.
  return invalidRange || (lowestTileZoom(template, 0) === 1 && max < 1)
}

const SAVE_ERROR_CODES = [
  'name_too_long',
  'attribution_too_long',
  'invalid_zoom_range',
  'proxy_target_not_allowed',
  'proxy_target_blocked',
  'host_resolution_failed',
  'private_address_blocked',
] as const

/** True while the address that belongs to the kind of source is missing. */
export function addressMissing(form: MapLayerForm): boolean {
  if (form.source_kind === 'raster_tiles') return form.url_template.trim() === ''
  return form.source_kind === 'vector_style' && form.style_url.trim() === ''
}

/** Explains the code with which the API refused the values of a form, null for codes without a text. */
export function layerSaveErrorText(code: string, form: MapLayerForm, t: TFunction): string | null {
  // The browser never loads from the home network, but the Skadia server may.
  const throughServer =
    code === 'private_address_blocked' && form.source_kind === 'raster_tiles' && !form.proxy_through_backend
  const addressError = addressErrorCode(throughServer ? 'proxy_required' : code)
  if (addressError) return t(`mapLayers.addressErrors.${addressError}`)
  if (code === 'invalid_bounds') return t('mapLayers.area.invalid')
  const known = SAVE_ERROR_CODES.find(candidate => candidate === code)
  return known ? t(`mapLayers.saveErrors.${known}`) : null
}

/**
 * Explains that somebody else has deleted or changed the layer meanwhile, so
 * its form shows old values. Null for every other error.
 */
export function layerConflictText(err: unknown, t: TFunction): string | null {
  if (!(err instanceof ApiError)) return null
  if (err.status === 404) return t('mapLayers.deletedMeanwhile')
  return err.status === 412 || err.status === 428 ? t('mapLayers.changedMeanwhile') : null
}

/** The area entered in a form. Only raster tiles have one. */
export function formArea(form: MapLayerForm): ReturnType<typeof parseArea> {
  if (form.source_kind !== 'raster_tiles') return { area: null, problem: null }
  return parseArea(AREA_FIELDS.map(field => form[field]))
}

/**
 * The values to save. An emptied field is null, which clears it. The address the
 * layer already has stays as it is, a new one is translated.
 */
export function layerFormValues<SourceKind extends MapLayerSourceKind>(
  form: MapLayerForm<SourceKind>,
  storedAddress?: string | null,
) {
  const raster = form.source_kind === 'raster_tiles'
  const entered = raster ? form.url_template.trim() : ''
  // Leaving the address field translates it, but the form can be sent before that.
  const address =
    entered === storedAddress?.trim()
      ? { template: entered, minZoom: undefined, maxZoom: undefined }
      : translateTileTemplate(entered)
  const [west, south, east, north] = formArea(form).area ?? [null, null, null, null]
  return {
    name: form.name,
    role: form.role,
    source_kind: form.source_kind as SourceKind,
    // Only the address that belongs to the kind of source; the API clears the other.
    url_template: address.template || undefined,
    style_url: form.source_kind === 'vector_style' ? form.style_url.trim() || undefined : undefined,
    attribution: form.attribution || null,
    min_zoom: address.minZoom ?? (form.min_zoom === '' ? null : Number(form.min_zoom)),
    max_zoom: address.maxZoom ?? (form.max_zoom === '' ? null : Number(form.max_zoom)),
    tile_size: raster ? form.tile_size : TILE_SIZE,
    bounds_west: west,
    bounds_south: south,
    bounds_east: east,
    bounds_north: north,
    default_opacity: Number(form.default_opacity_pct),
    labels_peaks: form.labels_peaks,
    proxy_through_backend: raster && form.proxy_through_backend,
  }
}

/** A new external style supplies its own credits and zoom range. */
export function newLayerFormValues<SourceKind extends MapLayerSourceKind>(form: MapLayerForm<SourceKind>) {
  const values = layerFormValues(form)
  return form.source_kind === 'vector_style' ? { ...values, attribution: null, min_zoom: null, max_zoom: null } : values
}

/**
 * The values that differ, so a form does not overwrite what somebody else
 * changed meanwhile. The API takes the sides of the area only together.
 */
export function changedValues<Values extends Record<AreaField, number | null>>(
  values: Values,
  before: Values,
): Partial<Values> {
  const changes: Partial<Values> = {}
  for (const key in values) {
    if (values[key] !== before[key]) changes[key] = values[key]
  }
  if (AREA_FIELDS.some(field => field in changes)) {
    for (const field of AREA_FIELDS) changes[field] = values[field]
  }
  return changes
}

/**
 * Where the tiles of a stored layer that the Skadia server loads can be tested.
 * The server knows only the stored layer, so null while the form changes it.
 */
export function testableProxiedTiles(layer: MapLayer, changes: object): string | null {
  if (!layer.proxy_through_backend || !layer.enabled || Object.keys(changes).length > 0) return null
  return layerTileTemplate(layer) ?? null
}
