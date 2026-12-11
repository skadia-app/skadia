import { beforeEach, describe, expect, it, vi } from 'vitest'

const apiClient = vi.hoisted(() => vi.fn())

vi.mock('./client', async importOriginal => ({
  ...(await importOriginal<typeof import('./client')>()),
  apiClient,
}))

import { ApiError } from './client'
import { defaultsWithPolicy, storageWithCleanup } from '@/components/geodata/geodataTestData'
import {
  approveGeoAreaRequest,
  createGeoAreaRequest,
  declineGeoAreaRequest,
  deleteGeoArea,
  dependentsOf,
  discardGeoPlannedChange,
  estimateOfflineUpdate,
  fetchAdminGeoAreaRequests,
  fetchGeoAreaRequests,
  fetchRequestableRegions,
  fetchGeoAreas,
  fetchGeodataDefaults,
  fetchGeodataStorage,
  fetchGeodataSuggestions,
  geodataApiErrorCode,
  geodataApiErrorDetails,
  GEO_FEATURES,
  GEO_FEATURE_CAPABILITY,
  planGeoAreaChange,
  planGeodataChanges,
  putGeodataDefaults,
  requestGeodataCleanup,
  requestGeodataIntermediateCleanup,
  requestGeoAreaAction,
  requestOfflineUpdate,
  retryOfflineCells,
  updateGeoArea,
  withRequirements,
  withdrawGeoAreaRequest,
  withdrawGeodataCleanup,
  withdrawGeodataIntermediateCleanup,
} from './geodata'

describe('geodata feature rules', () => {
  it('adds requirements in canonical order', () => {
    expect(withRequirements(['routing_badrouter'])).toEqual(['osm_data', 'elevation', 'routing_badrouter', 'coverage'])
    expect(withRequirements(['coverage'])).toEqual(['osm_data', 'coverage'])
    expect(withRequirements(['routing_brouter'])).toEqual(['routing_brouter'])
  })

  it('makes BRouter routing need map data while segments are built on the server', () => {
    expect(withRequirements(['routing_brouter'], 'download')).toEqual(['routing_brouter'])
    expect(withRequirements(['routing_brouter'], 'build')).toEqual(['osm_data', 'routing_brouter'])
    expect(dependentsOf('osm_data', ['osm_data', 'routing_brouter'], 'build')).toEqual(['routing_brouter'])
    expect(dependentsOf('osm_data', ['osm_data', 'routing_brouter'], 'download')).toEqual([])
  })

  it('lists the offline map last and needs nothing for it', () => {
    expect(withRequirements(['offline_map', 'osm_data'])).toEqual(['osm_data', 'offline_map'])
    expect(dependentsOf('osm_data', ['osm_data', 'offline_map'])).toEqual([])
    expect(GEO_FEATURES.at(-1)).toBe('offline_map')
    expect(GEO_FEATURE_CAPABILITY.offline_map).toBe('offline_map')
  })

  it('names the selected features that require one', () => {
    const selected = withRequirements(['routing_badrouter'])
    expect(dependentsOf('osm_data', selected)).toEqual(['routing_badrouter', 'coverage'])
    expect(dependentsOf('coverage', selected)).toEqual(['routing_badrouter'])
    expect(dependentsOf('routing_badrouter', selected)).toEqual([])
  })
})

describe('geodata requests', () => {
  beforeEach(() => {
    apiClient.mockReset()
    apiClient.mockResolvedValue(null)
  })

  it('reads the areas and treats null as an empty list', async () => {
    expect(await fetchGeoAreas()).toEqual([])
    expect(apiClient).toHaveBeenCalledWith('/admin/geodata/areas')
  })

  it('posts plan changes, actions, confirmed patches and deletes', async () => {
    await planGeodataChanges([{ op: 'refresh', id: 'region-a' }])
    expect(apiClient).toHaveBeenLastCalledWith('/admin/geodata/plan', {
      method: 'POST',
      body: { changes: [{ op: 'refresh', id: 'region-a' }] },
    })
    await requestGeoAreaAction('region-a', 'redownload', { ignore_disk_check: true })
    expect(apiClient).toHaveBeenLastCalledWith('/admin/geodata/areas/region-a/redownload', {
      method: 'POST',
      body: { ignore_disk_check: true },
    })
    await updateGeoArea('region-a', { features: ['elevation'] }, true)
    expect(apiClient).toHaveBeenLastCalledWith('/admin/geodata/areas/region-a?confirm=true', {
      method: 'PATCH',
      body: { features: ['elevation'] },
    })
    await deleteGeoArea('region-a')
    expect(apiClient).toHaveBeenLastCalledWith('/admin/geodata/areas/region-a?confirm=true', { method: 'DELETE' })
  })

  it('reads the error code of a rejected call', () => {
    expect(geodataApiErrorCode(new ApiError(422, '{}', { error: 'requirement_missing' }))).toBe('requirement_missing')
    expect(geodataApiErrorCode(new Error('x'))).toBeNull()
  })

  it('reads the parameters of a refused call from details, else params', () => {
    const fromDetails = new ApiError(422, '{}', { error: 'desired', details: { cell: '47_11' } })
    expect(geodataApiErrorCode(fromDetails)).toBe('desired')
    expect(geodataApiErrorDetails(fromDetails)).toEqual({ cell: '47_11' })
    const fromParams = new ApiError(422, '{}', { code: 'invalid_cell', params: { cell: '../x' } })
    expect(geodataApiErrorCode(fromParams)).toBe('invalid_cell')
    expect(geodataApiErrorDetails(fromParams)).toEqual({ cell: '../x' })
    expect(geodataApiErrorDetails(new ApiError(422, '{}', { error: 'x' }))).toBeNull()
  })
})

describe('offline map requests', () => {
  beforeEach(() => {
    apiClient.mockReset()
  })

  it('sizes the move with a dry run before starting it', async () => {
    apiClient.mockResolvedValue({ to_build: '20261207', cells: 11, bytes: 3_221_225_472 })
    expect(await estimateOfflineUpdate()).toEqual({ to_build: '20261207', cells: 11, bytes: 3_221_225_472 })
    expect(apiClient).toHaveBeenLastCalledWith('/admin/geodata/offline/update', {
      method: 'POST',
      body: { dry_run: true },
    })
    apiClient.mockResolvedValue({ status: 'requested' })
    expect(await requestOfflineUpdate()).toEqual({ status: 'requested' })
    expect(apiClient).toHaveBeenLastCalledWith('/admin/geodata/offline/update', { method: 'POST', body: {} })
  })

  it('retries the failed cells', async () => {
    apiClient.mockResolvedValue({ status: 'queued_after_current' })
    expect(await retryOfflineCells()).toEqual({ status: 'queued_after_current' })
    expect(apiClient).toHaveBeenLastCalledWith('/admin/geodata/offline/retry', { method: 'POST', body: {} })
  })

  it('sends the detail level and the legacy confirmation with an area write', async () => {
    apiClient.mockResolvedValue(null)
    await updateGeoArea('region-a', { offline_detail: 14, confirm_legacy_replace: true })
    expect(apiClient).toHaveBeenLastCalledWith('/admin/geodata/areas/region-a', {
      method: 'PATCH',
      body: { offline_detail: 14, confirm_legacy_replace: true },
    })
  })
})

describe('geodata storage, cleanup and defaults', () => {
  beforeEach(() => {
    apiClient.mockReset()
  })

  it('reads unassigned groups, intermediate files and extracts of the storage body', async () => {
    apiClient.mockResolvedValue(storageWithCleanup())
    const storage = await fetchGeodataStorage()
    expect(apiClient).toHaveBeenCalledWith('/admin/geodata/storage')
    expect(storage.extracts).toEqual({ count: 1, bytes: 80 * 1024 ** 2 })
    expect(storage.unassigned?.[0]).toEqual({
      kind: 'routing_tile',
      groups: [
        expect.objectContaining({
          cells: ['46_10', '46_11', '47_10', '47_11'],
          adopted: true,
          bbox: { min_lon: 10, min_lat: 46, max_lon: 12, max_lat: 48 },
        }),
        expect.objectContaining({ adopted: false }),
      ],
    })
    expect(storage.intermediate?.map(i => [i.kind, i.deletable])).toEqual([
      ['source', true],
      ['filtered', true],
      ['part', false],
      ['dem_source', true],
    ])
  })

  it('requests a cleanup of cells with confirmation and returns the requested count', async () => {
    apiClient.mockResolvedValue({ requested: 4 })
    expect(await requestGeodataCleanup('routing_tile', ['47_10', '47_11'])).toEqual({ requested: 4 })
    expect(apiClient).toHaveBeenLastCalledWith('/admin/geodata/cleanup', {
      method: 'POST',
      body: { kind: 'routing_tile', cells: ['47_10', '47_11'], confirm: true },
    })
  })

  it('requests the cleanup of one intermediate kind with the confirmed count and size', async () => {
    apiClient.mockResolvedValue({ kind: 'dem_source', count: 618, bytes: 900 })
    expect(await requestGeodataIntermediateCleanup('dem_source', { count: 618, bytes: 900 })).toEqual({
      kind: 'dem_source',
      count: 618,
      bytes: 900,
    })
    expect(apiClient).toHaveBeenLastCalledWith('/admin/geodata/cleanup-intermediate', {
      method: 'POST',
      body: { kind: 'dem_source', confirm: true, count: 618, bytes: 900 },
    })
  })

  it('plans an area change, confirming a removal and dropping map data only', async () => {
    await planGeoAreaChange('region a', { date: '2099-07-15', remove_features: ['routing_brouter'] })
    expect(apiClient).toHaveBeenLastCalledWith('/admin/geodata/areas/region%20a/planned-changes', {
      method: 'POST',
      body: { date: '2099-07-15', remove_features: ['routing_brouter'] },
    })
    await planGeoAreaChange('region-a', { date: '2099-07-15', delete: true })
    expect(apiClient).toHaveBeenLastCalledWith('/admin/geodata/areas/region-a/planned-changes?confirm=true', {
      method: 'POST',
      body: { date: '2099-07-15', delete: true },
    })
    await planGeoAreaChange('region-a', { date: '2099-07-15', remove_features: ['osm_data', 'coverage'] })
    expect(apiClient).toHaveBeenLastCalledWith('/admin/geodata/areas/region-a/planned-changes?confirm=true', {
      method: 'POST',
      body: { date: '2099-07-15', remove_features: ['osm_data', 'coverage'] },
    })
    await planGeoAreaChange('region-a', { date: '2099-07-15', add_features: ['osm_data'], auto_update: true })
    expect(apiClient.mock.calls.at(-1)?.[0]).toBe('/admin/geodata/areas/region-a/planned-changes')
  })

  it('discards a planned change by its id', async () => {
    await discardGeoPlannedChange('0b9d2f1e-0000-4000-8000-000000000001')
    expect(apiClient).toHaveBeenLastCalledWith('/admin/geodata/planned-changes/0b9d2f1e-0000-4000-8000-000000000001', {
      method: 'DELETE',
    })
  })

  it('reads the suggestions and treats null as an empty list', async () => {
    expect(await fetchGeodataSuggestions()).toEqual([])
    expect(apiClient).toHaveBeenLastCalledWith('/admin/geodata/suggestions')
  })

  it('withdraws pending cleanup requests of cells and of an intermediate kind', async () => {
    apiClient.mockResolvedValue({ withdrawn: 2 })
    expect(await withdrawGeodataCleanup('routing_tile', ['47_10', '47_11'])).toEqual({ withdrawn: 2 })
    expect(apiClient).toHaveBeenLastCalledWith('/admin/geodata/cleanup', {
      method: 'DELETE',
      body: { kind: 'routing_tile', cells: ['47_10', '47_11'] },
    })
    apiClient.mockResolvedValue({ kind: 'source', withdrawn: true })
    expect(await withdrawGeodataIntermediateCleanup('source')).toEqual({ kind: 'source', withdrawn: true })
    expect(apiClient).toHaveBeenLastCalledWith('/admin/geodata/cleanup-intermediate', {
      method: 'DELETE',
      body: { kind: 'source' },
    })
  })

  it('reads the defaults with both settings and their offered values', async () => {
    apiClient.mockResolvedValue(defaultsWithPolicy())
    const d = await fetchGeodataDefaults()
    expect(apiClient).toHaveBeenCalledWith('/admin/geodata/defaults')
    expect(d.derived_rebuild).toBe('manual')
    expect(d.offered).toEqual({ derived_rebuild: ['manual', 'monthly'], brouter_mode: ['download'] })
  })

  it('saves only the given defaults fields and never sends offered', async () => {
    apiClient.mockResolvedValue(defaultsWithPolicy({ derived_rebuild: 'monthly' }))
    await putGeodataDefaults({ derived_rebuild: 'monthly' })
    expect(apiClient).toHaveBeenLastCalledWith('/admin/geodata/defaults', {
      method: 'PUT',
      body: { derived_rebuild: 'monthly' },
    })
    // A full GET body passed back: `offered` is dropped.
    const full = { ...defaultsWithPolicy(), features: ['elevation' as const] }
    await putGeodataDefaults(full)
    expect(apiClient).toHaveBeenLastCalledWith('/admin/geodata/defaults', {
      method: 'PUT',
      body: { features: ['elevation'], auto_update: true, derived_rebuild: 'manual', brouter_mode: 'download' },
    })
  })
})

describe('area requests', () => {
  beforeEach(() => {
    apiClient.mockReset()
    apiClient.mockResolvedValue(null)
  })

  it('reads the own requests with the switch and the limit', async () => {
    const limits = { enabled: true, max_pending: 5, max_per_day: 10, max_bbox_sq_deg: 25 }
    apiClient.mockResolvedValue({ ...limits, requests: null })
    expect(await fetchGeoAreaRequests()).toEqual({ ...limits, requests: [] })
    expect(apiClient).toHaveBeenCalledWith('/geodata/requests')
  })

  it('reads the regions a user can request and treats null as empty', async () => {
    expect(await fetchRequestableRegions()).toEqual([])
    expect(apiClient).toHaveBeenCalledWith('/geodata/catalog')
  })

  it('creates a catalogue request', async () => {
    await createGeoAreaRequest({ kind: 'catalog', region_id: 'luxembourg', features: ['osm_data'] })
    expect(apiClient).toHaveBeenLastCalledWith('/geodata/requests', {
      method: 'POST',
      body: { kind: 'catalog', region_id: 'luxembourg', features: ['osm_data'] },
    })
  })

  it('creates a rectangle request and withdraws a request by id', async () => {
    const bbox = { min_lon: 6, min_lat: 49.6, max_lon: 6.2, max_lat: 49.8 }
    await createGeoAreaRequest({ kind: 'bbox', bbox, features: ['osm_data'], note: 'hello' })
    expect(apiClient).toHaveBeenLastCalledWith('/geodata/requests', {
      method: 'POST',
      body: { kind: 'bbox', bbox, features: ['osm_data'], note: 'hello' },
    })
    await withdrawGeoAreaRequest('a/b')
    expect(apiClient).toHaveBeenLastCalledWith('/geodata/requests/a%2Fb', { method: 'DELETE' })
  })

  it('lists a page of the admin requests, optionally by status and after a cursor', async () => {
    expect(await fetchAdminGeoAreaRequests()).toEqual({ requests: [], next_cursor: null })
    expect(apiClient).toHaveBeenLastCalledWith('/admin/geodata/requests?limit=50')
    apiClient.mockResolvedValue({ requests: null, next_cursor: 'c1' })
    expect(await fetchAdminGeoAreaRequests('pending')).toEqual({ requests: [], next_cursor: 'c1' })
    expect(apiClient).toHaveBeenLastCalledWith('/admin/geodata/requests?limit=50&status=pending')
    await fetchAdminGeoAreaRequests(undefined, 'a/b')
    expect(apiClient).toHaveBeenLastCalledWith('/admin/geodata/requests?limit=50&cursor=a%2Fb')
  })

  it('links an area and declines with an optional note', async () => {
    await approveGeoAreaRequest('r1', 'region-a')
    expect(apiClient).toHaveBeenLastCalledWith('/admin/geodata/requests/r1/approve', {
      method: 'POST',
      body: { area_id: 'region-a' },
    })
    await approveGeoAreaRequest('r1', 'region-a', 'ok')
    expect(apiClient).toHaveBeenLastCalledWith('/admin/geodata/requests/r1/approve', {
      method: 'POST',
      body: { area_id: 'region-a', note: 'ok' },
    })
    await declineGeoAreaRequest('r1')
    expect(apiClient).toHaveBeenLastCalledWith('/admin/geodata/requests/r1/decline', { method: 'POST', body: {} })
    await declineGeoAreaRequest('r1', 'too big')
    expect(apiClient).toHaveBeenLastCalledWith('/admin/geodata/requests/r1/decline', {
      method: 'POST',
      body: { note: 'too big' },
    })
  })
})
