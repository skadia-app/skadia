import { allCounted } from '@/test/activityCounting'
import { COUNTING_AREAS } from '@/lib/ruleCatalog.generated'
import { QueryClient } from '@tanstack/react-query'
import { describe, expect, it } from 'vitest'
import {
  countingRefreshInvalidation,
  invalidateAfterCountingChange,
  invalidateAfterCountingEdit,
  invalidateAfterRecordExclusion,
} from './countingInvalidation'

describe('invalidateAfterCountingChange', () => {
  it('refreshes newly grouped legs and automatic members even if the cached activity was standalone', () => {
    const qc = new QueryClient()
    for (const id of ['one', 'two', 'other']) qc.setQueryData(['activity', id], { parent_id: null })
    invalidateAfterCountingChange(qc, ['one', 'two'])
    for (const id of ['one', 'two']) expect(qc.getQueryState(['activity', id])?.isInvalidated).toBe(true)
    expect(qc.getQueryState(['activity', 'other'])?.isInvalidated).toBe(false)
    countingRefreshInvalidation.now(qc)
    countingRefreshInvalidation.reset()
    expect(qc.getQueryState(['activity', 'other'])?.isInvalidated).toBe(true)
  })

  it('reaches everything that counts activities and nothing else', () => {
    const qc = new QueryClient()
    const counted = [
      ['activities', 1],
      ['calendar-pmc', 'x', 'y'],
      ['lifetime-stats', 'x'],
      ['personal-records'],
      ['power-curve', 'x'],
      ['running-form', 'x'],
      ['summit-collection', 'x'],
      ['summit-tile-version', 'u'],
      ['activity-segments', 'a'],
      ['activity-best-efforts', 'a'],
      ['segment', 's'],
      ['tags'],
      ['devices', 'recorder'],
      ['gear-list'],
      ['workshop', 'account'],
    ]
    const others = [['activity', 'a'], ['activity-streams', 'a'], ['settings'], ['me']]
    for (const key of [...counted, ...others]) qc.setQueryData(key, {})
    invalidateAfterCountingChange(qc)
    for (const key of counted) expect(qc.getQueryState(key)?.isInvalidated, key[0] as string).toBe(true)
    for (const key of others) expect(qc.getQueryState(key)?.isInvalidated, key[0]).toBe(false)
  })
})

describe('invalidateAfterCountingEdit', () => {
  const counted = { counting: allCounted, visibility: 'public' as const }

  it.each(COUNTING_AREAS)('refreshes for a changed %s switch, including inherited detail reads', area => {
    const qc = new QueryClient()
    qc.setQueryData(['calendar-pmc'], {})
    qc.setQueryData(['activity', 'leg'], { parent_id: 'parent' })
    qc.setQueryData(['activity', 'secondary'], { is_group_secondary: true })
    invalidateAfterCountingEdit(qc, counted, { ...counted, counting: { ...allCounted, [area]: false } })
    for (const key of [['calendar-pmc'], ['activity', 'leg'], ['activity', 'secondary']]) {
      expect(qc.getQueryState(key)?.isInvalidated).toBe(true)
    }
  })

  it('compares choices by value and also checks visibility', () => {
    const qc = new QueryClient()
    qc.setQueryData(['calendar-pmc'], {})
    invalidateAfterCountingEdit(qc, counted, { ...counted, counting: { ...allCounted } })
    expect(qc.getQueryState(['calendar-pmc'])?.isInvalidated).toBe(false)
    invalidateAfterCountingEdit(qc, counted, { ...counted, visibility: 'private' })
    expect(qc.getQueryState(['calendar-pmc'])?.isInvalidated).toBe(true)
  })
})

describe('invalidateAfterCountingEdit for the sport', () => {
  const before = {
    counting: allCounted,
    visibility: 'public' as const,
    sport_type: 'cycling',
    sub_type: 'mountain',
    is_electric: false,
  }
  const results = [['segment-leaderboard', 's'], ['segment-versions', 's'], ['segment-performances', 's'], ['segments']]
  function staleAfter(after: { sport_type?: string; sub_type?: string | null; is_electric?: boolean }) {
    const qc = new QueryClient()
    for (const key of [...results, ['calendar-pmc'], ['gear-list']]) qc.setQueryData(key, {})
    invalidateAfterCountingEdit(qc, before, { ...before, ...after })
    return [...results, ['calendar-pmc'], ['gear-list']].filter(key => qc.getQueryState(key)?.isInvalidated)
  }

  it.each([{ sport_type: 'running' }, { sub_type: 'road' }, { sub_type: null }, { is_electric: true }])(
    'refreshes the segment results and nothing else after %o',
    after => {
      expect(staleAfter(after)).toEqual(results)
    },
  )

  it('leaves them alone when the sport stays the same', () => {
    expect(staleAfter({})).toEqual([])
  })
})

describe('invalidateAfterRecordExclusion', () => {
  it.each(['__all__', 'dist_5km'])('updates the affected views for %s', category => {
    const qc = new QueryClient()
    const records = [
      ['personal-records', '2025'],
      ['pr-history', 'dist_5km'],
      ['best-effort-exclusions'],
      ['activity-best-efforts', 'other'],
    ]
    const allOnly = [['power-curve'], ['activity', 'a']]
    for (const key of [...records, ...allOnly]) qc.setQueryData(key, {})
    invalidateAfterRecordExclusion(qc, 'a', category)
    for (const key of records) expect(qc.getQueryState(key)?.isInvalidated).toBe(true)
    for (const key of allOnly) expect(qc.getQueryState(key)?.isInvalidated).toBe(category === '__all__')
  })
})
