import { ACCOUNT_WIDE_INVALIDATION_GAP_MS } from './invalidationThrottle'
import { QueryClient } from '@tanstack/react-query'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import type { ActiveJob } from '@/api/jobs'
import {
  invalidateAfterDerivedRecompute,
  invalidateAfterEditApply,
  invalidateAfterSplit,
  invalidateAfterValueDecision,
  invalidateAfterValueRun,
  invalidateForFinishedValueJob,
  invalidateValueCheck,
  resetAccountWideInvalidationThrottle,
  VALUE_CHECK_PREVIEW_PHASE,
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
        ['activity-value-check-open-parts'],
        ['activities'],
        ['activities-infinite'],
        ['calendar-activities'],
        ['activities-year'],
        ['dashboard-activities'],
        ['activities-this-week'],
        ['device-activities'],
        ['fusion-queue'],
        ['recording-group-members'],
        ['summit-activities'],
        ['tag-activities'],
        ['workout'],
        ['recording-group', 'g'],
        ['activity', 'm1'],
        ['activity', 'm2'],
        ['activity', 'p'],
        ['multisport-streams', 'p'],
        ['activity-children', 'p'],
      ]),
    )
  })

  it('after the editor applied or discarded edits: everything a decision touches and the track', () => {
    const { qc, keys } = setup()
    const ctx = { groupId: 'g', memberIds: ['a', 'm1'], parentId: 'p' }
    invalidateAfterEditApply(qc, 'a', ctx)
    const edit = keys()

    const ref = setup()
    invalidateAfterValueDecision(ref.qc, 'a', ctx)
    expect(edit).toEqual(sorted([...ref.keys().map(k => JSON.parse(k) as unknown[]), ['activity-track', 'a']]))
    // The value check of the trimmed window is refetched.
    expect(edit).toContain(JSON.stringify(['activity-value-check', 'a']))
    expect(edit).toContain(JSON.stringify(['activity-value-check-status', 'a']))
  })

  it('without context only the activity and the lists are touched', () => {
    const { qc, keys } = setup()
    invalidateAfterValueDecision(qc, 'a')
    expect(keys()).toHaveLength(24)
    // A part's decision changes the open parts of whatever it hides under.
    expect(keys()).toContain(JSON.stringify(['activity-value-check-open-parts']))
    expect(keys()).not.toContain(JSON.stringify(['recording-group', undefined]))
    expect(keys().some(k => k.includes('activity-children'))).toBe(false)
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
        ['rule-preview'],
        ['gear'],
        ['gear-detail'],
        ['gear-costs'],
        ['maintenance-alerts'],
        ['workshop'],
        ['lifetime-stats'],
        ['eddington'],
        ['distributions'],
        ['calendar-pmc'],
        ['pr-history'],
        ['segment-prs'],
        ['segment-prs-global-top'],
        ['segment-leaderboard'],
        ['segment-versions'],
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

// Readers of one activity (`[root, id, …]`): reached by prefix, so only the
// mounted ones refetch and the rest are marked stale.
const PER_ACTIVITY_READERS = [
  ['activity-streams'],
  ['activity-laps'],
  ['activity-splits'],
  ['activity-climbpro'],
  ['zone-distribution'],
  ['activity-track-summary'],
  ['geo-tags'],
  ['activity-geo-tags'],
  ['multisport-streams'],
  ['recording-group'],
  ['activity-best-efforts'],
  ['activity-segments'],
  ['activity-climbs'],
  ['activity-stops'],
  ['activity-intervals'],
  ['detected-laps'],
]

const ACCOUNT_WIDE = sorted([
  ...PER_ACTIVITY_READERS,
  ['activity'],
  ['activity-value-check'],
  ['activity-value-check-status'],
  ['activity-value-check-open-parts'],
  ['activity-children'],
  ['activities'],
  ['activities-infinite'],
  ['calendar-activities'],
  ['activities-year'],
  ['dashboard-activities'],
  ['activities-this-week'],
  ['device-activities'],
  ['fusion-queue'],
  ['recording-group-members'],
  ['summit-activities'],
  ['tag-activities'],
  ['workout'],
  ['analytics'],
  ['rule-preview'],
  ['gear'],
  ['gear-detail'],
  ['gear-costs'],
  ['maintenance-alerts'],
  ['workshop'],
  ['lifetime-stats'],
  ['eddington'],
  ['distributions'],
  ['calendar-pmc'],
  ['pr-history'],
  ['segment-prs'],
  ['segment-prs-global-top'],
  ['segment-leaderboard'],
  ['segment-versions'],
  ['yearly-overview'],
  ['sport-type-stats'],
  ['streaks'],
  ['personal-records'],
  ['segment-performances'],
])

function activeJob(overrides: Partial<ActiveJob>): ActiveJob {
  return {
    id: 'job-1',
    job_type: 'value_check',
    status: 'completed',
    progress_current: 1,
    progress_total: 1,
    started_at: '2026-01-01T00:00:00Z',
    ...overrides,
  }
}

describe('account-wide invalidation after value runs', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-01-01T12:00:00Z'))
    resetAccountWideInvalidationThrottle()
  })
  afterEach(() => {
    vi.useRealTimers()
  })

  it('invalidates every detail, value-check read, list and aggregate', () => {
    const { qc, keys } = setup()
    invalidateAfterValueRun(qc)
    expect(keys()).toEqual(ACCOUNT_WIDE)
  })

  it('marks cached per-activity readers of other activities stale and leaves the stored streams alone', () => {
    const qc = new QueryClient()
    const stored = ['activity-streams', 'other', 'stored']
    const effective = ['activity-streams', 'other']
    const laps = ['activity-laps', 'other']
    const track = ['activity-track', 'other']
    for (const key of [stored, effective, laps, track]) qc.setQueryData(key, [])
    const invalidated = (key: string[]) => qc.getQueryState(key)?.isInvalidated

    invalidateAfterValueRun(qc)

    expect(invalidated(effective)).toBe(true)
    expect(invalidated(laps)).toBe(true)
    // The editor's file values do not depend on the governed values; the
    // track is geometry that only a trim changes.
    expect(invalidated(stored)).toBe(false)
    expect(invalidated(track)).toBe(false)
  })

  it.each([
    ['value_check', 'completed'],
    ['value_check', 'cancelled'],
    ['value_check', 'failed'],
    ['value_bulk', 'completed'],
    ['value_bulk', 'cancelled'],
    ['value_bulk', 'failed'],
  ] as const)('a real %s that ended %s invalidates account-wide', (jobType, status) => {
    const { qc, keys } = setup()
    expect(invalidateForFinishedValueJob(qc, activeJob({ job_type: jobType, status }), [])).toBe(true)
    expect(keys()).toEqual(ACCOUNT_WIDE)
  })

  it('a dry run invalidates nothing, however it ended', () => {
    const { qc, keys } = setup()
    for (const status of ['completed', 'cancelled', 'failed'] as const) {
      invalidateForFinishedValueJob(qc, activeJob({ status, phase: VALUE_CHECK_PREVIEW_PHASE }), [])
    }
    expect(keys()).toEqual([])
  })

  it('stream_recompute: only without a running real value run, at most once per gap', () => {
    const { qc, keys } = setup()
    const done = activeJob({ id: 's1', job_type: 'stream_recompute' })
    const realRun = activeJob({ id: 'v1', status: 'running' })
    const dryRun = activeJob({ id: 'v2', status: 'running', phase: VALUE_CHECK_PREVIEW_PHASE })

    // A real run still going: its own end refreshes everything.
    invalidateForFinishedValueJob(qc, done, [done, realRun])
    expect(keys()).toEqual([])

    // A running dry run does not hold it back.
    invalidateForFinishedValueJob(qc, done, [done, dryRun])
    expect(keys()).toEqual(ACCOUNT_WIDE)

    // After the gap a completion invalidates at once.
    vi.advanceTimersByTime(ACCOUNT_WIDE_INVALIDATION_GAP_MS)
    invalidateForFinishedValueJob(qc, done, [done])
    expect(keys()).toHaveLength(ACCOUNT_WIDE.length * 2)
  })

  it('stream_recompute inside the gap: caught up once at the end of the gap', () => {
    const { qc, keys } = setup()
    const done = activeJob({ id: 's1', job_type: 'stream_recompute' })
    invalidateForFinishedValueJob(qc, done, [done])
    expect(keys()).toHaveLength(ACCOUNT_WIDE.length)

    // Two more completions inside the gap: nothing yet …
    vi.advanceTimersByTime(10_000)
    invalidateForFinishedValueJob(qc, done, [done])
    vi.advanceTimersByTime(5_000)
    invalidateForFinishedValueJob(qc, done, [done])
    expect(keys()).toHaveLength(ACCOUNT_WIDE.length)

    // … then one deferred invalidation exactly at the end of the gap.
    vi.advanceTimersByTime(ACCOUNT_WIDE_INVALIDATION_GAP_MS - 15_000 - 1)
    expect(keys()).toHaveLength(ACCOUNT_WIDE.length)
    vi.advanceTimersByTime(1)
    expect(keys()).toHaveLength(ACCOUNT_WIDE.length * 2)
    vi.advanceTimersByTime(ACCOUNT_WIDE_INVALIDATION_GAP_MS * 2)
    expect(keys()).toHaveLength(ACCOUNT_WIDE.length * 2)
  })

  it('a value run end inside the gap replaces the deferred invalidation', () => {
    const { qc, keys } = setup()
    const done = activeJob({ id: 's1', job_type: 'stream_recompute' })
    invalidateForFinishedValueJob(qc, done, [done])
    vi.advanceTimersByTime(1_000)
    invalidateForFinishedValueJob(qc, done, [done])
    invalidateAfterValueRun(qc)
    expect(keys()).toHaveLength(ACCOUNT_WIDE.length * 2)
    vi.advanceTimersByTime(ACCOUNT_WIDE_INVALIDATION_GAP_MS * 2)
    expect(keys()).toHaveLength(ACCOUNT_WIDE.length * 2)
  })

  it('a value run end also counts as the last account-wide invalidation', () => {
    const { qc, keys } = setup()
    invalidateAfterValueRun(qc)
    invalidateForFinishedValueJob(qc, activeJob({ job_type: 'stream_recompute' }), [])
    expect(keys()).toHaveLength(ACCOUNT_WIDE.length)
    vi.advanceTimersByTime(ACCOUNT_WIDE_INVALIDATION_GAP_MS)
    expect(keys()).toHaveLength(ACCOUNT_WIDE.length * 2)
  })

  it('leaves other job types to the caller', () => {
    const { qc, keys } = setup()
    expect(invalidateForFinishedValueJob(qc, activeJob({ job_type: 'activity_recompute' }), [])).toBe(false)
    expect(keys()).toEqual([])
  })
})
