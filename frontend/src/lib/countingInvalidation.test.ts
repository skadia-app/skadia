import { QueryClient } from '@tanstack/react-query'
import { describe, expect, it } from 'vitest'
import { invalidateAfterCountingChange, invalidateAfterCountingEdit } from './countingInvalidation'

describe('invalidateAfterCountingChange', () => {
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
  const counted = { exclude_from_stats: false, exclude_from_heatmap: false, visibility: 'public' as const }

  it.each([
    [{}, false],
    [{ exclude_from_stats: true }, true],
    [{ exclude_from_heatmap: true }, true],
    [{ visibility: 'private' as const }, true],
  ])('after %o', (change, refreshes) => {
    const qc = new QueryClient()
    qc.setQueryData(['calendar-pmc'], {})
    invalidateAfterCountingEdit(qc, counted, { ...counted, ...change })
    expect(qc.getQueryState(['calendar-pmc'])?.isInvalidated).toBe(refreshes)
  })
})
