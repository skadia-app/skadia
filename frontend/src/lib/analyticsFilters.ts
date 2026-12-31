import { useSearchParams } from 'react-router-dom'
import { useMemo, useCallback } from 'react'

export interface AnalyticsFilterState {
  from: string
  to: string
  sportTypes: string[]
  tags: string[]
  weather: string
  tempMin: string
  tempMax: string
  timeOfDay: string[]
  intensity: string[]
  distMin: string
  distMax: string
  elevMin: string
  elevMax: string
  gearId: string
  isCommute: string
  isRace: string
  paceMin: string
  paceMax: string
  countries: string[]
  seasons: string[]
  weekdays: number[]
  hrMin: string
  hrMax: string
  powerMin: string
  powerMax: string
  // Tri-state tag filters
  includeTags: string[] // tag IDs to include (activity must have ALL)
  excludeTags: string[] // tag IDs to exclude (activity must have NONE)
  // Tri-state gear filters
  includeGear: string[] // gear IDs to include
  excludeGear: string[] // gear IDs to exclude
  // Tri-state e-bike filter
  isElectric: boolean | null // null=neutral, true=only, false=exclude
  isIndoor: boolean | null // null=neutral, true=only, false=exclude
  isVirtual: boolean | null // null=neutral, true=only, false=exclude
}

const PRESET_KEY = 'skadia-analytics-presets'

export interface FilterPreset {
  name: string
  filters: Partial<AnalyticsFilterState>
}

export function getPresets(): FilterPreset[] {
  try {
    return JSON.parse(localStorage.getItem(PRESET_KEY) || '[]')
  } catch {
    return []
  }
}

export function savePreset(preset: FilterPreset) {
  const presets = getPresets()
  presets.push(preset)
  localStorage.setItem(PRESET_KEY, JSON.stringify(presets))
}

export function deletePreset(name: string) {
  const presets = getPresets().filter(p => p.name !== name)
  localStorage.setItem(PRESET_KEY, JSON.stringify(presets))
}

export function activeFilterCount(filters: AnalyticsFilterState): number {
  let count = 0
  if (filters.from) count++
  if (filters.to) count++
  if (filters.sportTypes.length > 0) count++
  if (filters.gearId) count++
  if (filters.timeOfDay.length > 0) count++
  if (filters.intensity.length > 0) count++
  if (filters.isCommute) count++
  if (filters.isRace) count++
  if (filters.isElectric !== null) count++
  if (filters.isIndoor !== null) count++
  if (filters.isVirtual !== null) count++
  if (filters.distMin || filters.distMax) count++
  if (filters.elevMin || filters.elevMax) count++
  if (filters.hrMin || filters.hrMax) count++
  if (filters.powerMin || filters.powerMax) count++
  if (filters.paceMin || filters.paceMax) count++
  if (filters.countries.length > 0) count++
  if (filters.seasons.length > 0) count++
  if (filters.weekdays.length > 0) count++
  if (filters.tags.length > 0) count++
  if (filters.includeTags.length > 0) count++
  if (filters.excludeTags.length > 0) count++
  if (filters.includeGear.length > 0) count++
  if (filters.excludeGear.length > 0) count++
  return count
}

// Explicit camelCase to URL parameter mapping. Keep this non-regex-based.
const PARAM_MAP: Record<string, string> = {
  from: 'from',
  to: 'to',
  sportTypes: 'sport_type',
  tags: 'tags',
  weather: 'weather',
  tempMin: 'temp_min',
  tempMax: 'temp_max',
  timeOfDay: 'time_of_day',
  intensity: 'intensity',
  distMin: 'dist_min',
  distMax: 'dist_max',
  elevMin: 'elev_min',
  elevMax: 'elev_max',
  gearId: 'gear_id',
  isCommute: 'is_commute',
  isRace: 'is_race',
  paceMin: 'pace_min',
  paceMax: 'pace_max',
  countries: 'country',
  seasons: 'season',
  weekdays: 'weekday',
  hrMin: 'hr_min',
  hrMax: 'hr_max',
  powerMin: 'power_min',
  powerMax: 'power_max',
  includeTags: 'include_tags',
  excludeTags: 'exclude_tags',
  includeGear: 'include_gear',
  excludeGear: 'exclude_gear',
  isElectric: 'is_electric',
  isIndoor: 'is_indoor',
  isVirtual: 'is_virtual',
}

function readFilters(params: URLSearchParams): AnalyticsFilterState {
  const get = (key: keyof AnalyticsFilterState) => params.get(PARAM_MAP[key])
  const text = (key: keyof AnalyticsFilterState) => get(key) || ''
  const list = (key: keyof AnalyticsFilterState) => get(key)?.split(',').filter(Boolean) || []
  const triState = (key: keyof AnalyticsFilterState) => {
    const value = get(key)
    return value === null ? null : value === 'true'
  }

  // This order also defines API query strings used as cache keys.
  return {
    from: text('from'),
    to: text('to'),
    sportTypes: list('sportTypes'),
    tags: list('tags'),
    weather: text('weather'),
    tempMin: text('tempMin'),
    tempMax: text('tempMax'),
    timeOfDay: list('timeOfDay'),
    intensity: list('intensity'),
    distMin: text('distMin'),
    distMax: text('distMax'),
    elevMin: text('elevMin'),
    elevMax: text('elevMax'),
    gearId: text('gearId'),
    isCommute: text('isCommute'),
    isRace: text('isRace'),
    paceMin: text('paceMin'),
    paceMax: text('paceMax'),
    countries: list('countries'),
    seasons: list('seasons'),
    weekdays:
      get('weekdays')
        ?.split(',')
        .map(Number)
        .filter(n => !isNaN(n)) || [],
    hrMin: text('hrMin'),
    hrMax: text('hrMax'),
    powerMin: text('powerMin'),
    powerMax: text('powerMax'),
    includeTags: list('includeTags'),
    excludeTags: list('excludeTags'),
    includeGear: list('includeGear'),
    excludeGear: list('excludeGear'),
    isElectric: triState('isElectric'),
    isIndoor: triState('isIndoor'),
    isVirtual: triState('isVirtual'),
  }
}

function encodeFilterValue(key: string, value: unknown): string | null {
  if (Array.isArray(value)) return value.length > 0 ? value.join(',') : null
  if (key === 'isElectric' || key === 'isIndoor' || key === 'isVirtual') {
    return value === null || value === undefined ? null : String(value)
  }
  // Saved presets are not validated: retain their existing truthy scalar conversion.
  return value ? String(value) : null
}

export function useAnalyticsFilters() {
  const [searchParams, setSearchParams] = useSearchParams()
  const filters = useMemo(() => readFilters(searchParams), [searchParams])

  const setFilters = useCallback(
    (updates: Partial<AnalyticsFilterState>) => {
      setSearchParams(
        prev => {
          const next = new URLSearchParams(prev)
          for (const [key, value] of Object.entries(updates)) {
            const paramKey = PARAM_MAP[key] || key
            const encoded = encodeFilterValue(key, value)
            if (encoded === null) next.delete(paramKey)
            else next.set(paramKey, encoded)
          }
          return next
        },
        { replace: true },
      )
    },
    [setSearchParams],
  )

  const toQueryString = useCallback(() => {
    const params = new URLSearchParams()
    for (const [key, value] of Object.entries(filters)) {
      const paramKey = PARAM_MAP[key] || key
      const encoded = encodeFilterValue(key, value)
      if (encoded !== null) params.set(paramKey, encoded)
    }
    return params.toString()
  }, [filters])

  return { filters, setFilters, toQueryString }
}
