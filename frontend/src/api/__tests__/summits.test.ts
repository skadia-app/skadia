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

  const summit = { osm_type: 'W', osm_id: 42, category: 'summit', name: 'Synthetic Summit' } as const

  it('identifies the summit by OSM type, id and category', async () => {
    await fetchSummitActivities(summit)
    expect(apiClientMock).toHaveBeenCalledWith('/summits/42/activities?category=summit&osm_type=W')
  })

  it('asks for the unknown type for summits whose OSM type is unknown', async () => {
    await fetchSummitActivities({ ...summit, osm_type: null })
    expect(apiClientMock).toHaveBeenCalledWith('/summits/42/activities?category=summit&osm_type=unknown')
  })

  it('falls back to the name without an OSM id', async () => {
    await fetchSummitActivities({ ...summit, osm_type: null, osm_id: null, category: 'pass' })
    expect(apiClientMock).toHaveBeenCalledWith('/summits/by-name/activities?category=pass&name=Synthetic+Summit')
  })

  it('asks for the visits of a year', async () => {
    await fetchSummitActivities(summit, 2026)
    expect(apiClientMock).toHaveBeenCalledWith('/summits/42/activities?category=summit&year=2026&osm_type=W')
  })
})
