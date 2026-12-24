import { expect, it } from 'vitest'
import { i18n } from '@/i18n/i18n'
import { fmtNumber } from '@/lib/format'
import { measurementLimit, measurementText } from './conditionText'

it('writes the unit of a reading and its limit as people do', async () => {
  await i18n.changeLanguage('de')
  const numbers = (value: number) => fmtNumber(value, {}, 'de')
  expect(measurementText(12.5, 'deg', numbers, i18n.t)).toBe('12,5 °')
  expect(measurementLimit({ limit: 80, unit: 'n_per_mm', direction: 'increasing' }, numbers, i18n.t)).toContain(
    '80 N/mm',
  )
})
