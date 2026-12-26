import { safeCssColor } from './cssColor'
import { categoryForSport, normalizeSportTuple, sportColor } from '@/lib/sportTaxonomy'

/** Sport-specific colors for charts/maps. Category-based sportColor() is NOT suitable here
 *  because it maps hiking+running to the same color (both "run" category). */
export const SPORT_COLORS: Record<string, string> = {
  cycling: '#f97316',
  running: '#22c55e',
  swimming: '#3b82f6',
  'swimming:open_water': '#06b6d4',
  hiking: '#84cc16',
  walking: '#eab308',
  'running:trail': '#10b981',
  'cycling:mountain': '#a3e635',
  'cycling:gravel_cycling': '#d97706',
  transition: '#a855f7',
  rock_climbing: '#ef4444',
  skiing: '#60a5fa',
  cross_country_skiing: '#93c5fd',
  paddling: '#0ea5e9',
  stand_up_paddleboarding: '#38bdf8',
  other: '#9ca3af',
}

export function sportChartColor(sport: string, subType?: string | null): string {
  const tuple = normalizeSportTuple(sport, subType)
  if (tuple.subType && SPORT_COLORS[`${tuple.sportType}:${tuple.subType}`]) {
    return SPORT_COLORS[`${tuple.sportType}:${tuple.subType}`]
  }
  return SPORT_COLORS[tuple.sportType] ?? categoryForSport(tuple.sportType).color ?? '#9ca3af'
}

export type SportColors = Record<string, string>

export function colorsForSports<T extends string | null>(sports: string[], color: T): Record<string, T> {
  return Object.fromEntries(sports.map(sport => [sport, color]))
}

/** Only account overrides are shared. Each view retains its original palette as a fallback. */
export function resolveSportColor(colors: SportColors, sport: string, fallback?: string): string {
  const { sportType } = normalizeSportTuple(sport)
  return safeCssColor(colors[sportType], fallback ?? sportColor(sport))
}
