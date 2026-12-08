import { beforeEach, describe, expect, it, vi } from 'vitest'

const apiClient = vi.hoisted(() => vi.fn())

vi.mock('./client', async importOriginal => ({
  ...(await importOriginal<typeof import('./client')>()),
  apiClient,
}))

import { ApiError } from './client'
import {
  deleteGeoArea,
  dependentsOf,
  fetchGeoAreas,
  geodataApiErrorCode,
  planGeodataChanges,
  requestGeoAreaAction,
  updateGeoArea,
  withRequirements,
} from './geodata'

describe('geodata feature rules', () => {
  it('adds requirements in canonical order', () => {
    expect(withRequirements(['routing_badrouter'])).toEqual(['osm_data', 'elevation', 'routing_badrouter', 'coverage'])
    expect(withRequirements(['coverage'])).toEqual(['osm_data', 'coverage'])
    expect(withRequirements(['routing_brouter'])).toEqual(['routing_brouter'])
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
})
