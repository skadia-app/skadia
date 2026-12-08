// Admin API of the geodata areas: catalogue, areas, plan preview, actions,
// storage and the server standard for new areas. All routes live under
// /api/v1/admin/geodata and require an admin session.
import { ApiError, apiClient } from './client'

// ── Features, ops and states ─────────────────────────────────────────────────

/** Something an area installs (`geo_areas.features`). */
export type GeoFeature = 'osm_data' | 'elevation' | 'routing_brouter' | 'routing_badrouter' | 'coverage'

/** Every feature in the canonical order (the order of the dialog and of stored lists). */
export const GEO_FEATURES: readonly GeoFeature[] = [
  'osm_data',
  'elevation',
  'routing_brouter',
  'routing_badrouter',
  'coverage',
]

/** Features a feature directly requires; selecting a feature adds them. */
export const GEO_FEATURE_REQUIRES: Readonly<Record<GeoFeature, readonly GeoFeature[]>> = {
  osm_data: [],
  elevation: [],
  routing_brouter: [],
  routing_badrouter: ['osm_data', 'elevation', 'coverage'],
  coverage: ['osm_data'],
}

/** Capability that must be configured for the feature to be offered on this server. */
export const GEO_FEATURE_CAPABILITY: Readonly<Record<GeoFeature, string>> = {
  osm_data: 'osm_import',
  elevation: 'dem_correction',
  routing_brouter: 'brouter_segment_download',
  routing_badrouter: 'routing_tiles',
  coverage: 'coverage',
}

/** Requested operation on an area (`geo_areas.requested_ops`). */
export type GeoOp = 'reimport' | 'rebuild' | 'redownload' | 'redownload_if_too_old' | 'delete' | 'remove_osm'

export type GeoAreaKind = 'catalog' | 'bbox'

export type GeoAreaState = 'ok' | 'working' | 'pending' | 'attention' | 'failed' | 'deleting'

export type GeoFeatureState = 'ok' | 'working' | 'pending' | 'outdated' | 'failed'

export type GeoSourceState = 'known' | 'present' | 'failed'

/** Step of applying an area, as stored in `last_error.step` and `continues_at`. */
export type GeoStep =
  | 'source_fetch'
  | 'osm_import'
  | 'osm_enrich'
  | 'dem_download'
  | 'brouter_segments'
  | 'coverage_build'
  | 'routing_tiles'
  | 'finalize'
  | 'osm_remove'
  | 'source_remove'

/** Codes in `last_error.code` that the area overview treats specially. */
export const GEO_ERROR_CODES = {
  interrupted: 'interrupted',
  cancelled: 'cancelled',
  timeout: 'timeout',
  diskLow: 'disk_low',
  insufficientDisk: 'insufficient_disk',
  sourceTooOld: 'source_too_old',
  sourceMissing: 'source_missing',
  noData: 'no_data',
  failedBeforeAdoption: 'failed_before_adoption',
  categoriesUnknown: 'categories_unknown',
} as const

// ── Shapes ───────────────────────────────────────────────────────────────────

export interface GeoBBox {
  min_lon: number
  min_lat: number
  max_lon: number
  max_lat: number
}

export interface GeoCatalogEntry {
  id: string
  label: string
  continent: string
  bbox: GeoBBox
  size_mb: number
  /** An area with this id exists. */
  installed: boolean
}

/** Structured error of an area: `{code, params, message, step, at}`. */
export interface GeoErrorInfo {
  code: string
  params?: Record<string, unknown> | null
  /** English diagnostic text; shown only when the code has no localized text. */
  message?: string | null
  step?: GeoStep | string | null
  at?: string | null
}

export interface GeoAreaOSM {
  has_data: boolean
  /** Data timestamp of the oldest source the last import used ("Stand"). */
  source_timestamp: string | null
  generation: number
  last_import_failed: boolean
}

export interface GeoAreaSource {
  id: string
  state: GeoSourceState
  source_timestamp: string | null
  size_bytes: number | null
}

export interface GeoFeatureStatus {
  state: GeoFeatureState
  cells_present: number
  cells_empty: number
  cells_failed: number
  cells_total: number
  /** Derived features: data timestamp of the map data they were built from. */
  built_from_timestamp?: string | null
}

export interface GeoAreaUpdate {
  /** Duration of the area's last update (source fetch, import, enrichment) in seconds. */
  last_seconds?: number | null
  /** Shortest period among the enabled refresh schedules, in seconds. */
  period_seconds?: number | null
}

export interface GeoArea {
  id: string
  kind: GeoAreaKind
  label: string
  bbox: GeoBBox
  features: GeoFeature[]
  /** Stored list; empty = every category of this version. */
  categories: string[]
  /** Every import category of the running version, in canonical order. */
  categories_all: string[]
  auto_update: boolean
  state: GeoAreaState
  osm: GeoAreaOSM
  sources: GeoAreaSource[]
  features_status: Partial<Record<GeoFeature, GeoFeatureStatus>>
  requested_ops: GeoOp[]
  last_error: GeoErrorInfo | null
  next_attempt_at: string | null
  /** Cells for which higher-resolution elevation data is installed. */
  hires_dem_cells: number
  /** The manual marker is set: an admin action waits for its attempt. */
  manual_requested: boolean
  /** First step not yet done of an attempt that an orderly restart stopped. */
  continues_at?: GeoStep | string | null
  update: GeoAreaUpdate
  /** Job id of the run that applies the area right now; cancelling it stops the geodata work. */
  working_job_id?: string | null
}

export type GeoPlanOp = 'add' | 'update' | 'remove' | 'refresh' | 'redownload' | 'rebuild' | 'reimport' | 'retry'

/**
 * Hypothetical change for a plan: `add` carries the create body in `area`
 * (its `region_id` names the new area), `update` the patch body for `id`,
 * the other ops only `id` (`retry`: the area as stored, with its pending work).
 */
export interface GeoPlanChange {
  op: GeoPlanOp
  id?: string
  area?: CreateGeoAreaRequest | UpdateGeoAreaRequest
}

export interface GeoPlanVolume {
  name: string
  persistent: number
  transient: number
}

export type GeoPlanBasis = 'default' | 'measured'

export interface GeoPlanStep {
  step: GeoStep | string
  cells?: number | null
  download_bytes?: number | null
  volumes: GeoPlanVolume[]
  database_persistent?: number | null
  database_transient?: number | null
  seconds?: number | null
  basis: GeoPlanBasis
  /** Space a removal step gives back. */
  freed_bytes?: number | null
  /** The step runs only when the update brings new data; its figures are an upper estimate. */
  conditional?: boolean
}

export interface GeoPlanArea {
  id: string
  steps: GeoPlanStep[]
  /** Estimated duration of the area; the figure the time limit and `long_run` use. */
  seconds: number
  basis: GeoPlanBasis
}

export interface GeoPlanFilesystem {
  volumes: string[]
  /** Persistent plus largest transient need, without margin and reserve. */
  need_bytes: number
  free_bytes: number
  /** Shortfall including margin and reserve; 0 when `ok`. */
  missing_bytes?: number
  ok: boolean
}

export interface GeoPlanWarning {
  code: string
  params?: Record<string, unknown> | null
}

export interface GeoPlan {
  areas: GeoPlanArea[]
  totals: {
    download_bytes: number
    filesystems: GeoPlanFilesystem[]
    database_bytes: number
  }
  ok: boolean
  warnings: GeoPlanWarning[]
}

export interface GeoStorageFilesystem {
  volumes: string[]
  free_bytes: number
  total_bytes: number
}

export interface GeoStorage {
  filesystems: GeoStorageFilesystem[]
  kinds: { kind: string; count: number; bytes: number }[]
  sources: { count: number; bytes: number }
  database: { osm_bytes: number }
  /** OSM rows that belong to no region (imports without a region). */
  unassigned_osm_rows: number
  /**
   * The existing geodata of the server has been taken over into areas.
   * Until then areas cannot be added or changed. Absent on servers that
   * do not report it, which counts as adopted.
   */
  adopted?: boolean
}

export interface GeoDefaults {
  features: GeoFeature[]
  auto_update: boolean
}

export interface CreateGeoAreaRequest {
  kind: 'catalog'
  region_id: string
  features: GeoFeature[]
  categories?: string[]
  auto_update?: boolean
  ignore_disk_check?: boolean
}

export interface UpdateGeoAreaRequest {
  features?: GeoFeature[]
  categories?: string[]
  auto_update?: boolean
  label?: string
  ignore_disk_check?: boolean
}

/** Row actions that only request work (202). */
export type GeoAreaAction = 'refresh' | 'redownload' | 'rebuild' | 'reimport' | 'retry'

export interface GeoActionOptions {
  ignore_disk_check?: boolean
}

// ── Query keys ───────────────────────────────────────────────────────────────

export const GEODATA_AREAS_KEY = ['geodata-areas'] as const
export const GEODATA_CATALOG_KEY = ['geodata-catalog'] as const
export const GEODATA_STORAGE_KEY = ['geodata-storage'] as const
export const GEODATA_DEFAULTS_KEY = ['geodata-defaults'] as const
export const GEODATA_PLAN_KEY = ['geodata-plan'] as const

// ── Requests ─────────────────────────────────────────────────────────────────

const BASE = '/admin/geodata'

export async function fetchGeodataCatalog(): Promise<GeoCatalogEntry[]> {
  return (await apiClient<GeoCatalogEntry[] | null>(`${BASE}/catalog`)) ?? []
}

export async function fetchGeoAreas(): Promise<GeoArea[]> {
  return (await apiClient<GeoArea[] | null>(`${BASE}/areas`)) ?? []
}

export async function planGeodataChanges(changes: GeoPlanChange[]): Promise<GeoPlan> {
  return apiClient<GeoPlan>(`${BASE}/plan`, { method: 'POST', body: { changes } })
}

export async function createGeoArea(req: CreateGeoAreaRequest): Promise<GeoArea> {
  return apiClient<GeoArea>(`${BASE}/areas`, { method: 'POST', body: req })
}

/** `confirm` is required when the patch removes `osm_data` (its map data is deleted). */
export async function updateGeoArea(id: string, req: UpdateGeoAreaRequest, confirm = false): Promise<GeoArea> {
  const qs = confirm ? '?confirm=true' : ''
  return apiClient<GeoArea>(`${BASE}/areas/${encodeURIComponent(id)}${qs}`, { method: 'PATCH', body: req })
}

export async function deleteGeoArea(id: string): Promise<void> {
  await apiClient(`${BASE}/areas/${encodeURIComponent(id)}?confirm=true`, { method: 'DELETE' })
}

export async function requestGeoAreaAction(
  id: string,
  action: GeoAreaAction,
  options: GeoActionOptions = {},
): Promise<void> {
  await apiClient(`${BASE}/areas/${encodeURIComponent(id)}/${action}`, { method: 'POST', body: options })
}

// ── All users ────────────────────────────────────────────────────────────────

/** Whole-degree box around an area, rounded outward; never its exact bounds. */
export interface GeoCellsBox {
  min_lon: number
  min_lat: number
  max_lon: number
  max_lat: number
}

/** An area as `GET /geodata/areas` shows it to every signed-in user. */
export interface AvailableGeoArea {
  label: string
  kind: GeoAreaKind
  /** Features whose data is in place; they stay listed while a refresh or re-import runs. */
  features: GeoFeature[]
  source_timestamp: string | null
  cells: GeoCellsBox | null
}

export const GEODATA_AVAILABLE_AREAS_KEY = ['geodata-available-areas'] as const

export async function fetchAvailableGeoAreas(): Promise<AvailableGeoArea[]> {
  return (await apiClient<AvailableGeoArea[] | null>('/geodata/areas')) ?? []
}

export async function fetchGeodataStorage(): Promise<GeoStorage> {
  return apiClient<GeoStorage>(`${BASE}/storage`)
}

export async function fetchGeodataDefaults(): Promise<GeoDefaults> {
  return apiClient<GeoDefaults>(`${BASE}/defaults`)
}

export async function putGeodataDefaults(defaults: GeoDefaults): Promise<GeoDefaults> {
  return apiClient<GeoDefaults>(`${BASE}/defaults`, { method: 'PUT', body: defaults })
}

// ── Expert actions (endpoints outside the area model) ────────────────────────

export interface ExpertJobResponse {
  job_id?: string
  status: string
}

/** Rebuilds the landmark data of all routing tiles. */
export async function rebuildRoutingLandmarks(): Promise<ExpertJobResponse> {
  return apiClient<ExpertJobResponse>('/admin/routing/rebuild-landmarks', { method: 'POST' })
}

/** Builds routing segments locally from the source files on disk (all regions with a file). */
export async function buildRoutingSegmentsLocally(): Promise<ExpertJobResponse> {
  return apiClient<ExpertJobResponse>('/admin/routing/build-brouter-segments', { method: 'POST', body: {} })
}

/** Runs the enrichment again for all imported map data. */
export async function retryMapEnrichment(): Promise<ExpertJobResponse> {
  return apiClient<ExpertJobResponse>('/admin/osm-import/retry-enrichment', { method: 'POST' })
}

// ── Helpers ──────────────────────────────────────────────────────────────────

/** Error code of a failed geodata call (`error` or `code` of the JSON body). */
export function geodataApiErrorCode(err: unknown): string | null {
  if (!(err instanceof ApiError)) return null
  const code = err.json?.error ?? err.json?.code
  return typeof code === 'string' ? code : null
}

/** HTTP status of a failed geodata call. */
export function geodataApiStatus(err: unknown): number | null {
  return err instanceof ApiError ? err.status : null
}

/** Features of `selected` plus every feature they require, in canonical order. */
export function withRequirements(selected: readonly GeoFeature[]): GeoFeature[] {
  const set = new Set<GeoFeature>()
  const add = (f: GeoFeature) => {
    if (set.has(f)) return
    set.add(f)
    for (const r of GEO_FEATURE_REQUIRES[f]) add(r)
  }
  for (const f of selected) add(f)
  return GEO_FEATURES.filter(f => set.has(f))
}

/** Selected features that require `feature` (it cannot be removed while they are selected). */
export function dependentsOf(feature: GeoFeature, selected: readonly GeoFeature[]): GeoFeature[] {
  return GEO_FEATURES.filter(f => selected.includes(f) && GEO_FEATURE_REQUIRES[f].includes(feature))
}

/** Features of `fs` in canonical order without repeats. */
export function sortFeatures(fs: readonly GeoFeature[]): GeoFeature[] {
  return GEO_FEATURES.filter(f => fs.includes(f))
}
