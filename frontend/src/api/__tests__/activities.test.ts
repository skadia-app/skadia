import { describe, expect, it, vi } from 'vitest'

const { apiClientMock } = vi.hoisted(() => ({
  apiClientMock: vi.fn(),
}))

vi.mock('@/api/client', () => ({
  apiClient: apiClientMock,
  apiDownload: vi.fn(),
  API_BASE: '/api/v1',
}))

vi.mock('@/lib/utils', () => ({
  triggerBlobDownload: vi.fn(),
}))

import { fetchActivities, fetchChildActivities, fetchRecomputeStatus, startRecomputeAll } from '@/api/activities'

describe('activities API filters', () => {
  it('preserves composite sport selection keys in sport_type', async () => {
    apiClientMock.mockResolvedValueOnce({ activities: [], total: 0 })

    await fetchActivities(undefined, 20, undefined, undefined, {
      sportTypes: ['cycling:mountain', 'running:trail'],
    })

    expect(apiClientMock).toHaveBeenCalledWith('/activities?limit=20&sport_type=cycling%3Amountain%2Crunning%3Atrail')
  })

  it('serializes commute modifier filters to the activities endpoint', async () => {
    apiClientMock.mockResolvedValueOnce({ activities: [], total: 0 })

    await fetchActivities(undefined, 20, undefined, undefined, {
      isCommute: false,
    })

    expect(apiClientMock).toHaveBeenCalledWith('/activities?limit=20&is_commute=false')
  })

  it('serializes pending lift review filters to the activities endpoint', async () => {
    apiClientMock.mockResolvedValueOnce({ activities: [], total: 0 })

    await fetchActivities(undefined, 20, undefined, undefined, {
      liftReview: 'pending',
    })

    expect(apiClientMock).toHaveBeenCalledWith('/activities?limit=20&lift_review=pending')
  })

  it('serializes open value review filters to the activities endpoint', async () => {
    apiClientMock.mockResolvedValueOnce({ activities: [], total: 0 })

    await fetchActivities(undefined, 20, undefined, undefined, {
      valueReview: 'open',
    })

    expect(apiClientMock).toHaveBeenCalledWith('/activities?limit=20&value_review=open')
  })

  it('serializes country codes to the activities endpoint', async () => {
    apiClientMock.mockResolvedValueOnce({ activities: [], total: 0 })

    await fetchActivities(undefined, 20, undefined, undefined, {
      countryCodes: ['CH', 'IT'],
    })

    expect(apiClientMock).toHaveBeenCalledWith('/activities?limit=20&country_codes=CH%2CIT')
  })
})

describe('activities recompute API', () => {
  it('starts a recompute through the user route with the filter and its boxes', async () => {
    apiClientMock.mockResolvedValueOnce({ status: 'requested', schedule_id: 's1' })

    const result = await startRecomputeAll({ sport_types: ['cycling'], scope: ['summits'], bbox: [[7, 46, 8, 47]] })

    expect(result).toEqual({ status: 'requested', schedule_id: 's1' })
    expect(apiClientMock).toHaveBeenLastCalledWith('/activities/recompute-all', {
      method: 'POST',
      body: { sport_types: ['cycling'], scope: ['summits'], bbox: [[7, 46, 8, 47]] },
    })
  })

  it('reads the recompute status, optionally of one start', async () => {
    apiClientMock.mockResolvedValueOnce({ status: 'idle' })
    await fetchRecomputeStatus()
    expect(apiClientMock).toHaveBeenLastCalledWith('/activities/recompute-status')

    apiClientMock.mockResolvedValueOnce({ status: 'waiting', schedule_id: 's1' })
    expect(await fetchRecomputeStatus('s1')).toEqual({ status: 'waiting', schedule_id: 's1' })
    expect(apiClientMock).toHaveBeenLastCalledWith('/activities/recompute-status?schedule_id=s1')
  })
})

describe('legs of a multisport activity', () => {
  it('returns the legs in the order of the response', async () => {
    apiClientMock.mockResolvedValueOnce({ children: [{ id: 'leg-1' }, { id: 'leg-2' }] })

    await expect(fetchChildActivities('act-1')).resolves.toEqual([{ id: 'leg-1' }, { id: 'leg-2' }])
    expect(apiClientMock).toHaveBeenCalledWith('/activities/act-1/children')
  })

  it('fails when the request fails, so that no empty list stands for the legs', async () => {
    const failure = new Error('API error 500')
    apiClientMock.mockRejectedValueOnce(failure)

    await expect(fetchChildActivities('act-1')).rejects.toBe(failure)
  })
})
