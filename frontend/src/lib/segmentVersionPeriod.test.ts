import { describe, expect, it } from 'vitest'
import { i18n } from '@/i18n/i18n'
import {
  formatVersionEnd,
  formatVersionInstant,
  formatVersionListPeriod,
  formatVersionRange,
  isVersionDayStart,
  maxVersionStartDay,
  minNewVersionDay,
  sameDayVersionStartDays,
  versionEditDayLimits,
} from './segmentVersionPeriod'

describe('segmentVersionPeriod', () => {
  it('detects the first instant of a local day across normal days and DST transitions', () => {
    // Normal CET/CEST midnights in Berlin
    expect(isVersionDayStart(Date.parse('2026-10-15T00:00:00+02:00'), 'Europe/Berlin')).toBe(true)
    expect(isVersionDayStart(Date.parse('2026-12-01T00:00:00+01:00'), 'Europe/Berlin')).toBe(true)
    expect(isVersionDayStart(Date.parse('2026-12-01T00:01:00+01:00'), 'Europe/Berlin')).toBe(false)
    expect(isVersionDayStart(Date.parse('2026-12-01T00:00:00Z'), 'Europe/Berlin')).toBe(false)

    // Spring-forward midnight gap in Havana: 2026-03-08 jumps from 00:00 to 01:00 (-04:00)
    expect(isVersionDayStart(Date.parse('2026-03-08T05:00:00Z'), 'America/Havana')).toBe(true)
    expect(isVersionDayStart(Date.parse('2026-03-08T05:01:00Z'), 'America/Havana')).toBe(false)

    // Fall-back repeated midnight in Havana: 2026-11-01 has two 00:00s; only the first is day start
    expect(isVersionDayStart(Date.parse('2026-11-01T04:00:00Z'), 'America/Havana')).toBe(true)
    expect(isVersionDayStart(Date.parse('2026-11-01T05:00:00Z'), 'America/Havana')).toBe(false)

    // Zone west of UTC
    expect(isVersionDayStart(Date.parse('2026-10-15T04:00:00Z'), 'America/New_York')).toBe(true)
    expect(isVersionDayStart(Date.parse('2026-10-15T00:00:00Z'), 'America/New_York')).toBe(false)
  })

  it('omits clock time only for unique local day starts and shows it off midnight or on shared days', () => {
    const midnight = '2026-10-15T00:00:00+02:00'
    const afternoon = '2026-10-15T14:30:00+02:00'
    const opts = { timeZone: 'Europe/Berlin', locale: 'de-DE' }

    expect(formatVersionInstant(midnight, [midnight], opts)).toBe('15.10.2026')
    expect(formatVersionInstant(afternoon, [afternoon], opts)).toBe('15.10.2026, 14:30')

    // When two versions start on the same local day, both display clock time.
    expect(sameDayVersionStartDays([midnight, afternoon], 'Europe/Berlin')).toEqual(new Set(['2026-10-15']))
    expect(formatVersionInstant(midnight, [midnight, afternoon], opts)).toBe('15.10.2026, 00:00')
    expect(formatVersionInstant(afternoon, [midnight, afternoon], opts)).toBe('15.10.2026, 14:30')

    // Berlin midnight viewed in New York is 18:00 the previous day, so time is included.
    expect(formatVersionInstant(midnight, [midnight], { timeZone: 'America/New_York', locale: 'de-DE' })).toBe(
      '14.10.2026, 18:00',
    )
  })

  it('formats exclusive version ends as previous day at midnight and exact time otherwise', () => {
    const opts = { timeZone: 'Europe/Berlin', locale: 'de-DE' }
    expect(formatVersionEnd('2026-12-01T00:00:00+01:00', opts)).toBe('30.11.2026')
    expect(formatVersionEnd('2026-12-01T14:30:00+01:00', opts)).toBe('01.12.2026, 14:30')
  })

  it('formats validity ranges consistently for leaderboards and lists', async () => {
    await i18n.changeLanguage('de')
    const opts = { timeZone: 'Europe/Berlin', locale: 'de-DE' }
    const starts = ['2026-10-01T00:00:00+02:00', '2026-10-01T15:00:00+02:00', '2026-12-01T00:00:00+01:00']

    expect(formatVersionRange({ from: null, until: starts[0] }, starts, i18n.t, opts)).toBe('bis 30.09.2026')
    expect(formatVersionRange({ from: starts[0], until: starts[1] }, starts, i18n.t, opts)).toBe(
      '01.10.2026, 00:00 – 01.10.2026, 15:00',
    )
    expect(formatVersionRange({ from: starts[2], until: null }, starts, i18n.t, opts)).toBe('ab 01.12.2026')
  })

  it('computes the earliest allowed next day strictly after the current version start', () => {
    expect(minNewVersionDay(null, 'Europe/Berlin')).toBeUndefined()
    expect(minNewVersionDay(undefined, 'Europe/Berlin')).toBeUndefined()
    expect(minNewVersionDay('2026-10-15T00:00:00+02:00', 'Europe/Berlin')).toBe('2026-10-16')
    expect(minNewVersionDay('2026-10-15T23:59:59+02:00', 'Europe/Berlin')).toBe('2026-10-16')
    // 2026-10-15T20:00:00Z is already 2026-10-16 in Tokyo, so next day there is 2026-10-17
    expect(minNewVersionDay('2026-10-15T20:00:00Z', 'Asia/Tokyo')).toBe('2026-10-17')
  })

  it('computes the latest allowed start day strictly before a version end', () => {
    expect(maxVersionStartDay(null, 'Europe/Berlin')).toBeUndefined()
    // Midnight end: that day itself starts at the end instant, so the previous day is the latest allowed.
    expect(maxVersionStartDay('2026-12-01T00:00:00+01:00', 'Europe/Berlin')).toBe('2026-11-30')
    // Mid-day end: midnight of that day is still before the end instant.
    expect(maxVersionStartDay('2026-12-01T14:30:00+01:00', 'Europe/Berlin')).toBe('2026-12-01')

    const limits = versionEditDayLimits('2026-10-10T00:00:00+02:00', '2026-10-25T00:00:00+02:00', 'Europe/Berlin')
    expect(limits.minDay).toBe('2026-10-11')
    expect(limits.maxBeforeEnd).toBe('2026-10-24')
  })

  it('formats version list periods with from-beginning, until, since and range', async () => {
    await i18n.changeLanguage('de')
    const opts = { timeZone: 'Europe/Berlin', locale: 'de-DE' }
    const starts = ['2026-12-01T00:00:00+01:00']
    expect(formatVersionListPeriod({ from: null, until: null }, [], i18n.t, opts)).toBe('von Anfang an')
    expect(formatVersionListPeriod({ from: null, until: starts[0] }, starts, i18n.t, opts)).toBe('bis 30.11.2026')
    expect(formatVersionListPeriod({ from: starts[0], until: null }, starts, i18n.t, opts)).toBe('seit 01.12.2026')
  })
})
