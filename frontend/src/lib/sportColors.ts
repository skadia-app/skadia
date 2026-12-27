import { isHexColor, safeCssColor } from './cssColor'
import { getOptionKey, SPORT_KEY_SEPARATOR } from '@/lib/sportOptions'
import { getSportDef, normalizeSportTuple, sportColor } from '@/lib/sportTaxonomy'

/**
 * The account palette. A key names a sport (`cycling`), one of its subtypes
 * (`cycling:road`, the filter option key) or a category (`category:bike`).
 */
export type SportColors = Record<string, string>

/** A write to the palette: a color per key, or null to drop the key. */
export interface SportColorPatch {
  colors: Record<string, string | null>
  reset?: boolean
}

/** The fields of an activity or route that select its color. */
export interface SportRef {
  sport_type: string
  sub_type?: string | null
}

export function sportRefFromColorKey(key: string): SportRef {
  const [sport_type, sub_type] = key.split(SPORT_KEY_SEPARATOR)
  return { sport_type, sub_type }
}

export function applySportColorPatch(previous: SportColors, patch: SportColorPatch): SportColors {
  const next = patch.reset ? {} : { ...previous }
  for (const [key, color] of Object.entries(patch.colors)) {
    if (color === null) delete next[key]
    else next[key] = color
  }
  return next
}

export function categoryColorKey(category: string) {
  return `category:${category}`
}

/**
 * The write for a row that stands for several entries. A sport shown as a whole
 * takes the color and its shown subtype colors give way; `wholeSports` names
 * those listed only by their subtypes. Of a sport that is neither, only the
 * shown subtypes change, so that a filtered row does not recolor what it
 * hides. A category is saved instead of its sports, so that sports added later inherit
 * it. A null color resets the row.
 */
export function groupColorPatch(
  keys: string[],
  color: string | null,
  category?: string,
  wholeSports: string[] = [],
): SportColorPatch['colors'] {
  const entries = keys.map(key => ({ key, ...sportRefFromColorKey(key) }))
  const sports = new Set([
    ...wholeSports,
    ...entries.filter(entry => category || !entry.sub_type).map(entry => entry.sport_type),
  ])
  const colors: SportColorPatch['colors'] = {}
  for (const sport of sports) colors[sport] = category ? null : color
  for (const { key, sport_type, sub_type } of entries) {
    if (sub_type) colors[key] = sports.has(sport_type) ? null : color
  }
  if (category) colors[categoryColorKey(category)] = color
  return colors
}

export function resolveCategoryColor(colors: SportColors, category: string, fallback: string) {
  return safeCssColor(colors[categoryColorKey(category)], fallback)
}

/** A color chosen for the subtype wins over one for the sport, then the category and the taxonomy default. */
export function resolveSportColor(colors: SportColors, sport: SportRef, fallback?: string): string {
  const { sportType, subType } = normalizeSportTuple(sport.sport_type, sport.sub_type)
  const key = getOptionKey({ value: sportType, subType })
  if (isHexColor(colors[key])) return colors[key]
  if (isHexColor(colors[sportType])) return colors[sportType]
  const def = getSportDef(sportType)
  if (!def) return sportColor(sportType, fallback)
  return resolveCategoryColor(colors, def.categoryKey, sportColor(sportType, fallback))
}

/** The colors of an account without choices of its own. */
export function defaultSportColor(sport: SportRef): string {
  return resolveSportColor({}, sport)
}
