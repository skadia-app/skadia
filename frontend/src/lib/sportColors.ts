import { isHexColor, safeCssColor } from './cssColor'
import { getSportDef, normalizeSportTuple, sportColor } from '@/lib/sportTaxonomy'

export type SportColors = Record<string, string>

export function colorsForSports<T extends string | null>(sports: string[], color: T): Record<string, T> {
  return Object.fromEntries(sports.map(sport => [sport, color]))
}

export function categoryColorKey(category: string) {
  return `category:${category}`
}

export function resolveCategoryColor(colors: SportColors, category: string, fallback: string) {
  return safeCssColor(colors[categoryColorKey(category)], fallback)
}

/** Explicit sport choices take precedence over the account category and taxonomy defaults. */
export function resolveSportColor(colors: SportColors, sport: string, fallback?: string): string {
  const { sportType } = normalizeSportTuple(sport)
  if (isHexColor(colors[sportType])) return colors[sportType]
  const def = getSportDef(sportType)
  if (!def) return sportColor(sportType, fallback)
  return resolveCategoryColor(colors, def.categoryKey, sportColor(sportType, fallback))
}
