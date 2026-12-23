import { describe, expect, it } from 'vitest'
import { i18n } from '@/i18n/i18n'
import { dateFnsLocaleForLanguage, fmtDateCompact, fmtDay, fmtDurationMin, fmtPower, formatList } from './format'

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

  it('formats a duration as hours and minutes', () => {
    expect(fmtDurationMin(433, 'hours')).toBe('7:13 h')
    expect(fmtDurationMin(5, 'hours')).toBe('0:05 h')
  })
})
