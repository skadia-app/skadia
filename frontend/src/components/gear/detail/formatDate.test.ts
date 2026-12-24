import { afterEach, describe, expect, it, vi } from 'vitest'
import { formatDateLong, formatDateShort, serviceDayZone } from './formatDate'

afterEach(() => vi.unstubAllEnvs())

describe('formatDateLong', () => {
  it('writes the day without a leading zero', () => {
    expect(formatDateLong('2026-03-02', 'de')).toBe('2. März 2026')
    expect(formatDateLong('2026-03-02', 'en')).toBe('March 2, 2026')
  })
})

describe('formatDateShort', () => {
  it('shows a point in time in the zone of the browser', () => {
    vi.stubEnv('TZ', 'America/Los_Angeles')
    expect(formatDateShort('2026-03-02T05:00:00Z', 'de')).toBe('01.03.26')
  })
})

describe('the day of a service', () => {
  const day = (performedAt: string, accountZone?: string) =>
    formatDateShort(performedAt, 'de', serviceDayZone(performedAt, accountZone))

  it.each(['America/Los_Angeles', 'Europe/Berlin', 'Pacific/Auckland'])(
    'is the stored one without a time in %s',
    zone => {
      vi.stubEnv('TZ', 'America/Los_Angeles')
      expect(day('2026-03-02T00:00:00Z', zone)).toBe('02.03.26')
      // As the API writes it.
      expect(day('2026-03-02 00:00:00+00', zone)).toBe('02.03.26')
    },
  )

  it('is the one in the zone of the account for an entry with a time', () => {
    vi.stubEnv('TZ', 'UTC')
    expect(day('2026-03-02T05:00:00Z', 'America/Los_Angeles')).toBe('01.03.26')
    expect(day('2026-03-02T15:00:00Z', 'Pacific/Auckland')).toBe('03.03.26')
    // Midnight in Berlin
    expect(day('2026-03-01T23:00:00Z', 'Europe/Berlin')).toBe('02.03.26')
  })

  it('is the one of the browser as long as the zone of the account is not known', () => {
    vi.stubEnv('TZ', 'America/Los_Angeles')
    expect(day('2026-03-02T05:00:00Z')).toBe('01.03.26')
  })
})
