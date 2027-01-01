import { describe, expect, it } from 'vitest'
import type { GarminConnection } from '@/api/garminConnection'
import { garminNewsAfter } from './useGarminConnection'

const MINUTE = 60_000
const at = (minutes: number) => new Date(Date.now() + minutes * MINUTE).toISOString()
const waiting: GarminConnection = {
  id: 'c1',
  key_expires_on: null,
  since: 'all',
  earlier_since: null,
  selection_confirmed: true,
  interval_minutes: 60,
  paused: false,
  throttled_until: null,
  connected_at: at(-90),
  next_fetch_at: at(30),
  fetched_at: at(-30),
  new_activities: 0,
  problem: null,
  key_needed: false,
  counts: null,
}

describe('garminNewsAfter', () => {
  it.each<[string, Partial<GarminConnection>, boolean, number | false]>([
    ['the next fetch is later', {}, false, MINUTE],
    ['a fetch runs', {}, true, 5_000],
    ['a fetch is due', { next_fetch_at: at(-1) }, false, 5_000],
    ['Garmin asked for a break', { next_fetch_at: at(-1), throttled_until: at(5) }, false, MINUTE],
    ['it fetches on request only', { next_fetch_at: null }, false, MINUTE],
    ['the selection is open', { selection_confirmed: false }, false, false],
    ['it is paused', { paused: true }, true, false],
    ['another key is needed', { key_needed: true }, false, false],
  ])('fits when %s', (_, change, running, want) => {
    expect(garminNewsAfter({ ...waiting, ...change }, running)).toBe(want)
  })

  it('does not ask without a connection', () => {
    expect(garminNewsAfter(null, false)).toBe(false)
    expect(garminNewsAfter(undefined, false)).toBe(false)
  })
})
