import { beforeEach, describe, expect, it } from 'vitest'
import { i18n } from '@/i18n/i18n'
import { ageBetween, formatAgeSince, formatPartAge, partAgeBasis, purchaseAge } from './partAge'
import { formatLocalDay } from './dates'

beforeEach(async () => {
  await i18n.changeLanguage('de')
})

describe('part age', () => {
  it('counts whole years, months and days between local dates', () => {
    expect(ageBetween('2026-03-01', '2027-06-15')).toEqual({ years: 1, months: 3, days: 14 })
    expect(ageBetween('2026-01-31', '2026-03-01')).toEqual({ years: 0, months: 1, days: 1 })
    expect(ageBetween('2025-12-20', '2026-01-05')).toEqual({ years: 0, months: 0, days: 16 })
    expect(ageBetween('2027-01-01', '2026-12-31')).toBeUndefined()
    expect(ageBetween('soon', '2026-12-31')).toBeUndefined()
  })

  it('reads today in the workshop zone and names years and months', () => {
    // Late evening in UTC is already the next day in Berlin.
    const now = new Date('2027-05-31T22:30:00Z')
    const age = { since: '2026-03-01', basis: 'purchase' }
    expect(formatPartAge(age, 'Europe/Berlin', i18n.t, now)).toBe('1 Jahr 3 Monate')
    expect(formatPartAge(age, 'UTC', i18n.t, now)).toBe('1 Jahr 2 Monate')
    expect(formatPartAge({ since: '2027-05-20', basis: 'firstMount' }, 'UTC', i18n.t, now)).toBe('11 Tage')
    expect(formatPartAge({ since: '2025-05-31', basis: 'purchase' }, 'UTC', i18n.t, now)).toBe('2 Jahre')
  })

  it('names the date the age counts from', () => {
    expect(partAgeBasis({ since: '2026-03-01', basis: 'purchase' }, 'de', i18n.t)).toBe('gekauft am 01.03.2026')
    expect(partAgeBasis({ since: '2026-03-01', basis: 'firstMount' }, 'de', i18n.t)).toBe(
      'erstmals montiert am 01.03.2026',
    )
  })

  it('words a past moment with the inflected units', () => {
    const now = new Date('2027-06-15T12:00:00Z')
    expect(formatAgeSince('2026-03-01', 'UTC', i18n.t, { ago: true, now })).toBe('vor 1 Jahr 3 Monaten')
    expect(formatAgeSince('2027-06-14', 'UTC', i18n.t, { ago: true, now })).toBe('vor 1 Tag')
    expect(formatAgeSince('2027-06-15', 'UTC', i18n.t, { ago: true, now })).toBe('heute')
    expect(formatAgeSince('2027-06-16', 'UTC', i18n.t, { ago: true, now })).toBeUndefined()
    expect(formatLocalDay('2026-03-01', 'de')).toBe('01.03.2026')
    expect(formatLocalDay('03/01/2026', 'de')).toBeUndefined()
  })

  it('says how long ago something was bought only when its age counts from the purchase', () => {
    const now = new Date('2027-06-15T12:00:00Z')
    expect(purchaseAge({ since: '2027-02-10', basis: 'purchase' }, 'UTC', i18n.t, now)).toBe('gekauft vor 4 Monaten')
    expect(purchaseAge({ since: '2027-02-10', basis: 'firstMount' }, 'UTC', i18n.t, now)).toBeUndefined()
    expect(purchaseAge(undefined, 'UTC', i18n.t, now)).toBeUndefined()
  })
})
