import { QueryClient } from '@tanstack/react-query'
import { describe, expect, it, vi } from 'vitest'

import {
  invalidateAfterDerivedRecompute,
  invalidateAfterSplit,
  invalidateAfterValueDecision,
  invalidateValueCheck,
} from './valueCheckInvalidation'

function setup() {
  const qc = new QueryClient()
  const spy = vi.spyOn(qc, 'invalidateQueries')
  const keys = () => spy.mock.calls.map(c => JSON.stringify((c[0] as { queryKey: unknown[] }).queryKey)).sort()
  return { qc, keys }
}

const sorted = (keys: unknown[][]) => keys.map(k => JSON.stringify(k)).sort()

describe('value check invalidation', () => {
  it('invalidates the value check and status reads', () => {
    const { qc, keys } = setup()
    invalidateValueCheck(qc, 'a')
    expect(keys()).toEqual(
      sorted([
        ['activity-value-check', 'a'],
        ['activity-value-check-status', 'a'],
      ]),
    )
  })

  it('covers detail readers, lists, group members and the parent after a decision', () => {
    const { qc, keys } = setup()
    invalidateAfterValueDecision(qc, 'a', { groupId: 'g', memberIds: ['a', 'm1', 'm2'], parentId: 'p' })
    expect(keys()).toEqual(
      sorted([
        ['activity', 'a'],
        ['activity-streams', 'a'],
        ['activity-laps', 'a'],
        ['activity-splits', 'a'],
        ['activity-climbpro', 'a'],
        ['zone-distribution', 'a'],
        ['activity-track-summary', 'a'],
        ['geo-tags', 'a'],
        ['activity-geo-tags', 'a'],
        ['activity-value-check', 'a'],
        ['activity-value-check-status', 'a'],
        ['activities'],
        ['activities-infinite'],
        ['recording-group', 'g'],
        ['activity', 'm1'],
        ['activity', 'm2'],
        ['activity', 'p'],
        ['multisport-streams', 'p'],
      ]),
    )
  })

  it('without context only the activity and the lists are touched', () => {
    const { qc, keys } = setup()
    invalidateAfterValueDecision(qc, 'a')
    expect(keys()).toHaveLength(13)
    expect(keys()).not.toContain(JSON.stringify(['recording-group', undefined]))
  })

  it('covers the derived readers and cross-activity aggregates after the recompute', () => {
    const { qc, keys } = setup()
    invalidateAfterDerivedRecompute(qc, 'a')
    expect(keys()).toEqual(
      sorted([
        ['activity-best-efforts', 'a'],
        ['activity-segments', 'a'],
        ['activity-climbs', 'a'],
        ['activity-stops', 'a'],
        ['activity-intervals', 'a'],
        ['detected-laps', 'a'],
        ['analytics'],
        ['gear'],
        ['yearly-overview'],
        ['sport-type-stats'],
        ['streaks'],
        ['personal-records'],
        ['segment-performances'],
      ]),
    )
    for (const omitted of ['power-curve', 'activity-sensors', 'activity-photos']) {
      expect(keys().some(k => k.includes(omitted))).toBe(false)
    }
  })

  it('covers both parts, the tracks and the group after a split', () => {
    const { qc, keys } = setup()
    invalidateAfterSplit(qc, 'a', 'b', { groupId: 'g' })
    const k = keys()
    for (const id of ['a', 'b']) {
      expect(k).toContain(JSON.stringify(['activity', id]))
      expect(k).toContain(JSON.stringify(['activity-track', id]))
      expect(k).toContain(JSON.stringify(['activity-value-check', id]))
      expect(k).toContain(JSON.stringify(['activity-best-efforts', id]))
    }
    expect(k).toContain(JSON.stringify(['recording-group', 'g']))
    expect(k).toContain(JSON.stringify(['activities-infinite']))
  })
})
