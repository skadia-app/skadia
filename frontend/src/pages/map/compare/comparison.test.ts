import { expect, it } from 'vitest'
import { defaultMapFilters } from '@/lib/mapFilterState'
import { initialComparison, effectiveFilters, resetSelection } from './comparison'

const filters = { ...defaultMapFilters, dateFrom: '2023-02-01', dateTo: '2023-03-03', countryCodes: ['AA'], opacity: 0 }
const satellite = { is_system: true, key: 'satellite' }
it('only starts a second map for a different available satellite layer', () => {
  const open = (base: string, layers: (typeof satellite)[]) =>
    initialComparison(base, layers, 'tracks', filters, '2025-01-01')
  expect(open('satellite', [satellite]).maps.right).toBe('')
  expect(open('first', []).maps.right).toBe('')
  expect(open('first', [satellite]).maps.right).toBe('satellite')
  expect(open('first', [{ ...satellite, is_system: false }]).maps.right).toBe('')
})
it('uses whole calendar years and keeps custom dates when resetting activity filters', () => {
  const { maps, periods } = initialComparison('first', [], 'heatmap', filters, '2025-01-01')
  expect(effectiveFilters(maps.shared)).toEqual(filters)
  expect(effectiveFilters(periods.left)).toMatchObject({ dateFrom: '2024-01-01', dateTo: '2024-12-31' })
  const custom = {
    ...periods.left,
    custom: true,
    filters: { ...filters, dateFrom: '2024-02-29', dateTo: '2024-02-29' },
  }
  expect(effectiveFilters(resetSelection(custom))).toMatchObject({
    dateFrom: '2024-02-29',
    dateTo: '2024-02-29',
    opacity: 0,
    countryCodes: [],
  })
  expect(effectiveFilters(resetSelection(maps.shared))).toMatchObject({
    dateFrom: '',
    dateTo: '',
    opacity: 0,
    countryCodes: [],
  })
  for (const dateTo of ['', '2024-02-28', '2024-02-30'])
    expect(effectiveFilters({ ...custom, filters: { ...custom.filters, dateTo } })).toBeNull()
})
