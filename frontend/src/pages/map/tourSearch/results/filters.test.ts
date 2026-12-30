import { expect, it } from 'vitest'
import { defaultMapFilters } from '@/lib/mapFilterState'
import { buildHeatmapTileUrl, heatmapFilterParams } from '@/lib/mapHeatmap'
import { getAllSportKeys } from '@/lib/sportOptions'

it('uses exactly the data predicates of the line tiles, independent of presentation and account', () => {
  const filters = {
    ...defaultMapFilters,
    sportTypes: new Set(['running:', 'cycling:road']),
    dateFrom: '2025-01-01',
    countryCodes: ['NL', 'BE'],
    isElectric: false,
    isCommute: true,
    tagFilters: [{ id: 'one', name: 'one', color: '#ffffff', state: 'exclude' as const }],
    gearFilters: [{ id: 'two', name: 'two', type: 'bike' as const, state: 'include' as const }],
  }
  const params = heatmapFilterParams(filters, 300)
  expect(Object.fromEntries(params)).toEqual({
    sport_type: 'cycling:road,running:',
    date_from: '2025-01-01',
    country_codes: 'BE,NL',
    teleport_threshold_m: '300',
    is_electric: 'false',
    is_commute: 'true',
    exclude_tags: 'one',
    include_gear: 'two',
  })
  const tile = new URL(buildHeatmapTileUrl('account', 300, { ...filters, opacity: 0, heatmapColor: '#000000' }, 42))
  tile.searchParams.delete('user_id')
  tile.searchParams.delete('_v')
  expect(tile.searchParams.toString()).toBe(params.toString())
})

it('distinguishes no sports from all and applies only a tighter jump threshold', () => {
  const params = (sports: string[], gap: number) =>
    Object.fromEntries(heatmapFilterParams({ ...defaultMapFilters, sportTypes: new Set(sports) }, gap))
  expect(params([], 0)).toEqual({ sport_type: '' })
  expect(params(getAllSportKeys(), 2000)).toEqual({})
  expect(params(['running'], 3000)).toEqual({ sport_type: 'running' })
})

it('normalizes duplicate tag and gear ids without letting inclusion erase exclusion', () => {
  const filter = { id: 'value', name: 'value', type: 'bike', color: '#ffffff', state: 'include' as const }
  const both = [filter, filter, { ...filter, state: 'exclude' as const }]
  const params = heatmapFilterParams({ ...defaultMapFilters, tagFilters: both, gearFilters: both })
  expect(Object.fromEntries(params)).toEqual({
    include_tags: 'value',
    exclude_tags: 'value',
    include_gear: 'value',
    exclude_gear: 'value',
  })
})
