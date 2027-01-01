import { afterEach, describe, expect, it } from 'vitest'
import { i18n } from '@/i18n/i18n'
import { relativeDay, todayLabel } from './relativeDay'

afterEach(() => i18n.changeLanguage('de'))

describe('relativeDay', () => {
  it.each([
    ['2026-06-15', 'heute'],
    ['2026-06-14', 'gestern'],
    ['2026-06-13', 'Sa'],
    ['2026-06-09', 'Di'],
    ['2026-06-08', '8. Juni'],
    ['2025-12-22', '22. Dez.'],
    ['2025-06-16', '16. Juni 2025'],
    // A track that begins further east, or a wrong clock.
    ['2026-06-16', '16. Juni'],
  ])('writes %s as %s', (day, text) => expect(relativeDay(day, '2026-06-15')).toBe(text))

  it('uses the weekday where the word for today is too long', async () => {
    expect(todayLabel('2026-06-15')).toBe('Heute')
    await i18n.changeLanguage('fr')
    expect(todayLabel('2026-06-15')).toBe('lun.')
  })
})
