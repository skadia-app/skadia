import type { MapLayer } from '@/api/mapLayers'
import { presetToRange, yearOf } from '@/lib/accountDay'
import { isCalendarDay } from '@/lib/dateUtils'
import { defaultMapFilters, type MapFilterState, type ViewMode } from '@/lib/mapFilterState'
import type { Map as MapLibreMap } from '@/lib/maplibre'

export function cameraOf(map: MapLibreMap) {
  const { lng, lat } = map.getCenter()
  return {
    center: [lng, lat] as [number, number],
    zoom: map.getZoom(),
    bearing: map.getBearing(),
    pitch: map.getPitch(),
    roll: map.getRoll(),
  }
}
export type Camera = ReturnType<typeof cameraOf>
export type Side = 'left' | 'right'
export type Selection = {
  filters: MapFilterState
  mode: Exclude<ViewMode, 'terra_incognita'>
  year?: string
  custom?: boolean
}

export function initialComparison(
  layer: string,
  layers: Pick<MapLayer, 'key' | 'is_system'>[],
  mode: ViewMode,
  filters: MapFilterState,
  today: string,
) {
  const satellite = layers.find(l => l.is_system && l.key === 'satellite')
  const period = (year: number): Selection => ({
    year: String(year),
    mode: mode === 'tracks' ? 'tracks' : 'heatmap',
    filters,
  })
  const year = yearOf(today)
  const shared: Selection = { mode: mode === 'terra_incognita' ? 'off' : mode, filters }
  return {
    maps: { left: layer, right: satellite && satellite.key !== layer ? satellite.key : '', shared },
    periods: { base: layer, left: period(year - 1), right: period(year) },
  }
}

export function effectiveFilters({ filters, year, custom }: Selection): MapFilterState | null {
  if (year !== undefined && !custom) {
    const day = year + '-01-01'
    if (year.startsWith('0') || !isCalendarDay(day)) return null
    const range = presetToRange('thisYear', day)
    return { ...filters, dateFrom: range.from, dateTo: range.to }
  }
  const { dateFrom: from, dateTo: to } = filters
  if (
    (custom && (!from || !to)) ||
    (from && !isCalendarDay(from)) ||
    (to && !isCalendarDay(to)) ||
    (from && to && from > to)
  )
    return null
  return filters
}

export function resetSelection(value: Selection): Selection {
  const { opacity, heatmapColor, colorConfig, showLocationTags, dateFrom, dateTo } = value.filters
  return {
    ...value,
    filters: {
      ...defaultMapFilters,
      opacity,
      heatmapColor,
      colorConfig,
      showLocationTags,
      ...(value.year !== undefined ? { dateFrom, dateTo } : {}),
    },
  }
}
