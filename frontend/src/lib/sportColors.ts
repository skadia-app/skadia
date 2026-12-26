import { safeCssColor } from './cssColor'
import { normalizeSportTuple, sportColor } from '@/lib/sportTaxonomy'

export type SportColors = Record<string, string>

export function colorsForSports<T extends string | null>(sports: string[], color: T): Record<string, T> {
  return Object.fromEntries(sports.map(sport => [sport, color]))
}

/** Only unknown sports use the caller’s fallback. */
export function resolveSportColor(colors: SportColors, sport: string, fallback?: string): string {
  const { sportType } = normalizeSportTuple(sport)
  return safeCssColor(colors[sportType], sportColor(sportType, fallback))
}
