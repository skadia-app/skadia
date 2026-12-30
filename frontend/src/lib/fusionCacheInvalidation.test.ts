import { QueryClient } from '@tanstack/react-query'
import { describe, expect, it } from 'vitest'
import { invalidateAfterFusion } from './fusionCacheInvalidation'

function staleKeys(change: (qc: QueryClient) => void, cached: [readonly unknown[], unknown][]) {
  const qc = new QueryClient()
  for (const [key, data] of cached) qc.setQueryData(key, data)
  change(qc)
  return cached.map(([key]) => key).filter(key => qc.getQueryState(key)?.isInvalidated)
}

describe('invalidateAfterFusion', () => {
  it('reaches lists and statistics', () => {
    const keys = [
      ['activities', 1],
      ['activities-infinite', 'x'],
      ['calendar-activities', 'x'],
      ['fusion-queue'],
      ['recording-groups'],
      ['analytics', 'pmc-extended', 'x'],
      ['calendar-pmc', 'x', 'y'],
      ['lifetime-stats', 'x'],
      ['power-curve', 'x'],
      ['summit-collection', 'x'],
      ['tags'],
      ['gear', 'active'],
    ]
    const cached = [...keys, ['settings']].map((key): [unknown[], unknown] => [key, {}])
    expect(staleKeys(qc => invalidateAfterFusion(qc, {}), cached)).toEqual(keys)
  })

  it('reaches the details of all members of the group and of the activity that joined', () => {
    const cached: [unknown[], unknown][] = [
      [['recording-group', 'g'], {}],
      [['recording-group-members', 'g'], []],
      [['activity', 'a'], { recording_group_id: 'g' }],
      [['activity', 'b'], { recording_group_id: 'g' }],
      [['activity', 'joined'], { recording_group_id: null }],
    ]
    const unrelated: [unknown[], unknown][] = [
      [['activity', 'other'], { recording_group_id: 'h' }],
      [['activity', 'ungrouped'], {}],
      [['activity-streams', 'a'], {}],
      [['activity-streams', 'joined'], {}],
    ]
    expect(
      staleKeys(
        qc => invalidateAfterFusion(qc, { recordingGroupId: 'g', regroupedIds: ['joined'] }),
        [...cached, ...unrelated],
      ),
    ).toEqual(cached.map(([key]) => key))
  })

  it('reads the photos of the named activities again, or of all when the sources are unknown', () => {
    const cached: [unknown[], unknown][] = [
      [['activity-photos', 'a'], []],
      [['activity-photos', 'source'], []],
    ]
    expect(staleKeys(qc => invalidateAfterFusion(qc, { activityIds: ['a'] }), cached)).toEqual([cached[0][0]])
    expect(staleKeys(qc => invalidateAfterFusion(qc, { regroupedIds: ['a'] }), cached)).toEqual([])
    expect(staleKeys(qc => invalidateAfterFusion(qc, { regroupedIds: 'all' }), cached)).toEqual(cached.map(([k]) => k))
  })

  it('reads equipment and its usage again', () => {
    const client = new QueryClient()
    const keys = [
      ['gear', 'g1'],
      ['gear-list'],
      ['gear-detail', 'g1'],
      ['gear-costs', 'g1'],
      ['chain-rotation', 'g1'],
      ['maintenance-alerts'],
      ['workshop', 'account', 'inventory'],
    ]
    for (const key of [...keys, ['settings']]) client.setQueryData(key, {})
    invalidateAfterFusion(client, { activityIds: ['a1'] })
    for (const key of keys) expect(client.getQueryState(key)?.isInvalidated, key[0]).toBe(true)
    expect(client.getQueryState(['settings'])?.isInvalidated).toBe(false)
  })
})
