import { beforeEach, describe, expect, it, vi } from 'vitest'

const { apiClientMock } = vi.hoisted(() => ({
  apiClientMock: vi.fn(),
}))

vi.mock('@/api/client', () => ({
  apiClient: apiClientMock,
}))

import { fetchSummitActivities } from '@/api/summits'

describe('fetchSummitActivities', () => {
  beforeEach(() => {
    apiClientMock.mockReset()
    apiClientMock.mockResolvedValue([])
  })

  it('identifies the summit by OSM type and id', async () => {
    await fetchSummitActivities('W', 42, 'Synthetic Summit')
    expect(apiClientMock).toHaveBeenCalledWith('/summits/42/activities?osm_type=W')
  })

  it('asks for the unknown type for summits whose OSM type is unknown', async () => {
    await fetchSummitActivities(null, 42, 'Synthetic Summit')
    expect(apiClientMock).toHaveBeenCalledWith('/summits/42/activities?osm_type=unknown')
  })

  it('falls back to the name without an OSM id', async () => {
    await fetchSummitActivities(null, null, 'Synthetic Summit')
    expect(apiClientMock).toHaveBeenCalledWith('/summits/by-name/activities?name=Synthetic+Summit')
  })
})
