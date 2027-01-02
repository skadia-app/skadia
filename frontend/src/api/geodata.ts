// Admin API of the geodata areas: catalogue, areas, plan preview, actions,
// storage and the server standard for new areas. All routes live under
// /api/v1/admin/geodata and require an admin session.
import type { SettingsResponse } from './adminSettings'
import { ApiError, apiClient } from './client'

// ── Features, ops and states ─────────────────────────────────────────────────

/** Something an area installs (`geo_areas.features`). */
export type GeoFeature = 'osm_data' | 'elevation' | 'routing_brouter' | 'routing_badrouter' | 'coverage' | 'offline_map'

/** Every feature in the canonical order (the order of the dialog and of stored lists). */
export const GEO_FEATURES: readonly GeoFeature[] = [
  'osm_data',
  'elevation',
  'routing_brouter',
  'routing_badrouter',
  'coverage',
  'offline_map',
]

/** Features a feature directly requires; selecting a feature adds them. */
export const GEO_FEATURE_REQUIRES: Readonly<Record<GeoFeature, readonly GeoFeature[]>> = {
  osm_data: [],
  elevation: [],
  routing_brouter: [],
  routing_badrouter: ['osm_data', 'elevation', 'coverage'],
  coverage: ['osm_data'],
  offline_map: [],
}

/** Capability that must be configured for the feature to be offered on this server. */
export const GEO_FEATURE_CAPABILITY: Readonly<Record<GeoFeature, string>> = {
  osm_data: 'osm_import',
  elevation: 'dem_correction',
  routing_brouter: 'brouter_segment_download',
  routing_badrouter: 'routing_tiles',
  coverage: 'coverage',
  offline_map: 'offline_map',
}

/** Requested operation on an area (`geo_areas.requested_ops`). */
export type GeoOp =
  'reimport' | 'rebuild' | 'rebuild_outdated' | 'redownload' | 'redownload_if_too_old' | 'delete' | 'remove_osm'

export type GeoAreaKind = 'catalog' | 'bbox'

export type GeoAreaState = 'ok' | 'working' | 'pending' | 'attention' | 'failed' | 'deleting'

export type GeoFeatureState = 'ok' | 'working' | 'pending' | 'outdated' | 'failed'

export type GeoSourceState = 'known' | 'present' | 'failed'

/** Step of applying an area, as stored in `last_error.step` and `continues_at`. */
export type GeoStep =
  | 'source_fetch'
  | 'osm_extract'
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
  /** The upstream catalogue dropped the region: the file stays, updates are impossible. */
  sourceGone: 'source_gone',
  noData: 'no_data',
  failedBeforeAdoption: 'failed_before_adoption',
  categoriesUnknown: 'categories_unknown',
  /** The area's sources do not fit its kind; the admin recreates the area. */
  sourcesInvalid: 'sources_invalid',
} as const

/** Codes of the geodata admin API for a rectangle the server refuses (422). */
export const GEO_BBOX_API_ERRORS = {
  /** `details: {rule: "range"|"side"|"area", max_sq_deg?}`. */
  bboxInvalid: 'bbox_invalid',
  /** No catalogue source intersects the rectangle. */
  noSource: 'no_source',
} as const

/** Class of a catalogue entry. */
export type GeoRegionClass = 'country' | 'territory' | 'subdivision' | 'collection' | 'continent'

/** Largest rectangle in square degrees when the setting cannot be read. */
export const DEFAULT_MAX_BBOX_SQ_DEG = 25

// ── Shapes ───────────────────────────────────────────────────────────────────

export interface GeoBBox {
  min_lon: number
  min_lat: number
  max_lon: number
  max_lat: number
}

export interface GeoCatalogEntry {
  id: string
  /** German override for the former region list, else the upstream name; the server's default area label. */
  label: string
  /** Upstream name (English). */
  name: string
  /** Id of the top-level ancestor (a continent, or `russia` / `antarctica`). */
  continent: string
  /** Id of the parent entry; empty for a top-level entry. */
  parent: string
  class: GeoRegionClass
  /** ISO 3166-1 alpha-2 codes; several for entries that cover more than one country. */
  iso: string[]
  bbox: GeoBBox
  /** Size hint of the download in MB; 0 = unknown. */
  size_mb: number
  /** An area with this id exists. */
  installed: boolean
  /** The entry no longer exists upstream: it cannot be added. */
  source_missing: boolean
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

/** One decision by the map importer. Only a budget decision carries byte counts: the estimated need and what is left after the reserve. */
export type GeoImportRead =
  | { reason: 'budget'; needed_bytes: number; available_bytes: number }
  | {
      reason:
        | 'memory'
        | 'limit_unknown'
        | 'memory_unknown'
        | 'size_unknown'
        | 'limit_unavailable'
        | 'memory_retry'
        | 'process_retry'
        | 'interrupted'
    }

export interface GeoAreaOSM {
  has_data: boolean
  /** Data timestamp of the oldest source the last import used ("Stand"). */
  source_timestamp: string | null
  generation: number
  last_import_failed: boolean
  current_read?: GeoImportRead
  last_read?: GeoImportRead
  memory_interrupted?: boolean
  older_content?: boolean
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
  /**
   * Present cells whose recorded inputs differ from the current ones (they
   * need a rebuild). Absent on servers that do not compare versions.
   */
  cells_outdated?: number
  /**
   * Cells that are current, but would hold more of the map data if they were
   * built again. Nothing builds them by itself.
   */
  cells_older_content?: number
  /** `offline_map`: the newest error among the area's cells; absent without one. */
  error?: GeoErrorInfo | null
}

export interface GeoAreaUpdate {
  /** Duration of the area's last update (source fetch, import, enrichment) in seconds. */
  last_seconds?: number | null
  /** Shortest period among the enabled refresh schedules, in seconds. */
  period_seconds?: number | null
}

/**
 * Fields that name an area in the user's language: a catalogue area shows the
 * localized catalogue name while its label is the catalogue default.
 */
export interface GeoAreaNaming {
  kind: GeoAreaKind
  label: string
  /** Catalogue id of a catalogue area; absent for rectangles. */
  region_id?: string | null
  /** The label equals the catalogue default (not renamed by an admin). Absent counts as true. */
  label_default?: boolean | null
  /** ISO codes of the catalogue entry, when the server reports them. */
  iso?: string[] | null
}

export interface GeoArea extends GeoAreaNaming {
  id: string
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
  /** Changes planned for a date, earliest first. Absent on servers without planned changes. */
  planned_changes?: GeoPlannedChange[] | null
  /** Detail level (zoom) of the offline map; set exactly when the area has `offline_map`. */
  offline_detail?: number | null
}

/**
 * A change of an area planned for a date (a `once` schedule of the task
 * `geodata.change_area`). Features are a delta against the area as it is
 * when the change runs.
 */
export interface GeoPlannedChange {
  /** Id of the schedule; discarding the change deletes it. */
  id: string
  /** Start of the planned day (00:00 in `timezone`). */
  run_at: string
  /** The planned day as planned, `YYYY-MM-DD` in `timezone` (absent from older servers). */
  date?: string | null
  /**
   * Zone of the tasks the change was planned in; a later change of
   * `tasks.timezone` does not move the day (absent from older servers).
   */
  timezone?: string | null
  add_features?: GeoFeature[] | null
  remove_features?: GeoFeature[] | null
  /** New value of automatic updates; null or absent leaves them as they are. */
  auto_update?: boolean | null
  /** The area is removed on that day. */
  delete?: boolean | null
  /** Detail level of the offline map the change sets. */
  offline_detail?: number | null
}

export type GeoPlanOp = 'add' | 'update' | 'remove' | 'refresh' | 'redownload' | 'rebuild' | 'reimport' | 'retry'

/**
 * Hypothetical change for a plan: `add` carries the create body in `area`
 * (a catalogue add names the new area by `region_id` and `id`; a rectangle add
 * has no id, its plan entry is `new-<n>`), `update` the patch body for `id`,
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
  /** A replacement lacks an installed or remote size. The net change is unknown. */
  persistent_unknown?: boolean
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

/** A map file a planned area reads (rectangles: the chosen catalogue sources). */
export interface GeoPlanSource {
  /** Catalogue id. */
  id: string
  /** Server-side default label of the catalogue entry. */
  label: string
  state: GeoSourceState
  /** Date of the installed file before any planned fetch. */
  source_timestamp?: string | null
  /** Work on this file, absent if there is none. */
  fetch?: 'download' | 'patch'
  /** Estimated full download size, 0 if unknown or unnecessary. */
  download_bytes?: number | null
}

export interface GeoPlanArea {
  /** Area id, catalogue id of a new catalogue area, or `new-<n>` for the n-th new rectangle. */
  id: string
  steps: GeoPlanStep[]
  /** Sources of the area (map data or rectangle). */
  sources?: GeoPlanSource[] | null
  /** Estimated duration of the area; the figure the time limit and `long_run` use. */
  seconds: number
  basis: GeoPlanBasis
  /** Work of the change on the offline map; absent when the change gives it none. */
  offline?: GeoPlanOffline | null
}

/**
 * Offline map part of an area's plan. A cell several changed areas touch
 * counts once, at the first of them. Without an upstream figure (see the
 * warnings) `build` is empty and the sizes are 0.
 */
export interface GeoPlanOffline {
  /** Detail level after the change; 0 when the area loses the offline map. */
  max_zoom: number
  /** The area's own tile data at `max_zoom`. */
  bytes: number
  /** The same for each detail level of the dialog (10-15, keyed by level); null without figures. */
  by_zoom: Record<string, number> | null
  /** Cells the change touches. */
  cells: number
  /** Of those, cells cut from a local archive or removed (no download). */
  local_cells: number
  download_bytes: number
  /** Part of download_bytes for the shared overview, counted once per plan. */
  overview_download_bytes?: number
  seconds: number
  /** Build the cells would be cut from (`YYYYMMDD`); empty when none could be resolved. */
  build: string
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

/** Kind of a grid artifact (`geo_artifacts.kind`). */
export type GeoCellKind = 'dem_cell' | 'brouter_segment' | 'routing_tile' | 'coverage_tile' | 'routing_landmarks'

/** Connected cells of one kind that no area needs, with their extent. */
export interface GeoUnassignedGroup {
  /** Cell ids in the naming of their kind (e.g. `47_11`, `N47E011`, `E10_N45`). */
  cells: string[]
  bytes: number
  /** The cells existed before the areas were introduced (taken over from the old layout). */
  adopted: boolean
  bbox: GeoBBox
  /**
   * Cells of the group an admin asked to delete that no run has deleted
   * yet, in the order of `cells`. Absent on older servers.
   */
  cleanup_requested?: string[] | null
  /** Time of the earliest of those requests; null when none is pending. */
  cleanup_requested_at?: string | null
}

export interface GeoUnassignedKind {
  kind: GeoCellKind | string
  groups: GeoUnassignedGroup[]
}

/** Kind of intermediate files the storage listing reports. */
export type GeoIntermediateKind =
  | 'source'
  | 'filtered'
  | 'extract'
  | 'part'
  | 'patched'
  | 'segment_build'
  | 'landmark_checkpoint'
  | 'tile_temp'
  | 'dem_source'

/** Intermediate kinds that `POST /cleanup-intermediate` accepts (deleted as a whole kind). */
export const GEO_CLEANUP_INTERMEDIATE_KINDS = ['source', 'filtered', 'dem_source'] as const
export type GeoCleanupIntermediateKind = (typeof GEO_CLEANUP_INTERMEDIATE_KINDS)[number]

export interface GeoIntermediate {
  kind: GeoIntermediateKind | string
  count: number
  bytes: number
  /** The kind can be deleted through `POST /cleanup-intermediate`. */
  deletable: boolean
  /**
   * Pending request to delete the kind's files: when it was made and the
   * files it confirmed (the current `count`/`bytes` may differ). Null or
   * absent when there is none.
   */
  cleanup_request?: GeoIntermediateRequest | null
}

/** A pending request to delete the intermediate files of one kind. */
export interface GeoIntermediateRequest {
  requested_at: string
  /** Files the admin confirmed; the run deletes only these. */
  count: number
  bytes: number
}

/** State of the landmark data (GET /admin/geodata/storage, `landmarks`). */
export interface GeoLandmarks {
  state: 'present' | 'failed'
  /** The routing tiles changed since the data was computed. */
  outdated: boolean
  built_at?: string | null
  /** Last failure; params.failures counts the failures on the same tiles. */
  error?: GeoErrorInfo | null
  /** After repeated failures the next attempt waits until then. */
  retry_at?: string | null
}

export interface GeoStorage {
  filesystems: GeoStorageFilesystem[]
  kinds: { kind: string; count: number; bytes: number }[]
  sources: { count: number; bytes: number }
  /** Extracts of rectangle areas (each with its filtered copy). */
  extracts?: { count: number; bytes: number }
  database: { osm_bytes: number }
  /** Cells no area needs, per kind in connected groups. Absent on older servers. */
  unassigned?: GeoUnassignedKind[]
  /** Intermediate files per kind. Absent on older servers. */
  intermediate?: GeoIntermediate[]
  /** OSM rows that belong to no region (imports without a region). */
  unassigned_osm_rows: number
  /**
   * State of the landmark data the route planner computes over all routing
   * tiles; null while there is none. Absent on older servers.
   */
  landmarks?: GeoLandmarks | null
  /**
   * The existing geodata of the server has been taken over into areas.
   * Until then areas cannot be added or changed. Absent on servers that
   * do not report it, which counts as adopted.
   */
  adopted?: boolean
  /** The offline map: what is served, its builds, cells and move. Absent on older servers. */
  offline?: GeoOfflineStorage | null
}

// ── Offline map ──────────────────────────────────────────────────────────────

/** Detail levels (zoom) the area dialog offers for the offline map. */
export const GEO_OFFLINE_DETAILS: readonly number[] = [10, 11, 12, 13, 14, 15]
/** Detail level of a new offline map area. */
export const GEO_OFFLINE_DETAIL_DEFAULT = 13

/** What the router serves as the offline map. */
export type GeoOfflineMode = 'managed' | 'legacy' | 'none'

/** Why no worker builds the offline map. */
export type GeoOfflineUnavailableReason = 'no_worker' | 'store_unwritable'

/** Plan warning codes of the offline map (each carries `params.area`). */
export const GEO_OFFLINE_PLAN_WARNINGS = {
  upstreamUnavailable: 'offline_upstream_unavailable',
  schemaMismatch: 'offline_schema_mismatch',
  legacyArchive: 'offline_legacy_archive',
  unavailable: 'offline_unavailable',
  seams: 'offline_seams',
} as const

/** Codes of the geodata admin API that concern the offline map (422 unless noted). */
export const GEO_OFFLINE_API_ERRORS = {
  detailInvalid: 'offline_detail_invalid',
  detailWithoutFeature: 'offline_detail_without_feature',
  /** `details.reason`: `no_worker` or `store_unwritable`. */
  unavailable: 'offline_unavailable',
  /** Saving needs `confirm_legacy_replace`: a manually placed archive is served. */
  legacyConfirmRequired: 'offline_legacy_confirm_required',
  /** The area lies entirely beyond the map projection (±85.05° latitude), so it has no cells. */
  noCells: 'offline_no_cells',
  /** 409: no area has the offline map. */
  nothingDesired: 'offline_nothing_desired',
  /** 409: no cell of the offline map failed. */
  nothingFailed: 'offline_nothing_failed',
  /** Dry run, 503; `details.reason`: `not_configured`, `unreachable`, `no_build` or `timeout`. */
  upstreamUnavailable: 'offline_upstream_unavailable',
  /** Dry run, 409; `details: {schema, supported_major}`. */
  schemaMismatch: 'offline_schema_mismatch',
} as const

export interface GeoOfflineTarget {
  /** Build (`YYYYMMDD`) new cells are cut from. */
  build: string
  schema_version: string | null
  /** This version renders the build's tile schema. */
  schema_compatible: boolean
}

export interface GeoOfflineOverview {
  bytes: number
  build: string | null
  built_at: string | null
}

export interface GeoOfflineCells {
  desired: number
  present: number
  failed: number
  working: number
  /** Size of every published cell archive, including cells waiting to be removed. */
  bytes: number
  /** Cells per build, newest first. */
  builds: { build: string; cells: number }[]
}

/** Move of the whole map to another build. */
export interface GeoOfflineMove {
  to_build: string | null
  since: string
  done: number
  total: number
  failed: number
}

export interface GeoOfflineLegacy {
  present: boolean
  path: string | null
  bytes: number | null
  modified_at: string | null
  /** The admin confirmed that the managed map replaces the file. */
  replace_confirmed: boolean
}

export interface GeoOfflineAreaStorage {
  id: string
  max_zoom: number
  state: GeoFeatureState
  cells: number
  /** Size of the cells the area touches; a shared cell counts in full for every area. */
  cells_bytes: number
}

export interface GeoOfflineCellError {
  /** `6/x/y` of the cell, or `overview`. */
  cell: string
  code: string
  params: Record<string, unknown> | null
  at: string | null
}

/** `offline` of `GET /admin/geodata/storage`. */
export interface GeoOfflineStorage {
  mode: GeoOfflineMode
  store: 'local' | 's3'
  /** A worker lists the offline map volume. */
  available: boolean
  unavailable_reason: GeoOfflineUnavailableReason | null
  /**
   * The store is local, but several processes list the volume: other
   * instances do not see the archives (absent from older servers).
   */
  local_store_not_shared?: boolean
  target: GeoOfflineTarget | null
  latest_build: string | null
  overview: GeoOfflineOverview | null
  cells: GeoOfflineCells
  move: GeoOfflineMove | null
  /** Published cells per tile schema major, newest first. */
  schemas: { major: number; cells: number }[]
  legacy: GeoOfflineLegacy
  areas: GeoOfflineAreaStorage[]
  /** Failed cells, newest first, at most 20. */
  errors: GeoOfflineCellError[]
  settings: { refresh_days: number; move_budget_gb: number }
}

/** Body of `POST /offline/update` with `dry_run`: the size of the move. */
export interface GeoOfflineEstimate {
  to_build: string
  cells: number
  bytes: number
}

/** 202 body of the offline map actions; `status` is `requested` or `queued_after_current`. */
export interface GeoOfflineRun {
  status: string
}

/** Setting `geodata.derived_rebuild`: when outdated derived cells are rebuilt. */
export type GeoDerivedRebuild = 'manual' | 'monthly' | 'with_updates'
/** Setting `geodata.brouter_mode`: routing segments downloaded or built on this server. */
export type GeoBRouterMode = 'download' | 'build'

export const GEO_DERIVED_REBUILD_VALUES: readonly GeoDerivedRebuild[] = ['manual', 'monthly', 'with_updates']
export const GEO_BROUTER_MODE_VALUES: readonly GeoBRouterMode[] = ['download', 'build']

export interface GeoDefaults {
  features: GeoFeature[]
  auto_update: boolean
  derived_rebuild?: GeoDerivedRebuild
  brouter_mode?: GeoBRouterMode
  /**
   * Whether the instance running the map work can build routing segments,
   * as it recorded at its start. `build` is offered only when it can; a
   * stored `build` stays stored when it cannot, and building then fails.
   */
  segment_build?: { available: boolean; recorded_at: string | null }
  /** Values this server offers for the two settings (by its measurements). */
  offered?: {
    derived_rebuild?: GeoDerivedRebuild[]
    brouter_mode?: GeoBRouterMode[]
    /** Pairs of offered values that are not offered together (PUT refuses them with 422). */
    excluded?: GeoPolicyPair[]
  }
}

/** One combination of the two derived data settings. */
export interface GeoPolicyPair {
  derived_rebuild: GeoDerivedRebuild
  brouter_mode: GeoBRouterMode
}

/** Whether the server does not offer `derivedRebuild` together with `brouterMode`. */
export function policyCombinationExcluded(
  defaults: GeoDefaults | undefined,
  derivedRebuild: GeoDerivedRebuild | undefined,
  brouterMode: GeoBRouterMode | undefined,
): boolean {
  return (defaults?.offered?.excluded ?? []).some(
    p => p.derived_rebuild === derivedRebuild && p.brouter_mode === brouterMode,
  )
}

/** Body of `PUT /defaults`: every field optional; a value not offered is refused (422). */
export type GeoDefaultsUpdate = Partial<Omit<GeoDefaults, 'offered' | 'segment_build'>>

interface CreateGeoAreaCommon {
  features: GeoFeature[]
  categories?: string[]
  auto_update?: boolean
  ignore_disk_check?: boolean
  /**
   * Area request this add approves: the same transaction creates the area
   * and marks the request approved (404 `request_not_found`, 409
   * `request_not_pending`; nothing is created then).
   */
  request_id?: string
  /** Note to the requester with that approval (at most `GEO_REQUEST_NOTE_MAX` characters). */
  request_note?: string
  /** Detail level of `offline_map` (7-15; the server uses 13 without it). */
  offline_detail?: number
  /** Confirms that the managed offline map replaces a manually placed archive. */
  confirm_legacy_replace?: boolean
}

export interface CreateGeoCatalogAreaRequest extends CreateGeoAreaCommon {
  kind: 'catalog'
  region_id: string
}

/** A rectangle; the server chooses its sources (422 `bbox_invalid` / `no_source`). */
export interface CreateGeoBBoxAreaRequest extends CreateGeoAreaCommon {
  kind: 'bbox'
  /** Name shown to every user of this server. */
  label: string
  bbox: GeoBBox
}

export type CreateGeoAreaRequest = CreateGeoCatalogAreaRequest | CreateGeoBBoxAreaRequest

export interface UpdateGeoAreaRequest {
  features?: GeoFeature[]
  categories?: string[]
  auto_update?: boolean
  label?: string
  ignore_disk_check?: boolean
  /** New detail level of an area with `offline_map`; alone it changes only the detail. */
  offline_detail?: number
  confirm_legacy_replace?: boolean
}

/**
 * Row actions that only request work (202). `rebuild` rebuilds every derived
 * cell of the area; `rebuild_outdated` only the cells whose inputs changed
 * (409 while the area is worked on or removed, 422 `nothing_to_build`
 * without derived data).
 */
export type GeoAreaAction = 'refresh' | 'redownload' | 'rebuild' | 'rebuild_outdated' | 'reimport' | 'retry'

/** Area features whose cells are derived and can be outdated. */
export const GEO_DERIVED_FEATURES: readonly GeoFeature[] = ['routing_brouter', 'routing_badrouter', 'coverage']

/**
 * Whether derived cells of the area are outdated, and how many (0 when the
 * server reports the state without counts).
 */
export function outdatedCells(area: Pick<GeoArea, 'features_status'>): { outdated: boolean; count: number } {
  let outdated = false
  let count = 0
  for (const f of GEO_DERIVED_FEATURES) {
    const st = area.features_status[f]
    if (!st) continue
    const n = st.cells_outdated ?? 0
    if (st.state === 'outdated' || n > 0) outdated = true
    count += n
  }
  return { outdated, count }
}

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

/**
 * 201 body of POST /areas. A rectangle also reports the warnings of the
 * source choice; its chosen sources are the area's own `sources`.
 */
export interface GeoAreaCreated extends GeoArea {
  warnings?: GeoPlanWarning[] | null
}

export async function createGeoArea(req: CreateGeoAreaRequest): Promise<GeoAreaCreated> {
  return apiClient<GeoAreaCreated>(`${BASE}/areas`, { method: 'POST', body: req })
}

/** `confirm` is required when the patch removes `osm_data` (its map data is deleted). */
export async function updateGeoArea(id: string, req: UpdateGeoAreaRequest, confirm = false): Promise<GeoArea> {
  const qs = confirm ? '?confirm=true' : ''
  return apiClient<GeoArea>(`${BASE}/areas/${encodeURIComponent(id)}${qs}`, { method: 'PATCH', body: req })
}

export async function deleteGeoArea(id: string): Promise<void> {
  await apiClient(`${BASE}/areas/${encodeURIComponent(id)}?confirm=true`, { method: 'DELETE' })
}

// ── Planned changes ──────────────────────────────────────────────────────────

/** Task that applies a planned change on its day. */
export const GEO_CHANGE_AREA_TASK = 'geodata.change_area'

/**
 * Body of `POST /areas/{id}/planned-changes`: the day (`YYYY-MM-DD`, from
 * tomorrow on) and either a feature delta and/or automatic updates, or the
 * removal of the area.
 */
export interface PlanGeoAreaChangeRequest {
  date: string
  add_features?: GeoFeature[]
  remove_features?: GeoFeature[]
  auto_update?: boolean
  delete?: true
  offline_detail?: number
}

/** Codes of the planned-change endpoints besides the feature codes of PATCH. */
export const GEO_PLANNED_CHANGE_ERRORS = {
  /** A change for this area on this day exists already (409). */
  exists: 'planned_change_exists',
  /** The day has begun already in the zone of the tasks (422). */
  runAtInPast: 'run_at_in_past',
  /** The request changes nothing (422). */
  nothingPlanned: 'nothing_planned',
  /** Discarding: the change is unknown, discarded or has run already (404). */
  notFound: 'planned_change_not_found',
  /** Discarding: the change is being applied right now (409). */
  running: 'planned_change_running',
} as const

/** A planned change must be confirmed when it removes the area or its map data. */
export function plannedChangeNeedsConfirm(req: PlanGeoAreaChangeRequest): boolean {
  return req.delete === true || (req.remove_features ?? []).includes('osm_data')
}

/** Plans a change of an area; `confirm` is sent when the change needs it. */
export async function planGeoAreaChange(id: string, req: PlanGeoAreaChangeRequest): Promise<GeoPlannedChange> {
  const qs = plannedChangeNeedsConfirm(req) ? '?confirm=true' : ''
  return apiClient<GeoPlannedChange>(`${BASE}/areas/${encodeURIComponent(id)}/planned-changes${qs}`, {
    method: 'POST',
    body: req,
  })
}

/** Discards a planned change before its day. */
export async function discardGeoPlannedChange(id: string): Promise<void> {
  await apiClient(`${BASE}/planned-changes/${encodeURIComponent(id)}`, { method: 'DELETE' })
}

// ── Suggestions from activities ──────────────────────────────────────────────

/**
 * A catalogue country in which activities start outside every area with map
 * data. Only aggregates: other users appear as a count (0 below three), the
 * box is the extent of the asking admin's own start points.
 */
export interface GeoSuggestion {
  region_id: string
  /** Catalogue label; the UI names the region by id and ISO codes like catalogue entries. */
  label: string
  iso: string[]
  own_activities: number
  other_users: number
  /** Extent of the admin's own start points there; null without own activities. */
  own_bbox: GeoBBox | null
  /** An area of this region without map data exists: change it instead of adding one. */
  area_id: string | null
}

/** The computation took too long (503); a later request may be served from the cache. */
export const GEO_SUGGESTIONS_TIMEOUT = 'suggestions_timeout'

export const GEODATA_SUGGESTIONS_KEY = ['geodata-suggestions'] as const

export async function fetchGeodataSuggestions(): Promise<GeoSuggestion[]> {
  return (await apiClient<GeoSuggestion[] | null>(`${BASE}/suggestions`)) ?? []
}

export async function requestGeoAreaAction(
  id: string,
  action: GeoAreaAction,
  options: GeoActionOptions = {},
): Promise<void> {
  await apiClient(`${BASE}/areas/${encodeURIComponent(id)}/${action}`, { method: 'POST', body: options })
}

// ── Offline map actions ──────────────────────────────────────────────────────

/**
 * Sizes the move of the whole offline map to the newest build without
 * starting it (409 `offline_nothing_desired`, 503 `offline_upstream_unavailable`,
 * 409 `offline_schema_mismatch`). Reads the upstream; it can take a minute.
 */
export async function estimateOfflineUpdate(): Promise<GeoOfflineEstimate> {
  return apiClient<GeoOfflineEstimate>(`${BASE}/offline/update`, { method: 'POST', body: { dry_run: true } })
}

/** Starts the move of the whole offline map to the newest build. */
export async function requestOfflineUpdate(): Promise<GeoOfflineRun> {
  return apiClient<GeoOfflineRun>(`${BASE}/offline/update`, { method: 'POST', body: {} })
}

/** Retries the failed cells of the offline map (409 `offline_nothing_failed` when none failed). */
export async function retryOfflineCells(): Promise<GeoOfflineRun> {
  return apiClient<GeoOfflineRun>(`${BASE}/offline/retry`, { method: 'POST', body: {} })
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
export interface AvailableGeoArea extends GeoAreaNaming {
  /** Features whose data is in place; they stay listed while a refresh or re-import runs. */
  features: GeoFeature[]
  source_timestamp: string | null
  cells: GeoCellsBox | null
}

export const GEODATA_AVAILABLE_AREAS_KEY = ['geodata-available-areas'] as const

export async function fetchAvailableGeoAreas(): Promise<AvailableGeoArea[]> {
  return (await apiClient<AvailableGeoArea[] | null>('/geodata/areas')) ?? []
}

// ── Area requests ────────────────────────────────────────────────────────────

export type GeoAreaRequestStatus = 'pending' | 'approved' | 'declined'

/** How the area of an approved request stands now, derived on read by the server. */
export type GeoRequestAreaState = 'preparing' | 'ready' | 'failed'

/** A request as its requester sees it (`GET /geodata/requests`); `withdrawn` ones never appear. */
export interface GeoAreaRequest {
  id: string
  kind: GeoAreaKind
  /** Catalogue id of a catalogue request; null for a rectangle. */
  region_id: string | null
  iso: string[]
  /** The catalogue's label of the region; empty for a rectangle or a region the catalogue dropped. */
  region_label: string
  /** The requested rectangle; null for a catalogue request. */
  bbox: GeoBBox | null
  features: GeoFeature[]
  note: string
  status: GeoAreaRequestStatus
  created_at: string
  decided_at: string | null
  /** Note of the admin's decision; null without one. */
  decision_note: string | null
  /** Label of the area an approval created or linked; null before an approval or after its removal. */
  area_label: string | null
  /** How that area stands now; null without one. */
  area_state: GeoRequestAreaState | null
}

/** Body of `GET /geodata/requests`. */
export interface GeoAreaRequests {
  /** New requests are accepted (setting `geodata.requests_enabled`). */
  enabled: boolean
  /** Most pending requests a user may have. */
  max_pending: number
  /** Most requests a user may create within 24 hours. */
  max_per_day: number
  /** Largest rectangle a request may name, in square degrees (setting `geodata.max_bbox_sq_deg`). */
  max_bbox_sq_deg: number
  requests: GeoAreaRequest[]
}

/** A request as the admins see it. */
export interface GeoAdminAreaRequest extends GeoAreaRequest {
  requester: { id: string; username: string; display_name: string | null }
  /** The requester's account is in its deletion period (it can still be restored). */
  requester_deleted: boolean
  decided_by: string | null
  area_id: string | null
}

/** A page of the admin list (`GET /admin/geodata/requests`). */
export interface GeoAdminAreaRequests {
  requests: GeoAdminAreaRequest[]
  /** Cursor of the next page; null on the last one. */
  next_cursor: string | null
}

export type CreateGeoAreaRequestBody =
  | { kind: 'catalog'; region_id: string; features: GeoFeature[]; note?: string }
  | { kind: 'bbox'; bbox: GeoBBox; features: GeoFeature[]; note?: string }

/** Status filter of the admin list; absent = every request but withdrawn ones. */
export type GeoAdminRequestFilter = GeoAreaRequestStatus

/** Codes of the request API that the area error texts do not cover. */
export const GEO_REQUEST_API_ERRORS = {
  /** 403: the setting `geodata.requests_enabled` is off. */
  disabled: 'requests_disabled',
  /** 404: unknown, someone else's or not a request id. */
  notFound: 'request_not_found',
  /** 409: the request was decided or withdrawn in the meantime. */
  notPending: 'request_not_pending',
  /** 409: the user has `max_pending` pending requests. */
  limit: 'request_limit',
  /** 409: the user has a pending request for the same region or rectangle. */
  duplicate: 'request_duplicate',
  /** 422: the region is an area with every requested function already (`details.features`). */
  featuresAvailable: 'features_already_available',
  /** 429: too many requests created within 24 hours. */
  rate: 'request_rate',
  /** 422: the area to link does not exist (any more). */
  areaNotFound: 'area_not_found',
  noteTooLong: 'note_too_long',
} as const

/** Longest note of a request or a decision, in characters. */
export const GEO_REQUEST_NOTE_MAX = 1000

/** A catalogue region as every signed-in user may request it (`GET /geodata/catalog`). */
export type GeoUserCatalogEntry = Omit<GeoCatalogEntry, 'size_mb' | 'source_missing'> & {
  /** Functions the region's area has or is being prepared for; empty when it is no area. */
  area_features: GeoFeature[]
}

export const GEODATA_USER_CATALOG_KEY = ['geodata-user-catalog'] as const

export async function fetchRequestableRegions(): Promise<GeoUserCatalogEntry[]> {
  return (await apiClient<GeoUserCatalogEntry[] | null>('/geodata/catalog')) ?? []
}

export const GEODATA_REQUESTS_KEY = ['geodata-requests'] as const
export const GEODATA_ADMIN_REQUESTS_KEY = ['geodata-admin-requests'] as const

export async function fetchGeoAreaRequests(): Promise<GeoAreaRequests> {
  const body = await apiClient<GeoAreaRequests>('/geodata/requests')
  return { ...body, requests: body.requests ?? [] }
}

export async function createGeoAreaRequest(req: CreateGeoAreaRequestBody): Promise<GeoAreaRequest> {
  return apiClient<GeoAreaRequest>('/geodata/requests', { method: 'POST', body: req })
}

/** Withdraws a pending request of the caller (204). */
export async function withdrawGeoAreaRequest(id: string): Promise<void> {
  await apiClient(`/geodata/requests/${encodeURIComponent(id)}`, { method: 'DELETE' })
}

/** Page size of the admin list. */
export const GEO_ADMIN_REQUESTS_PAGE = 50

/** One page of the admin list; `cursor` is `next_cursor` of the previous page. */
export async function fetchAdminGeoAreaRequests(
  status?: GeoAdminRequestFilter,
  cursor?: string,
): Promise<GeoAdminAreaRequests> {
  const params = new URLSearchParams({ limit: String(GEO_ADMIN_REQUESTS_PAGE) })
  if (status) params.set('status', status)
  if (cursor) params.set('cursor', cursor)
  const body = await apiClient<GeoAdminAreaRequests | null>(`${BASE}/requests?${params}`)
  return { requests: body?.requests ?? [], next_cursor: body?.next_cursor ?? null }
}

/** Approves a request by linking an area that already exists (idempotent for the same area). */
export async function approveGeoAreaRequest(id: string, areaId: string, note?: string): Promise<GeoAdminAreaRequest> {
  return apiClient<GeoAdminAreaRequest>(`${BASE}/requests/${encodeURIComponent(id)}/approve`, {
    method: 'POST',
    body: { area_id: areaId, ...(note ? { note } : {}) },
  })
}

export async function declineGeoAreaRequest(id: string, note?: string): Promise<GeoAdminAreaRequest> {
  return apiClient<GeoAdminAreaRequest>(`${BASE}/requests/${encodeURIComponent(id)}/decline`, {
    method: 'POST',
    body: note ? { note } : {},
  })
}

export async function fetchGeodataStorage(): Promise<GeoStorage> {
  return apiClient<GeoStorage>(`${BASE}/storage`)
}

export async function fetchGeodataDefaults(): Promise<GeoDefaults> {
  return apiClient<GeoDefaults>(`${BASE}/defaults`)
}

/** Saves only the fields given; `offered` is read-only and never sent. */
export async function putGeodataDefaults(update: GeoDefaultsUpdate): Promise<GeoDefaults> {
  const body: GeoDefaultsUpdate = {}
  if (update.features !== undefined) body.features = update.features
  if (update.auto_update !== undefined) body.auto_update = update.auto_update
  if (update.derived_rebuild !== undefined) body.derived_rebuild = update.derived_rebuild
  if (update.brouter_mode !== undefined) body.brouter_mode = update.brouter_mode
  return apiClient<GeoDefaults>(`${BASE}/defaults`, { method: 'PUT', body })
}

// ── Cleanup of unassigned cells and intermediate files ───────────────────────

/** Codes of `POST /cleanup` that refuse a cell (422, `details.cell` names it). */
export const GEO_CLEANUP_ERRORS = {
  invalidCell: 'invalid_cell',
  wrongKind: 'wrong_kind',
  noRow: 'no_row',
  desired: 'desired',
} as const

/** Codes of `POST /cleanup-intermediate` about the files the admin confirmed. */
export const GEO_CLEANUP_INTERMEDIATE_ERRORS = {
  /** 409: the files differ from the confirmed count and size; `details` has the current `{kind, count, bytes}`. */
  listingChanged: 'listing_changed',
  /** 422: the kind has no files (any more). */
  nothingToDelete: 'nothing_to_delete',
} as const

/** 202 body of `POST /cleanup`. */
export interface GeoCleanupRequested {
  requested: number
}

/**
 * Asks the next run to delete cells no area needs. The server checks every
 * cell (422 naming the first refused one) and deletes nothing itself.
 */
export async function requestGeodataCleanup(kind: string, cells: string[]): Promise<GeoCleanupRequested> {
  return apiClient<GeoCleanupRequested>(`${BASE}/cleanup`, {
    method: 'POST',
    body: { kind, cells, confirm: true },
  })
}

/** 200 body of `DELETE /cleanup`. */
export interface GeoCleanupWithdrawn {
  withdrawn: number
}

/** Takes back the pending cleanup requests of cells of one kind; cells without a request are skipped. */
export async function withdrawGeodataCleanup(kind: string, cells: string[]): Promise<GeoCleanupWithdrawn> {
  return apiClient<GeoCleanupWithdrawn>(`${BASE}/cleanup`, { method: 'DELETE', body: { kind, cells } })
}

/** The files a request to delete an intermediate kind covers (202 body of `POST /cleanup-intermediate`). */
export interface GeoIntermediateListing {
  kind: string
  count: number
  bytes: number
}

/**
 * Asks the next run to delete the intermediate files of one kind (`source`,
 * `filtered`, `dem_source`) as the admin saw them: `count` and `bytes` must
 * match the current listing (409 `listing_changed` with the current one).
 */
export async function requestGeodataIntermediateCleanup(
  kind: GeoCleanupIntermediateKind,
  confirmed: { count: number; bytes: number },
): Promise<GeoIntermediateListing> {
  return apiClient<GeoIntermediateListing>(`${BASE}/cleanup-intermediate`, {
    method: 'POST',
    body: { kind, confirm: true, count: confirmed.count, bytes: confirmed.bytes },
  })
}

/** 200 body of `DELETE /cleanup-intermediate`; `withdrawn` is false when no request was pending. */
export interface GeoIntermediateWithdrawn {
  kind: string
  withdrawn: boolean
}

/** Takes back the pending request to delete an intermediate kind. */
export async function withdrawGeodataIntermediateCleanup(
  kind: GeoCleanupIntermediateKind,
): Promise<GeoIntermediateWithdrawn> {
  return apiClient<GeoIntermediateWithdrawn>(`${BASE}/cleanup-intermediate`, { method: 'DELETE', body: { kind } })
}

// ── Expert actions (endpoints outside the area model) ────────────────────────

export interface ExpertJobResponse {
  job_id?: string
  status: string
}

/** Runs the enrichment again for all imported map data. */
export async function retryMapEnrichment(): Promise<ExpertJobResponse> {
  return apiClient<ExpertJobResponse>('/admin/osm-import/retry-enrichment', { method: 'POST' })
}

// ── Helpers ──────────────────────────────────────────────────────────────────

/**
 * Largest rectangle in square degrees from the admin settings
 * (`geodata.max_bbox_sq_deg`); the default when absent or not a positive number.
 */
export function maxBBoxSqDegFrom(settings: SettingsResponse | undefined): number {
  const raw = settings?.geodata?.max_bbox_sq_deg?.value
  const n = raw == null ? Number.NaN : Number(raw)
  return Number.isFinite(n) && n > 0 ? n : DEFAULT_MAX_BBOX_SQ_DEG
}

/** Error code of a failed geodata call (`error` or `code` of the JSON body). */
export function geodataApiErrorCode(err: unknown): string | null {
  if (!(err instanceof ApiError)) return null
  const code = err.json?.error ?? err.json?.code
  return typeof code === 'string' ? code : null
}

/**
 * Parameters of a failed geodata call: `details` of the machine error body,
 * else `params`; null when neither is an object.
 */
export function geodataApiErrorDetails(err: unknown): Record<string, unknown> | null {
  if (!(err instanceof ApiError)) return null
  for (const field of ['details', 'params'] as const) {
    const v = err.json?.[field]
    if (v && typeof v === 'object' && !Array.isArray(v)) return v as Record<string, unknown>
  }
  return null
}

/** HTTP status of a failed geodata call. */
export function geodataApiStatus(err: unknown): number | null {
  return err instanceof ApiError ? err.status : null
}

/**
 * Requirements of a feature on this server: when routing segments are built
 * here (`brouter_mode` = build), BRouter routing also needs the map data the
 * segments are built from.
 */
export function featureRequirements(feature: GeoFeature, brouterMode?: GeoBRouterMode): readonly GeoFeature[] {
  if (feature === 'routing_brouter' && brouterMode === 'build') return ['osm_data']
  return GEO_FEATURE_REQUIRES[feature]
}

/** Features of `selected` plus every feature they require, in canonical order. */
export function withRequirements(selected: readonly GeoFeature[], brouterMode?: GeoBRouterMode): GeoFeature[] {
  const set = new Set<GeoFeature>()
  const add = (f: GeoFeature) => {
    if (set.has(f)) return
    set.add(f)
    for (const r of featureRequirements(f, brouterMode)) add(r)
  }
  for (const f of selected) add(f)
  return GEO_FEATURES.filter(f => set.has(f))
}

/** Selected features that require `feature` (it cannot be removed while they are selected). */
export function dependentsOf(
  feature: GeoFeature,
  selected: readonly GeoFeature[],
  brouterMode?: GeoBRouterMode,
): GeoFeature[] {
  return GEO_FEATURES.filter(f => selected.includes(f) && featureRequirements(f, brouterMode).includes(feature))
}

/** Features of `fs` in canonical order without repeats. */
export function sortFeatures(fs: readonly GeoFeature[]): GeoFeature[] {
  return GEO_FEATURES.filter(f => fs.includes(f))
}
