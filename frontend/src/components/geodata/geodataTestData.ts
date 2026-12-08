// Synthetic areas and plans for the geodata component tests.
import type { GeoArea, GeoCatalogEntry, GeoPlan } from '@/api/geodata'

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
    ...overrides,
  }
}

export function makePlan(overrides: Partial<GeoPlan> = {}): GeoPlan {
  return {
    areas: [
      {
        id: 'region-b',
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
      filesystems: [
        { volumes: ['osm', 'dem', 'database'], need_bytes: 5 * 1024 ** 3, free_bytes: 30 * 1024 ** 3, ok: true },
      ],
      database_bytes: 1.9 * 1024 ** 3,
    },
    ok: true,
    warnings: [],
    ...overrides,
  }
}

export const CATALOG: GeoCatalogEntry[] = [
  {
    id: 'region-a',
    label: 'Region A',
    continent: 'Europe',
    bbox: { min_lon: 9.5, min_lat: 46.3, max_lon: 17.2, max_lat: 49.1 },
    size_mb: 690,
    installed: true,
  },
  {
    id: 'region-b',
    label: 'Region B',
    continent: 'Europe',
    bbox: { min_lon: 13.3, min_lat: 45.4, max_lon: 16.6, max_lat: 46.9 },
    size_mb: 380,
    installed: false,
  },
  {
    id: 'region-c',
    label: 'Region C',
    continent: 'Asia',
    bbox: { min_lon: 80, min_lat: 26, max_lon: 88, max_lat: 31 },
    size_mb: 120,
    installed: false,
  },
]

/** Capabilities with the given features configured and available. */
export function capabilitiesWith(keys: string[]) {
  return {
    features: Object.fromEntries(keys.map(k => [k, { configured: true, available: true }])),
  }
}
