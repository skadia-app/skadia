import { isCalendarDay } from '@/lib/dateUtils'
import type { MapSportColorConfig } from '@/lib/mapSportColors'

export const VIEW_MODES = ['off', 'tracks', 'heatmap', 'terra_incognita'] as const
export type ViewMode = (typeof VIEW_MODES)[number]

export interface MapFilterState {
  sportTypes: Set<string> | null
  dateFrom: string
  dateTo: string
  opacity: number
  colorConfig: MapSportColorConfig
  showLocationTags: boolean
  heatmapColor: string
  tagFilters: import('@/components/TagFilterInput').TagFilter[]
  gearFilters: import('@/components/GearFilterInput').GearFilter[]
  countryCodes: string[]
  isElectric: boolean | null // null=neutral, true=only electric drive, false=exclude electric drive
  isCommute: boolean | null // null=neutral, true=only commute, false=exclude commute
}

export interface MapOverlayState {
  showAvalancheReports: boolean
  showTrailClosures: boolean
  showClimbingClosures: boolean
  showSummits: boolean
  summitsOnlyVisited: boolean
  showWaters: boolean
  showForests: boolean
  showVisitedPois: boolean
  showAmenities: boolean
  showSegmentsOverlay: boolean
}

export const defaultMapFilters: MapFilterState = {
  sportTypes: null,
  dateFrom: '',
  dateTo: '',
  opacity: 70,
  colorConfig: {
    mode: 'uniform',
    uniformColor: '#F97316',
  },
  showLocationTags: true,
  heatmapColor: '#F97316',
  tagFilters: [],
  gearFilters: [],
  countryCodes: [],
  isElectric: null,
  isCommute: null,
}

export function validMapDates({ dateFrom, dateTo }: MapFilterState) {
  return (
    (!dateFrom || isCalendarDay(dateFrom)) &&
    (!dateTo || isCalendarDay(dateTo)) &&
    (!dateFrom || !dateTo || dateFrom <= dateTo)
  )
}
