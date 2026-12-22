import { ApiError, apiClient } from './client'

export type MapLayerRole = 'base' | 'overlay'
export type MapLayerSourceKind = 'raster_tiles' | 'vector_style' | 'protomaps_offline'

/** What a map shows. */
export type MapLayerCategory =
  'topographic' | 'aerial' | 'relief' | 'nature' | 'hazards' | 'weather' | 'routes' | 'other'

/** Who provides a map: the installation, for everybody, or the user, for themselves. */
type MapLayerScope = 'instance' | 'user'

export interface MapLayer {
  id: number
  /**
   * Unique among the maps of the installation and among those of the user. New
   * ones cannot share a key; an older map of the installation may.
   */
  key: string
  /** Set when the map is loaded; the API does not send it. */
  scope: MapLayerScope
  role: MapLayerRole
  name: string
  source_kind: MapLayerSourceKind
  url_template?: string
  style_url?: string
  attribution?: string
  min_zoom?: number
  max_zoom?: number
  /** Edge length of a tile image in pixels, 256 or 512. Missing means 256. */
  tile_size?: number
  /** The area the map covers in degrees: all four or none. */
  bounds_west?: number
  bounds_south?: number
  bounds_east?: number
  bounds_north?: number
  /** `wms` when the address has the parameter `TIME={time}`, so that a time can be chosen. Missing means `none`. */
  time_mode?: 'none' | 'wms'
  /** Lists group the maps by it. Missing means `other`. */
  category?: MapLayerCategory
  default_opacity: number
  /** Shipped with Skadia: keeps its address and cannot be deleted. Says nothing about the owner. */
  is_system: boolean
  enabled: boolean
  sort_order: number
  /** The Skadia server loads the tiles. Only the list for administrators then has `url_template`. */
  proxy_through_backend: boolean
  /** Changes with everything the tiles depend on. Only for layers the Skadia server loads. */
  tile_version?: string
  /** Name of the header that carries the key for the map server. Only in the list for administrators. */
  auth_header?: string
  /** True when a key for the map server is stored. The key itself is never sent to the browser. */
  has_secret?: boolean
  requires_capability?: string
  /**
   * True when this base map writes summit names itself; Skadia then labels its
   * summit markers only where needed. Missing means false. Evaluated only for
   * role 'base'.
   */
  labels_peaks?: boolean
  created_at: string
  updated_at: string
}

export interface SystemLayerVisibility {
  layer_key: string
  enabled: boolean
  default_enabled_for_new_users: boolean
  default_opacity?: number
  label_override?: string
  updated_at: string
}

export interface SystemLayerDescriptor {
  key: string
  category: 'vector' | 'coverage'
  composite_group?: 'nature' | 'noise' | 'trafficUrban'
  default_label: string
  required_capability?: string
  available?: boolean
  reason?: string
}

export interface UserMapLayer {
  id: number
  name: string
  role: 'base' | 'overlay'
  source_kind: 'raster_tiles' | 'vector_style'
  url_template?: string
  style_url?: string
  attribution?: string
  min_zoom?: number
  max_zoom?: number
  /** Edge length of a tile image in pixels, 256 or 512. Missing means 256. */
  tile_size?: number
  /** The area the map covers in degrees: all four or none. */
  bounds_west?: number
  bounds_south?: number
  bounds_east?: number
  bounds_north?: number
  /** See MapLayer. */
  time_mode?: 'none' | 'wms'
  /** Lists group the maps by it. Missing means `other`. */
  category?: MapLayerCategory
  default_opacity: number
  enabled: boolean
  sort_order: number
  /** The Skadia server loads the tiles. */
  proxy_through_backend: boolean
  /** See MapLayer. */
  tile_version?: string
  auth_header?: string
  has_secret?: boolean
  /**
   * True when this base map writes summit names itself; Skadia then labels its
   * summit markers only where needed. Missing means false. Evaluated only for
   * role 'base'.
   */
  labels_peaks?: boolean
  created_at: string
  updated_at: string
}

type ClearableField =
  | 'attribution'
  | 'min_zoom'
  | 'max_zoom'
  | 'bounds_west'
  | 'bounds_south'
  | 'bounds_east'
  | 'bounds_north'
  | 'requires_capability'
  | 'auth_header'

/** Values to save. null clears an optional field, a missing one stays as it is. */
type LayerChanges<Layer> = Partial<Omit<Layer, ClearableField | 'has_secret'>> & {
  [Field in ClearableField & keyof Layer]?: Layer[Field] | null
} & {
  /** A new key for the map server; null deletes the stored one. */
  auth_secret?: string | null
}
export type MapLayerChanges = LayerChanges<Omit<MapLayer, 'scope'>>
export type UserMapLayerChanges = LayerChanges<UserMapLayer>

export interface MapLayerCatalog {
  layers: MapLayer[]
  system_visibility: Record<string, SystemLayerVisibility>
}

async function fetchCatalog(path: string): Promise<MapLayerCatalog> {
  const catalog = await apiClient<{
    // null when there are none
    layers: Omit<MapLayer, 'scope'>[] | null
    system_visibility: Record<string, SystemLayerVisibility>
  }>(path)
  return { ...catalog, layers: (catalog.layers ?? []).map(layer => ({ ...layer, scope: 'instance' })) }
}

// Public-authenticated: GET /api/v1/map-layers
export async function fetchMapLayers(): Promise<MapLayerCatalog> {
  return fetchCatalog('/map-layers')
}

// Admin-only: GET /api/v1/admin/map-layers — includes disabled layers so the
// admin UI can re-enable them. Same response shape as fetchMapLayers.
export async function fetchAdminMapLayers(): Promise<MapLayerCatalog> {
  return fetchCatalog('/admin/map-layers')
}

// Public (no auth): GET /api/v1/system-layers/keys
export async function fetchSystemLayerKeys(): Promise<SystemLayerDescriptor[]> {
  return apiClient('/system-layers/keys')
}

/** Deletes a layer. One that is gone already, e.g. deleted in another tab, counts as deleted. */
async function deleteLayer(path: string): Promise<void> {
  try {
    await apiClient(path, { method: 'DELETE' })
  } catch (err) {
    if (!(err instanceof ApiError && err.status === 404)) throw err
  }
}

// Admin CRUD — routes under /api/v1/admin/map-layers
export async function createMapLayer(body: MapLayerChanges): Promise<Omit<MapLayer, 'scope'>> {
  return apiClient('/admin/map-layers', { method: 'POST', body })
}

/**
 * Patch an admin-managed map layer.
 *
 * @param ifMatchUpdatedAt RFC3339Nano timestamp of the layer's current updated_at;
 *   required when patching url_template, style_url, proxy_through_backend, auth_header or auth_secret
 *   (server returns 428 otherwise).
 *   Uses X-If-Match-Updated-At to avoid RFC 7232 quoting issues with raw If-Match.
 */
export async function patchMapLayer(id: number, body: MapLayerChanges, ifMatchUpdatedAt?: string): Promise<void> {
  const headers: Record<string, string> = {}
  if (ifMatchUpdatedAt) headers['X-If-Match-Updated-At'] = ifMatchUpdatedAt
  await apiClient(`/admin/map-layers/${id}`, { method: 'PATCH', body, headers })
}

export async function deleteMapLayer(id: number): Promise<void> {
  await deleteLayer(`/admin/map-layers/${id}`)
}

export async function bulkSortMapLayers(items: { id: number; sort_order: number }[]): Promise<void> {
  await apiClient('/admin/map-layers/sort', { method: 'POST', body: items })
}

export async function patchSystemLayerVisibility(key: string, body: Partial<SystemLayerVisibility>): Promise<void> {
  await apiClient(`/admin/system-layer-visibility/${key}`, { method: 'PATCH', body })
}

// User-managed custom tile-URL layers — routes under /api/v1/map-layers/user/
export async function fetchUserMapLayers(): Promise<UserMapLayer[]> {
  // Backend may marshal an empty slice as JSON `null`; normalize so consumers
  // can rely on an array shape without nullish-checks.
  const data = await apiClient<UserMapLayer[] | null>('/map-layers/user/')
  return data ?? []
}

export async function createUserMapLayer(body: UserMapLayerChanges): Promise<UserMapLayer> {
  return apiClient('/map-layers/user/', { method: 'POST', body })
}

export async function patchUserMapLayer(id: number, body: UserMapLayerChanges): Promise<void> {
  await apiClient(`/map-layers/user/${id}`, { method: 'PATCH', body })
}

export async function deleteUserMapLayer(id: number): Promise<void> {
  await deleteLayer(`/map-layers/user/${id}`)
}

export async function bulkSortUserMapLayers(items: { id: number; sort_order: number }[]): Promise<void> {
  await apiClient('/map-layers/user/sort', { method: 'POST', body: items })
}
