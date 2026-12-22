// Synthetic areas and plans for the geodata component tests. The shapes
// follow the JSON of the geodata handlers (field and param names included).
import type {
  GeoAdminAreaRequest,
  GeoArea,
  GeoCatalogEntry,
  GeoDefaults,
  GeoOfflineStorage,
  GeoPlan,
  GeoPlanArea,
  GeoPlanFilesystem,
  GeoPlannedChange,
  GeoStorage,
} from '@/api/geodata'

/**
 * Every plan warning code the backend emits (`geodata.Warn*`), with its params.
 * Each needs a localized text.
 */
export const BACKEND_PLAN_WARNINGS: { code: string; params: Record<string, unknown> }[] = [
  { code: 'long_run', params: { area: 'region-b', seconds: 3 * 86400 } },
  { code: 'redownload_needed', params: { area: 'region-b', source: 'region-b', download_bytes: 4.9 * 1024 ** 3 } },
  { code: 'source_shared', params: { area: 'region-b', source: 'region-b', areas: ['region-c'] } },
  { code: 'size_unknown', params: { source: 'region-b' } },
  { code: 'database_unchecked', params: { bytes: 2 * 1024 ** 3 } },
  { code: 'disk_check_failed', params: { errors: ['statfs /data/osm: permission denied'] } },
  { code: 'shared_cells', params: { area: 'region-b', kind: 'coverage_cell', areas: ['region-c'] } },
  { code: 'categories_unknown', params: { area: 'region-b' } },
  { code: 'outside_coverage', params: { area: 'region-b' } },
  { code: 'source_missing', params: { area: 'region-b', source: 'region-c' } },
  { code: 'source_gone', params: { area: 'region-b', source: 'region-c' } },
  { code: 'approximate_border', params: { area: 'region-b', a: 'AT', b: 'IT' } },
  { code: 'inside_area', params: { area: 'new-1', inside: 'region-c' } },
  { code: 'offline_upstream_unavailable', params: { area: 'region-b', reason: 'unreachable' } },
  { code: 'offline_schema_mismatch', params: { area: 'region-b', schema: '5.0.0', supported_major: 4 } },
  {
    code: 'offline_legacy_archive',
    params: {
      area: 'region-b',
      path: 'data/tiles/basemap.pmtiles',
      bytes: 106_430_464,
      modified_at: '2026-11-02T10:00:00Z',
    },
  },
  { code: 'offline_unavailable', params: { area: 'region-b', reason: 'store_unwritable' } },
  { code: 'offline_seams', params: { area: 'region-b', build_date: '20261207', neighbour_dates: ['20261130'] } },
]

/** Failure codes of an offline map cell (`geodata.Code*` of the offline map run); each needs a localized text. */
export const BACKEND_OFFLINE_CELL_ERROR_CODES: readonly string[] = [
  'upstream_unavailable',
  'upstream_build_gone',
  'schema_mismatch',
  'insufficient_disk',
  'verify_failed',
  'store_failed',
  'timeout',
  'disk_low',
  'interrupted',
  'cancelled',
]

/**
 * Every area error code the backend records in `last_error.code`
 * (`geodata.Code*` of the steps and the run, and the `osm.*` pipeline codes).
 * Each needs a localized text.
 */
export const BACKEND_AREA_ERROR_CODES: readonly string[] = [
  'interrupted',
  'cancelled',
  'timeout',
  'disk_low',
  'insufficient_disk',
  'source_too_old',
  'source_missing',
  'source_gone',
  'no_data',
  'failed_before_adoption',
  'categories_unknown',
  'sources_invalid',
  'step_failed',
  'step_unavailable',
  'build_unavailable',
  'volume_not_configured',
  'source_not_in_catalog',
  'source_fetch_failed',
  'cells_failed',
  'segment_format_mismatch',
  'coverage_build_failed',
  'coverage_not_loaded',
  'routing_tiles_failed',
  'routing_rebuild_in_progress',
  'osm_remove_failed',
  'osm_extract_failed',
  'osm.import.advisory_lock_failed',
  'osm.import.data_dir_create_failed',
  'osm.import.download_failed',
  'osm.import.failed',
  'osm.import.insufficient_disk_space',
  'osm.import.invalid_staging_schema',
  'osm.import.lock_connection_unavailable',
  'osm.import.lua_write_failed',
  'osm.import.merge_failed',
  'osm.import.osm2pgsql_failed',
  'osm.import.osm2pgsql_start_failed',
  'osm.import.osmium_preprocess_failed',
  'osm.import.region_already_running',
  'osm.import.source_missing',
  'osm.import.staging_schema_create_failed',
  'osm.enrichment.empty_extent',
  'osm.enrichment.spatial_failed',
]

/** Every error code of the geodata admin API (`{"error": code}`). */
export const BACKEND_API_ERROR_CODES: readonly string[] = [
  'adoption_pending',
  'geodata_unavailable',
  'invalid_request',
  'body_too_large',
  'not_found',
  'area_exists',
  'area_working',
  'area_deleting',
  'confirm_required',
  'nothing_pending',
  'no_osm_data',
  'nothing_to_build',
  'unknown_region',
  'invalid_area',
  'settings_unavailable',
  'unknown_feature',
  'duplicate_feature',
  'no_feature',
  'requirement_missing',
  'feature_not_offered',
  'unknown_category',
  'duplicate_category',
  'bbox_invalid',
  'no_source',
  'sources_invalid',
  'value_not_offered',
  'value_combination_not_offered',
  'build_needs_map_data',
  'planned_change_exists',
  'run_at_in_past',
  'nothing_planned',
  'suggestions_timeout',
  'offline_detail_invalid',
  'offline_detail_without_feature',
  'offline_unavailable',
  'offline_no_cells',
  'offline_legacy_confirm_required',
  'offline_nothing_desired',
  'offline_nothing_failed',
  'offline_upstream_unavailable',
  'offline_schema_mismatch',
]

/** Codes of `POST /admin/geodata/cleanup` that refuse a cell (`details.cell`). */
export const BACKEND_CLEANUP_ERROR_CODES: readonly string[] = ['invalid_cell', 'wrong_kind', 'no_row', 'desired']

export const ALL_CATEGORIES = [
  'summits',
  'passes',
  'settlements',
  'gastronomy',
  'accommodation',
  'infrastructure',
  'transport',
  'viewpoints',
  'shops',
  'sport',
  'camping',
  'information',
  'landmarks',
  'religion',
  'ways',
  'waterways',
  'forests',
  'glaciers',
  'wetlands',
  'boundaries',
  'pistes',
  'lifts',
  'ferries',
  'climbing',
  'routes',
  'landuse',
  'railways',
  'wind_turbines',
]

export function makeArea(overrides: Partial<GeoArea> = {}): GeoArea {
  return {
    id: 'region-a',
    kind: 'catalog',
    label: 'Region A',
    bbox: { min_lon: 9.5, min_lat: 46.3, max_lon: 17.2, max_lat: 49.1 },
    features: ['osm_data', 'elevation', 'routing_brouter'],
    categories: [],
    categories_all: ALL_CATEGORIES,
    auto_update: true,
    state: 'ok',
    osm: { has_data: true, source_timestamp: '2026-12-01T00:00:00Z', generation: 1, last_import_failed: false },
    sources: [{ id: 'region-a', state: 'present', source_timestamp: '2026-12-01T00:00:00Z', size_bytes: 724_000_000 }],
    features_status: {
      osm_data: { state: 'ok', cells_present: 0, cells_empty: 0, cells_failed: 0, cells_total: 0 },
      elevation: { state: 'ok', cells_present: 36, cells_empty: 0, cells_failed: 0, cells_total: 36 },
      routing_brouter: { state: 'ok', cells_present: 4, cells_empty: 0, cells_failed: 0, cells_total: 4 },
    },
    requested_ops: [],
    last_error: null,
    next_attempt_at: null,
    hires_dem_cells: 0,
    manual_requested: false,
    continues_at: null,
    update: { last_seconds: 1200, period_seconds: 604800 },
    working_job_id: null,
    ...overrides,
  }
}

/**
 * A planned change as the area view lists it: 00:00 of 15 July 2027 in
 * Europe/Berlin, removing BRouter routing.
 */
export function plannedChange(overrides: Partial<GeoPlannedChange> = {}): GeoPlannedChange {
  return {
    id: '0b9d2f1e-0000-4000-8000-000000000001',
    run_at: '2027-07-14T22:00:00Z',
    add_features: [],
    remove_features: ['routing_brouter'],
    auto_update: null,
    delete: false,
    ...overrides,
  }
}

/** Plan entry of an area without work. */
export function emptyPlanArea(id: string): GeoPlanArea {
  return { id, steps: [], seconds: 0, basis: 'default' }
}

/** File system of a plan; `missing_bytes` is the shortfall with margin and reserve. */
export function planFilesystem(overrides: Partial<GeoPlanFilesystem> = {}): GeoPlanFilesystem {
  return {
    volumes: ['osm', 'dem', 'database'],
    need_bytes: 5 * 1024 ** 3,
    free_bytes: 30 * 1024 ** 3,
    missing_bytes: 0,
    ok: true,
    ...overrides,
  }
}

export function makePlan(overrides: Partial<GeoPlan> = {}): GeoPlan {
  return {
    areas: [
      {
        id: 'region-b',
        // Larger than the step sum: the area estimate also covers the
        // per-megabyte lower bound of the source.
        seconds: 1800,
        basis: 'default',
        steps: [
          {
            step: 'source_fetch',
            download_bytes: 380 * 1024 * 1024,
            volumes: [{ name: 'osm', persistent: 380 * 1024 * 1024, transient: 0 }],
            seconds: 300,
            basis: 'default',
          },
          {
            step: 'osm_import',
            volumes: [{ name: 'osm', persistent: 0, transient: 760 * 1024 * 1024 }],
            database_persistent: 1.9 * 1024 ** 3,
            database_transient: 1.9 * 1024 ** 3,
            seconds: 900,
            basis: 'default',
          },
          {
            step: 'dem_download',
            cells: 18,
            volumes: [{ name: 'dem', persistent: 470 * 1024 * 1024, transient: 0 }],
            seconds: 300,
            basis: 'default',
          },
        ],
      },
    ],
    totals: {
      download_bytes: 380 * 1024 * 1024,
      filesystems: [planFilesystem()],
      database_bytes: 1.9 * 1024 ** 3,
    },
    ok: true,
    warnings: [],
    ...overrides,
  }
}

/** Catalogue entry with the given fields; a country in Europe by default. */
export function catalogEntry(overrides: Partial<GeoCatalogEntry> & { id: string }): GeoCatalogEntry {
  return {
    label: overrides.id,
    name: overrides.id,
    continent: 'europe',
    parent: 'europe',
    class: 'country',
    iso: [],
    bbox: { min_lon: 10, min_lat: 46, max_lon: 11, max_lat: 47 },
    size_mb: 0,
    installed: false,
    source_missing: false,
    ...overrides,
  }
}

/**
 * Synthetic catalogue: countries in two continents, a country with a
 * subdivision that has its own subdivision, a top-level country, a
 * territory, a collection and a continent, and an entry no longer available.
 */
export const CATALOG: GeoCatalogEntry[] = [
  catalogEntry({
    id: 'region-a',
    label: 'Region A',
    name: 'Region A',
    bbox: { min_lon: 9.5, min_lat: 46.3, max_lon: 17.2, max_lat: 49.1 },
    size_mb: 690,
    installed: true,
  }),
  catalogEntry({
    id: 'region-b',
    label: 'Region B',
    name: 'Region B',
    bbox: { min_lon: 13.3, min_lat: 45.4, max_lon: 16.6, max_lat: 46.9 },
    size_mb: 380,
  }),
  catalogEntry({
    id: 'region-c',
    label: 'Region C',
    name: 'Region C',
    continent: 'asia',
    parent: 'asia',
    bbox: { min_lon: 80, min_lat: 26, max_lon: 88, max_lat: 31 },
    size_mb: 120,
  }),
  catalogEntry({ id: 'region-b-north', name: 'Region B North', parent: 'region-b', class: 'subdivision' }),
  catalogEntry({ id: 'region-b-north-coast', name: 'Region B Coast', parent: 'region-b-north', class: 'subdivision' }),
  catalogEntry({ id: 'russia', name: 'Russian Federation', continent: 'russia', parent: '', iso: ['RU'] }),
  catalogEntry({ id: 'azores', name: 'Azores', class: 'territory' }),
  catalogEntry({ id: 'alps', name: 'Alps', class: 'collection' }),
  catalogEntry({ id: 'europe', name: 'Europe', parent: '', class: 'continent', size_mb: 28000 }),
  catalogEntry({ id: 'asia', name: 'Asia', continent: 'asia', parent: '', class: 'continent' }),
  catalogEntry({ id: 'san-marino', name: 'San Marino', iso: ['SM'], source_missing: true }),
]

/** Capabilities with the given features configured and available. */
export function capabilitiesWith(keys: string[]) {
  return {
    features: Object.fromEntries(keys.map(k => [k, { configured: true, available: true }])),
  }
}

/**
 * Body of `GET /admin/geodata/storage` with unassigned cells and intermediate
 * files, field for field as the handler writes it.
 */
export function storageWithCleanup(overrides: Partial<GeoStorage> = {}): GeoStorage {
  return {
    filesystems: [
      { volumes: ['osm', 'dem', 'routing', 'database'], free_bytes: 30 * 1024 ** 3, total_bytes: 500 * 1024 ** 3 },
    ],
    kinds: [
      { kind: 'routing_tile', count: 40, bytes: 4 * 1024 ** 3 },
      { kind: 'dem_cell', count: 36, bytes: 900 * 1024 ** 2 },
    ],
    sources: { count: 2, bytes: 1500 * 1024 ** 2 },
    extracts: { count: 1, bytes: 80 * 1024 ** 2 },
    database: { osm_bytes: 5 * 1024 ** 3 },
    unassigned_osm_rows: 0,
    adopted: true,
    unassigned: [
      {
        kind: 'routing_tile',
        groups: [
          {
            cells: ['46_10', '46_11', '47_10', '47_11'],
            bytes: 400 * 1024 ** 2,
            adopted: true,
            bbox: { min_lon: 10, min_lat: 46, max_lon: 12, max_lat: 48 },
          },
          {
            // 10 × 4 degrees: larger than a rectangle area may be (25 square degrees).
            cells: ['50_0', '53_9'],
            bytes: 2 * 1024 ** 3,
            adopted: false,
            bbox: { min_lon: 0, min_lat: 50, max_lon: 10, max_lat: 54 },
          },
        ],
      },
      {
        kind: 'dem_cell',
        groups: [
          {
            cells: ['N47E011'],
            bytes: 25 * 1024 ** 2,
            adopted: true,
            bbox: { min_lon: 11, min_lat: 47, max_lon: 12, max_lat: 48 },
          },
        ],
      },
    ],
    intermediate: [
      { kind: 'source', count: 1, bytes: 700 * 1024 ** 2, deletable: true },
      { kind: 'filtered', count: 0, bytes: 0, deletable: true },
      { kind: 'part', count: 1, bytes: 10 * 1024 ** 2, deletable: false },
      { kind: 'dem_source', count: 618, bytes: 20 * 1024 ** 3, deletable: true },
    ],
    ...overrides,
  }
}

/** Body of `GET /admin/geodata/defaults` with both settings and their offered values. */
export function defaultsWithPolicy(overrides: Partial<GeoDefaults> = {}): GeoDefaults {
  return {
    features: ['osm_data', 'elevation'],
    auto_update: true,
    derived_rebuild: 'manual',
    brouter_mode: 'download',
    offered: { derived_rebuild: ['manual', 'monthly'], brouter_mode: ['download'] },
    ...overrides,
  }
}

/** A pending rectangle request of a synthetic user, as the admin list returns it. */
export function makeAdminRequest(overrides: Partial<GeoAdminAreaRequest> = {}): GeoAdminAreaRequest {
  return {
    id: 'req-1',
    kind: 'bbox',
    region_id: null,
    iso: [],
    region_label: '',
    bbox: { min_lon: 10.5, min_lat: 45.5, max_lon: 11, max_lat: 46 },
    features: ['osm_data', 'elevation'],
    note: '',
    status: 'pending',
    created_at: '2026-12-01T10:00:00Z',
    decided_at: null,
    decision_note: null,
    area_label: null,
    area_state: null,
    requester: { id: 'user-1', username: 'alex', display_name: null },
    requester_deleted: false,
    decided_by: null,
    area_id: null,
    ...overrides,
  }
}

/** `offline` of `GET /admin/geodata/storage`: a managed map with two areas, nothing moving or failed. */
export function makeOfflineStorage(overrides: Partial<GeoOfflineStorage> = {}): GeoOfflineStorage {
  return {
    mode: 'managed',
    store: 'local',
    available: true,
    unavailable_reason: null,
    target: { build: '20261207', schema_version: '4.0.0', schema_compatible: true },
    latest_build: '20261207',
    overview: { bytes: 52 * 1024 ** 2, build: '20261207', built_at: '2026-12-08T03:00:00Z' },
    cells: {
      desired: 7,
      present: 7,
      failed: 0,
      working: 0,
      bytes: 3 * 1024 ** 3,
      builds: [{ build: '20261207', cells: 7 }],
    },
    move: null,
    schemas: [{ major: 4, cells: 7 }],
    legacy: { present: false, path: null, bytes: null, modified_at: null, replace_confirmed: false },
    areas: [
      { id: 'region-a', max_zoom: 13, state: 'ok', cells: 4, cells_bytes: 2 * 1024 ** 3 },
      { id: 'region-b', max_zoom: 12, state: 'ok', cells: 3, cells_bytes: 1024 ** 3 },
    ],
    errors: [],
    settings: { refresh_days: 30, move_budget_gb: 20 },
    ...overrides,
  }
}
