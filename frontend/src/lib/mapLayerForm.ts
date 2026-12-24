import type { TFunction } from 'i18next'
import { ApiError } from '@/api/client'
import type { MapLayer, MapLayerCategory, MapLayerRole, MapLayerSourceKind, UserMapLayer } from '@/api/mapLayers'
import { AREA_FIELDS, type AreaField, parseArea } from '@/lib/mapLayerArea'
import { layerTileSize, layerTileTemplate } from '@/lib/mapLayerSource'
import {
  addressErrorCode,
  changedTileTemplateError,
  hasSecretPlaceholder,
  lowestTileZoom,
  MAX_ZOOM_LIMIT,
  TILE_SIZE,
  translateTileTemplate,
  usesTime,
} from '@/lib/tileTemplate'

/** What the forms for maps of the installation and for own maps have in common. */
export interface MapLayerForm<SourceKind extends MapLayerSourceKind = MapLayerSourceKind>
  extends Record<AreaField, string> {
  name: string
  category: MapLayerCategory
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
  /** Name of the header that carries the key for the map server. */
  auth_header: string
  /** A new key. Empty keeps the stored one, null deletes it. */
  auth_secret: string | null
}

/** Most characters the name of a layer can have. */
export const NAME_MAX_LENGTH = 200

/** Most characters the attribution of a layer can have, including its markup. */
export const ATTRIBUTION_MAX_LENGTH = 500

/** What the API adds to every link of an attribution before it checks the length. */
export const ATTRIBUTION_LINK_ADDITION = ' rel="nofollow"'

/** Most characters a key can have. */
export const SECRET_MAX_LENGTH = 1024

export function emptyLayerForm(role: MapLayerRole): MapLayerForm<'raster_tiles'> {
  return {
    name: '',
    category: 'other',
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
    auth_header: '',
    auth_secret: '',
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
  Partial<Pick<MapLayer, 'category' | 'proxy_through_backend' | 'auth_header'>>

export function layerToForm<Layer extends FormLayer>(layer: Layer): MapLayerForm<Layer['source_kind']> {
  return {
    name: layer.name,
    category: layer.category ?? 'other',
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
    auth_header: layer.auth_header ?? '',
    auth_secret: '',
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
  'auth_header_not_allowed',
  'auth_ambiguous',
  'invalid_secret',
  'secret_missing',
  'secret_not_used',
  'secret_required_for_new_host',
  'encryption_not_configured',
  'duplicate_name',
  'key_collision',
] as const

/** True while the address that belongs to the kind of source is missing. */
export function addressMissing(form: MapLayerForm): boolean {
  if (form.source_kind === 'raster_tiles') return form.url_template.trim() === ''
  return form.source_kind === 'vector_style' && form.style_url.trim() === ''
}

/**
 * The tile address to save. The one the layer already has stays as it is, a new
 * one is translated. Leaving the address field translates it too, but the form
 * can be sent before that.
 */
export function addressToSave(
  form: MapLayerForm,
  storedAddress?: string | null,
): ReturnType<typeof translateTileTemplate> {
  const entered = form.source_kind === 'raster_tiles' ? form.url_template.trim() : ''
  return entered === storedAddress?.trim() ? { template: entered } : translateTileTemplate(entered)
}

/** True when the Skadia server sends a key for the tiles. */
export function usesSecret(form: MapLayerForm, storedAddress?: string | null): boolean {
  return (
    form.source_kind === 'raster_tiles' &&
    form.proxy_through_backend &&
    (form.auth_header.trim() !== '' || hasSecretPlaceholder(addressToSave(form, storedAddress).template))
  )
}

export type SecretProblem = 'auth_ambiguous' | 'invalid_secret' | 'secret_missing'

/** The characters the API takes: visible ones of ASCII, and spaces between them. */
const SECRET = /^[!-~](?:[ -~]*[!-~])?$/

/** Why the key in a form cannot be saved. `enabled` tells whether the map will be on. */
export function secretProblem(
  form: MapLayerForm,
  stored: Pick<MapLayer, 'has_secret' | 'url_template'> | null,
  enabled: boolean,
): SecretProblem | null {
  if (!usesSecret(form, stored?.url_template)) return null
  const inAddress = hasSecretPlaceholder(addressToSave(form, stored?.url_template).template)
  if (form.auth_header.trim() !== '' && inAddress) return 'auth_ambiguous'
  if (form.auth_secret && (form.auth_secret.length > SECRET_MAX_LENGTH || !SECRET.test(form.auth_secret)))
    return 'invalid_secret'
  // Deleting the key also turns the map off.
  return enabled && form.auth_secret === '' && !stored?.has_secret ? 'secret_missing' : null
}

/** Explains the code with which the API refused the values of a form, null for codes without a text. */
export function layerSaveErrorText(code: string, t: TFunction): string | null {
  const addressError = addressErrorCode(code)
  if (addressError) return t(`mapLayers.addressErrors.${addressError}`)
  if (code === 'invalid_bounds') return t('mapLayers.area.invalid')
  const known = SAVE_ERROR_CODES.find(candidate => candidate === code)
  return known ? t(`mapLayers.saveErrors.${known}`) : null
}

/**
 * Explains why saving a layer failed. `closesForm` is set when the form cannot
 * be saved at all: it shows old values, or there is no room for another layer.
 */
export function layerSaveError(
  err: unknown,
  stored: MapLayer | UserMapLayer | null,
  t: TFunction,
): { text: string; closesForm: boolean } {
  const status = err instanceof ApiError ? err.status : null
  const code = err instanceof ApiError && typeof err.json?.error === 'string' ? err.json.error : ''
  // Somebody else has deleted or changed the layer meanwhile.
  if (stored && status === 404) return { text: t('mapLayers.deletedMeanwhile'), closesForm: true }
  if (stored && (status === 412 || status === 428)) return { text: t('mapLayers.changedMeanwhile'), closesForm: true }
  if (code === 'limit_reached') return { text: t('components.userCustomLayers.limitReachedHint'), closesForm: true }
  if (status === 429) return { text: t('mapLayers.saveErrors.rate_limited'), closesForm: false }
  return { text: layerSaveErrorText(code, t) ?? t('mapLayers.saveErrors.unknown'), closesForm: false }
}

/** Explains why deleting a layer or saving the order of the list failed. */
export function layerListError(err: unknown, action: 'delete' | 'sort', t: TFunction): string {
  // Somebody else has deleted the layer or, when sorting, any layer of the list.
  if (action === 'delete' && err instanceof ApiError && err.status === 404) return t('mapLayers.deletedMeanwhile')
  if (action === 'sort' && err instanceof ApiError && err.json?.error === 'item_not_found')
    return t('mapLayers.sortOutdated')
  if (err instanceof ApiError && err.status === 429) return t('mapLayers.saveErrors.rate_limited')
  return t(action === 'delete' ? 'mapLayers.deleteFailed' : 'mapLayers.sortFailed')
}

/** The area entered in a form. Only raster tiles have one. */
export function formArea(form: MapLayerForm): ReturnType<typeof parseArea> {
  if (form.source_kind !== 'raster_tiles') return { area: null, problem: null }
  return parseArea(AREA_FIELDS.map(field => form[field]))
}

const zoomLevel = (entered: string) => (entered === '' ? null : Number(entered))

/** The values to save. An emptied field is null, which clears it. */
export function layerFormValues<SourceKind extends MapLayerSourceKind>(
  form: MapLayerForm<SourceKind>,
  storedAddress?: string | null,
) {
  const raster = form.source_kind === 'raster_tiles'
  const proxied = raster && form.proxy_through_backend
  const address = addressToSave(form, storedAddress)
  const [west, south, east, north] = formArea(form).area ?? [null, null, null, null]
  return {
    name: form.name,
    category: form.category,
    role: form.role,
    source_kind: form.source_kind as SourceKind,
    // Only the address that belongs to the kind of source; the API clears the other.
    url_template: address.template || undefined,
    style_url: form.source_kind === 'vector_style' ? form.style_url.trim() || undefined : undefined,
    attribution: form.attribution || null,
    min_zoom: address.minZoom ?? zoomLevel(form.min_zoom),
    max_zoom: address.maxZoom ?? zoomLevel(form.max_zoom),
    tile_size: raster ? form.tile_size : TILE_SIZE,
    bounds_west: west,
    bounds_south: south,
    bounds_east: east,
    bounds_north: north,
    default_opacity: Number(form.default_opacity_pct),
    labels_peaks: form.labels_peaks,
    time_mode: usesTime(address.template) ? ('wms' as const) : ('none' as const),
    proxy_through_backend: proxied,
    auth_header: (proxied && form.auth_header.trim()) || null,
    // An empty field is not sent, which keeps the stored key.
    auth_secret: usesSecret(form, storedAddress) && form.auth_secret !== '' ? form.auth_secret : undefined,
  }
}

/** A new external style supplies its own credits and zoom range. */
export function newLayerFormValues<SourceKind extends MapLayerSourceKind>(form: MapLayerForm<SourceKind>) {
  const values = layerFormValues(form)
  return form.source_kind === 'vector_style' ? { ...values, attribution: null, min_zoom: null, max_zoom: null } : values
}

/**
 * What keeps a form from being saved. `any` also covers what the fields of
 * name, address and area explain on their own. `enabled` tells whether the map
 * will be on.
 */
export function layerFormProblems(form: MapLayerForm, stored: MapLayer | UserMapLayer | null, enabled: boolean) {
  const zoom = form.source_kind !== 'vector_style' && zoomLimitsInvalid(form, stored)
  const secret = secretProblem(form, stored, enabled)
  const any =
    form.name.trim() === '' ||
    addressMissing(form) ||
    (form.source_kind === 'raster_tiles' && changedTileTemplateError(form, stored) !== null) ||
    zoom ||
    secret !== null ||
    formArea(form).problem !== null
  return { zoom, secret, any }
}

type ComparedValues = Record<AreaField, number | null> &
  Partial<
    Pick<
      ReturnType<typeof layerFormValues>,
      'source_kind' | 'url_template' | 'time_mode' | 'auth_secret' | 'attribution' | 'min_zoom' | 'max_zoom'
    >
  >

/**
 * The values that differ, so a form does not overwrite what somebody else
 * changed meanwhile. The API takes the sides of the area only together, and a
 * key is meant for the server the form shows, so its address comes along. A map
 * cannot stay on without its key. A vector style brings its attribution and zoom
 * range itself, so what a temporary choice of another source left there is not sent.
 */
export function changedValues<Values extends ComparedValues>(
  values: Values,
  before: Values,
): Partial<Values> & { enabled?: boolean } {
  const changes: Partial<Values> & { enabled?: boolean } = {}
  for (const key in values) {
    if (values[key] !== before[key]) changes[key] = values[key]
  }
  if (AREA_FIELDS.some(field => field in changes)) {
    for (const field of AREA_FIELDS) changes[field] = values[field]
  }
  if (changes.auth_secret) changes.url_template = values.url_template
  // Whether a map has a choice of times follows from its address.
  if (changes.url_template !== undefined) changes.time_mode = values.time_mode
  if (changes.auth_secret === null) changes.enabled = false
  if (values.source_kind === 'vector_style' && before.source_kind === 'vector_style') {
    delete changes.attribution
    delete changes.min_zoom
    delete changes.max_zoom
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
