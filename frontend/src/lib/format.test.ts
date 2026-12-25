import { describe, expect, it } from 'vitest'
import { i18n } from '@/i18n/i18n'
import {
  dateFormat,
  dateFnsLocaleForLanguage,
  fmtBytes,
  fmtDate,
  fmtDateCompact,
  fmtDateTimeMedium,
  fmtDateTimeSeconds,
  fmtDay,
  fmtDuration,
  fmtDurationMin,
  fmtKnownBytes,
  fmtNumber,
  fmtPower,
  fmtTime,
  fmtTimeSeconds,
  formatList,
} from './format'

describe('format helpers locale defaults', () => {
  it('uses the active i18n language when no explicit locale is supplied', async () => {
    await i18n.changeLanguage('en')

    expect(fmtDateCompact('2026-05-31T12:00:00Z', 'UTC')).toBe('05/31/2026')
    expect(fmtPower(1234.6)).toBe('1,235 W')
  })

  it('joins names into a list in the active language', async () => {
    await i18n.changeLanguage('en')
    expect(formatList(['a', 'b', 'c'])).toBe('a, b, and c')

    // Only English is in the initial bundle; the list follows the language, not the catalog.
    await i18n.changeLanguage('de')
    expect(formatList(['a', 'b', 'c'])).toBe('a, b und c')
    expect(formatList(['a'])).toBe('a')
    expect(formatList([])).toBe('')
    await i18n.changeLanguage('en')
  })

  it('resolves date-fns locales from supported app languages', () => {
    expect(dateFnsLocaleForLanguage('en').code).toBe('en-US')
    expect(dateFnsLocaleForLanguage('de').code).toBe('de')
  })

  it('shows the year of a calendar day only when it is not the current one', () => {
    const year = new Date().getFullYear()
    expect(fmtDay(`${year}-03-01`, 'en')).toBe('Mar 1')
    expect(fmtDay(`${year - 1}-12-31`, 'en')).toBe(`Dec 31, ${year - 1}`)
  })

  it('names the days of a long total duration in the active language', async () => {
    const seconds = 252 * 3600 // 10.5 days
    const expected = { en: '10.5 days', de: '10,5 Tage', fr: '10,5 jours', it: '10,5 giorni', es: '10,5 días' }
    for (const [language, text] of Object.entries(expected)) {
      await i18n.changeLanguage(language)
      expect(fmtDuration(seconds, 'lifetime').replace(/\s/g, ' ')).toBe(text)
    }
    await i18n.changeLanguage('en')

    // Below ten days the total stays in hours.
    expect(fmtDuration(239 * 3600, 'lifetime')).toBe('239 h')
  })

  it('formats a duration as hours and minutes', () => {
    expect(fmtDurationMin(433, 'hours')).toBe('7:13 h')
    expect(fmtDurationMin(5, 'hours')).toBe('0:05 h')
  })

  it('writes file sizes with the decimal sign of the active language', async () => {
    await i18n.changeLanguage('de')
    expect(fmtBytes(1.7 * 1024 ** 3)).toBe('1,7 GB')
    expect(fmtBytes(380 * 1024 ** 2)).toBe('380 MB')
    expect(fmtBytes(512)).toBe('512 B')
    expect(fmtBytes(3000 * 1024 ** 4)).toBe('3.000 TB')

    await i18n.changeLanguage('en')
    expect(fmtBytes(1.7 * 1024 ** 3)).toBe('1.7 GB')
  })

  it('tells an unknown file size from a measured size of zero', () => {
    expect(fmtBytes(0)).toBe('—')
    expect(fmtBytes(null)).toBe('—')
    expect(fmtKnownBytes(0)).toBe('0 B')
    expect(fmtKnownBytes(2048)).toBe('2 KB')
  })

  it('formats numbers in the active language with an exact number of decimals', async () => {
    await i18n.changeLanguage('de')
    expect(fmtNumber(-1234.5, 2)).toBe('−1.234,50')
    await i18n.changeLanguage('en')
    expect(fmtNumber(1234.5, 2)).toBe('1,234.50')
    expect(fmtNumber(1234.5)).toBe('1,234.5')
  })

  it('shows a point in time in the given time zone and the active language', async () => {
    const at = '2026-01-10T23:05:09Z'
    await i18n.changeLanguage('de')
    expect(fmtTime(at, 'Asia/Tokyo')).toBe('08:05')
    expect(fmtTime(new Date(at), 'UTC+02:00')).toBe('01:05')
    expect(fmtTimeSeconds(at, 'UTC')).toBe('23:05:09')
    expect(fmtDateTimeSeconds(at, 'Asia/Tokyo')).toBe('11.1.2026, 08:05:09')
    expect(fmtDate(at, { month: 'long' }, 'UTC')).toBe('Januar')

    await i18n.changeLanguage('en')
    expect(fmtDateTimeMedium(at, 'Asia/Tokyo').replace(/\s/g, ' ')).toBe('Jan 11, 2026, 8:05 AM')
    expect(fmtDate('no date', { month: 'long' })).toBe('—')
  })
})

describe('unknown time zones', () => {
  const at = '2026-05-31T12:30:15Z'

  it.each(['Foo/Bar', 'UTC+2', '+5:30'])('shows the time of the browser for the zone %s', zone => {
    expect(fmtTimeSeconds(at, zone, 'de')).toBe(fmtTimeSeconds(at, undefined, 'de'))
    expect(fmtDate(at, { dateStyle: 'medium' }, zone, 'de')).toBe(fmtDate(at, { dateStyle: 'medium' }, null, 'de'))
  })

  it('still reads named zones and full offsets', () => {
    expect(fmtTime(at, 'Asia/Tokyo', 'de')).toBe('21:30')
    expect(fmtTime(at, 'UTC+05:30', 'de')).toBe('18:00')
  })

  it('leaves an unknown zone in the options to the caller', () => {
    expect(() => dateFormat({ timeZone: 'Foo/Bar' })).toThrow(RangeError)
  })
})
