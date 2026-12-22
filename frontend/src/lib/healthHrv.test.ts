import { describe, expect, it } from 'vitest'
import type { HealthHRVEntry } from '@/api/health'
import { hrvEntryByDay, readHrvEntry, sevenDayAverages } from './healthHrv'

const hrvEntry = (over: Partial<HealthHRVEntry>): HealthHRVEntry => ({
  user_id: 'example',
  measured_at_utc: '2026-06-15T22:30:00Z',
  calendar_date: '2026-06-16',
  series_kind: 'snapshot',
  is_day_value: false,
  rmssd_ms: null,
  sdrr_ms: null,
  time_of_day: null,
  source_type: 'garmin',
  ...over,
})
const weekly = hrvEntry({ series_kind: 'weekly_avg', weekly_avg_ms: 55 })

describe('HRV entries', () => {
  it('uses the calendar day and the value that belongs to the kind', () => {
    expect(readHrvEntry(weekly)).toMatchObject({ day: '2026-06-16', value: 55 })
    expect(readHrvEntry(hrvEntry({ rmssd_ms: 48 }))).toMatchObject({ day: '2026-06-16', value: 48 })
    expect(readHrvEntry(hrvEntry({ sdrr_ms: 70 })).value).toBeNull()
  })

  it('prefers the value of the day over the weekly mean in any order', () => {
    const day = hrvEntry({ rmssd_ms: 48, is_day_value: true })
    const later = hrvEntry({ rmssd_ms: 70 })
    for (const entries of [
      [weekly, day, later],
      [later, day, weekly],
    ]) {
      expect(hrvEntryByDay(entries).get('2026-06-16')).toBe(day)
    }
    expect(hrvEntryByDay([later, weekly]).get('2026-06-16')).toBe(weekly)
  })

  it('averages calendar days, not the last seven values', () => {
    const values = new Map([
      ['2026-06-01', 10],
      ['2026-06-02', 20],
      ['2026-06-08', 60],
    ])
    expect(sevenDayAverages(['2026-06-01', '2026-06-02', '2026-06-08', '2026-06-20'], values)).toEqual([
      10,
      15,
      40,
      null,
    ])
  })
})
