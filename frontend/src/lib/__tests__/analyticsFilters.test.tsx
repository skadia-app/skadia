import { act, renderHook } from '@testing-library/react'
import type { ReactNode } from 'react'
import { MemoryRouter, useLocation, useNavigate, useNavigationType } from 'react-router-dom'
import { afterEach, describe, expect, it } from 'vitest'
import { getPresets, useAnalyticsFilters, type AnalyticsFilterState } from '../analyticsFilters'

function renderFilters(search = '') {
  return renderHook(
    () => ({
      ...useAnalyticsFilters(),
      location: useLocation(),
      navigate: useNavigate(),
      navigationType: useNavigationType(),
    }),
    {
      wrapper: ({ children }: { children: ReactNode }) => (
        <MemoryRouter initialEntries={['/before', `/analytics${search ? `?${search}` : ''}`]} initialIndex={1}>
          {children}
        </MemoryRouter>
      ),
    },
  )
}

describe('analytics filter URL contract', () => {
  afterEach(() => localStorage.clear())

  it('decodes absent fields into independent neutral values without adding API parameters', () => {
    const first = renderFilters()
    const second = renderFilters('tab=overview&tab=custom')
    expect(first.result.current.filters).toEqual({
      from: '',
      to: '',
      sportTypes: [],
      tags: [],
      weather: '',
      tempMin: '',
      tempMax: '',
      timeOfDay: [],
      intensity: [],
      distMin: '',
      distMax: '',
      elevMin: '',
      elevMax: '',
      gearId: '',
      isCommute: '',
      isRace: '',
      paceMin: '',
      paceMax: '',
      countries: [],
      seasons: [],
      weekdays: [],
      hrMin: '',
      hrMax: '',
      powerMin: '',
      powerMax: '',
      includeTags: [],
      excludeTags: [],
      includeGear: [],
      excludeGear: [],
      isElectric: null,
      isIndoor: null,
      isVirtual: null,
    })
    expect(second.result.current.filters).toEqual(first.result.current.filters)
    expect(first.result.current.filters.sportTypes).not.toBe(second.result.current.filters.sportTypes)
    expect(first.result.current.toQueryString()).toBe('')
    expect(second.result.current.toQueryString()).toBe('')
    expect(second.result.current.location.search).toBe('?tab=overview&tab=custom')
  })

  it('encodes every alias in stable API/cache-key order without coercing opaque string values', () => {
    const { result } = renderFilters(
      'is_virtual=true&is_indoor=false&is_electric=true&exclude_gear=g2&include_gear=g1&exclude_tags=t2&include_tags=t1' +
        '&power_max=3e2&power_min=002&hr_max=170&hr_min=050&weekday=6,0&season=winter,summer&country=ZZ,AA' +
        '&pace_max=06.0&pace_min=00.50&is_race=false&is_commute=false&gear_id=001&elev_max=1e3&elev_min=-02' +
        '&dist_max=1e2&dist_min=00.50&intensity=hard,easy&time_of_day=night,morning&temp_max=+09&temp_min=-03' +
        '&weather=clear&tags=a.b,,+a+,a.b&sport_type=cycling.mtb,walking&to=2026-02-02&from=2026-01-01',
    )
    expect(result.current.filters).toEqual({
      from: '2026-01-01',
      to: '2026-02-02',
      sportTypes: ['cycling.mtb', 'walking'],
      tags: ['a.b', ' a ', 'a.b'],
      weather: 'clear',
      tempMin: '-03',
      tempMax: ' 09',
      timeOfDay: ['night', 'morning'],
      intensity: ['hard', 'easy'],
      distMin: '00.50',
      distMax: '1e2',
      elevMin: '-02',
      elevMax: '1e3',
      gearId: '001',
      isCommute: 'false',
      isRace: 'false',
      paceMin: '00.50',
      paceMax: '06.0',
      countries: ['ZZ', 'AA'],
      seasons: ['winter', 'summer'],
      weekdays: [6, 0],
      hrMin: '050',
      hrMax: '170',
      powerMin: '002',
      powerMax: '3e2',
      includeTags: ['t1'],
      excludeTags: ['t2'],
      includeGear: ['g1'],
      excludeGear: ['g2'],
      isElectric: true,
      isIndoor: false,
      isVirtual: true,
    })
    expect(result.current.toQueryString()).toBe(
      'from=2026-01-01&to=2026-02-02&sport_type=cycling.mtb%2Cwalking&tags=a.b%2C+a+%2Ca.b&weather=clear' +
        '&temp_min=-03&temp_max=+09&time_of_day=night%2Cmorning&intensity=hard%2Ceasy&dist_min=00.50&dist_max=1e2' +
        '&elev_min=-02&elev_max=1e3&gear_id=001&is_commute=false&is_race=false&pace_min=00.50&pace_max=06.0' +
        '&country=ZZ%2CAA&season=winter%2Csummer&weekday=6%2C0&hr_min=050&hr_max=170&power_min=002&power_max=3e2' +
        '&include_tags=t1&exclude_tags=t2&include_gear=g1&exclude_gear=g2&is_electric=true&is_indoor=false&is_virtual=true',
    )
  })

  it('reads the first repeated filter while leaving the browser query and unknown values intact', () => {
    const query = 'tab=x&sport_type=z,,a,z&sport_type=b&weekday=6,,x,1&is_indoor=&is_indoor=true&is_commute=false'
    const { result } = renderFilters(query)
    expect(result.current.filters.sportTypes).toEqual(['z', 'a', 'z'])
    expect(result.current.filters.weekdays).toEqual([6, 0, 1])
    expect(result.current.filters.isIndoor).toBe(false)
    expect(result.current.toQueryString()).toBe(
      'sport_type=z%2Ca%2Cz&is_commute=false&weekday=6%2C0%2C1&is_indoor=false',
    )
    expect(result.current.location.search).toBe(`?${query}`)
  })

  it.each([
    ['', []],
    ['weekday=', [0]],
    ['weekday=3,,x,3,7,-1,1.5,Infinity,0x10', [3, 0, 3, 7, -1, 1.5, Infinity, 16]],
  ])('keeps the existing Number conversion for %s', (query, expected) => {
    const { result } = renderFilters(query)
    expect(result.current.filters.weekdays).toEqual(expected)
  })

  it('patches in update order, retaining unrelated repeated parameters and explicit false', () => {
    const { result } = renderFilters('z=1&is_indoor=x&sport_type=b,,a&weekday=,x,7&z=2&is_commute=false')
    expect(result.current.toQueryString()).toBe('sport_type=b%2Ca&is_commute=false&weekday=0%2C7&is_indoor=false')
    act(() => result.current.setFilters({ isIndoor: null, tags: [' a ', 'b', ' a '], from: 'start', isVirtual: false }))
    expect(result.current.location.search).toBe(
      '?z=1&sport_type=b%2C%2Ca&weekday=%2Cx%2C7&z=2&is_commute=false&tags=+a+%2Cb%2C+a+&from=start&is_virtual=false',
    )
    expect(result.current.toQueryString()).toBe(
      'from=start&sport_type=b%2Ca&tags=+a+%2Cb%2C+a+&is_commute=false&weekday=0%2C7&is_virtual=false',
    )
  })

  it('deletes every occurrence of touched neutral fields without touching other duplicates', () => {
    const { result } = renderFilters('tab=a&tags=a&tags=b&is_indoor=true&is_indoor=false&from=a&from=b&tab=c')
    act(() => result.current.setFilters({ tags: [], isIndoor: null, from: '' }))
    expect(result.current.location.search).toBe('?tab=a&tab=c')
    expect(result.current.toQueryString()).toBe('')
  })

  it('replaces browser history rather than adding an entry for each filter edit', async () => {
    const { result } = renderFilters('tab=overview')
    act(() => result.current.setFilters({ isElectric: false }))
    expect(result.current.navigationType).toBe('REPLACE')
    act(() => result.current.setFilters({ isElectric: true }))
    expect(result.current.location.search).toBe('?tab=overview&is_electric=true')
    await act(() => result.current.navigate(-1))
    expect(result.current.location.pathname).toBe('/before')
  })

  it('preserves unvalidated preset patch semantics while emitting only decoded known API filters', () => {
    localStorage.setItem(
      'skadia-analytics-presets',
      JSON.stringify([
        {
          name: 'legacy',
          filters: {
            extension: { mode: 'custom' },
            distMin: 12,
            weather: true,
            isIndoor: 'invalid',
            tags: [0, false, 'x'],
          },
        },
      ]),
    )
    const { result } = renderFilters('tab=a&tab=b')
    act(() => result.current.setFilters(getPresets()[0].filters))
    expect(result.current.location.search).toBe(
      '?tab=a&tab=b&extension=%5Bobject+Object%5D&dist_min=12&weather=true&is_indoor=invalid&tags=0%2Cfalse%2Cx',
    )
    expect(result.current.toQueryString()).toBe('tags=0%2Cfalse%2Cx&weather=true&dist_min=12&is_indoor=false')
  })

  it('keeps array handling ahead of tri-state handling for malformed runtime patches', () => {
    const { result } = renderFilters('is_electric=true&is_indoor=true&is_virtual=true&weather=clear&extra=keep')
    const updates = {
      isElectric: [],
      isIndoor: 0,
      isVirtual: false,
      weather: false,
      extra: '',
    } as unknown as Partial<AnalyticsFilterState>
    act(() => result.current.setFilters(updates))
    expect(result.current.location.search).toBe('?is_indoor=0&is_virtual=false')
    expect(result.current.toQueryString()).toBe('is_indoor=false&is_virtual=false')
    act(() => result.current.setFilters({ isIndoor: undefined, isVirtual: null }))
    expect(result.current.location.search).toBe('')
  })
})
