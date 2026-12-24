import { fmtDuration, fmtNumber } from '@/lib/format'
import { localizeString, type LocalizedString } from '@/i18n/localizedString'
import type { SupportedLanguage } from '@/i18n/languages'
import {
  FEET_PER_METER,
  formatDistance as formatUnitDistance,
  formatDistanceCompact,
  formatElevation as formatUnitElevation,
  formatPower as formatUnitPower,
  formatSpeed as formatUnitSpeed,
  type UnitFormatOptions,
} from '@/lib/units'
import {
  GENERATED_RECORD_CATEGORIES,
  GENERATED_RECORD_CATEGORY_LABELS,
  GENERATED_RECORD_CATEGORY_ORDER,
  GENERATED_RECORD_GROUPS,
  GENERATED_RECORD_POWER_CATEGORY_ORDER,
} from '@/lib/generatedRecordProjections'

export const CATEGORY_LABELS: Record<string, string> = Object.fromEntries(
  Object.entries(GENERATED_RECORD_CATEGORY_LABELS).map(([key, label]) => [
    key,
    typeof label === 'string' ? label : label.de,
  ]),
)
const CATEGORY_LABEL_MAPS: Record<string, LocalizedString> = Object.fromEntries(
  Object.entries(GENERATED_RECORD_CATEGORY_LABELS).map(([key, label]) => [
    key,
    typeof label === 'string' ? { de: label } : label,
  ]),
)
export const CATEGORY_METADATA = GENERATED_RECORD_CATEGORIES
export const CATEGORY_KEYS: string[] = [...GENERATED_RECORD_CATEGORY_ORDER]
export const POWER_DURATIONS: string[] = [...GENERATED_RECORD_POWER_CATEGORY_ORDER]

const CATEGORY_KEYS_BY_RECORD_GROUP: Record<string, string[]> = Object.fromEntries(
  GENERATED_RECORD_GROUPS.map(group => [group.key, group.categories.map(category => category.key)]),
)

export function categoryLabel(category: string, language?: SupportedLanguage): string {
  return localizeString(CATEGORY_LABEL_MAPS[category], language) || category
}

export function categoryKeysForRecordGroup(recordGroup?: string): string[] {
  if (!recordGroup) return CATEGORY_KEYS
  return CATEGORY_KEYS_BY_RECORD_GROUP[recordGroup] ?? CATEGORY_KEYS
}

// ── Shared value formatter ─────────────────────────────────────────────────────

/**
 * Format a best effort value for display.
 * - dist_* / elev_* → fmtDuration(elapsed_time_s) — time taken to cover the distance/elevation
 * - power_* → rounded watts
 * - sup_longest_distance → distance (metres input)
 * - sup_most_elevation / sup_biggest_climb → elevation (metres input)
 * - sup_longest_duration → fmtDuration (seconds input)
 */
export function formatBestEffortValue(
  category: string,
  elapsed_time_s: number | null | undefined,
  value_numeric: number | null | undefined,
  unitOptions: UnitFormatOptions,
): string {
  if (category.startsWith('dist_') || category.startsWith('elev_')) {
    if (elapsed_time_s != null) return fmtDuration(elapsed_time_s)
    return '—'
  }
  if (category.startsWith('power_')) {
    if (value_numeric != null) return formatUnitPower(value_numeric, unitOptions)
    return '—'
  }
  if (category === 'sup_longest_distance') {
    if (value_numeric != null) return formatUnitDistance(value_numeric, unitOptions)
    return '—'
  }
  if (category === 'sup_most_elevation' || category === 'sup_biggest_climb') {
    if (value_numeric != null) return formatUnitElevation(value_numeric, unitOptions)
    return '—'
  }
  if (category === 'sup_longest_duration') {
    if (value_numeric != null) return fmtDuration(value_numeric)
    return '—'
  }
  // Fallback
  if (elapsed_time_s != null) return fmtDuration(elapsed_time_s)
  if (value_numeric != null) return fmtNumber(value_numeric, { maximumFractionDigits: 1 }, unitOptions.locale)
  return '—'
}

// Difference between two values of a category that has no fixed distance or
// height. Small distances keep meters instead of rounding to 0.0 km, and a
// difference that would round to zero shows the smallest unit as its limit.
export function formatBestEffortDifference(
  category: string,
  difference: number,
  unitOptions: UnitFormatOptions,
): string {
  const isLength = category.startsWith('sup_') && category !== 'sup_longest_duration'
  const smallest = isLength && unitOptions.units === 'imperial' ? 1 / FEET_PER_METER : 1
  if (difference > 0 && difference < smallest / 2) {
    return `< ${formatBestEffortDifference(category, smallest, unitOptions)}`
  }
  if (category === 'sup_longest_distance') return formatDistanceCompact(difference, unitOptions)
  if (category === 'sup_longest_duration') return fmtDuration(Math.round(difference), 'abbr')
  return formatBestEffortValue(category, null, difference, unitOptions)
}

// ── Distance lookup for speed calculation ─────────────────────────────────────

export const DIST_METERS: Record<string, number> = Object.fromEntries(
  CATEGORY_METADATA.filter(category => 'distanceM' in category).map(category => [category.key, category.distanceM]),
)

export interface BestEffortDisplay {
  primary: string
  secondary?: string
}

/**
 * Format a best effort for display with sport-aware formatting.
 * Cycling distance categories show the speed as primary, time as secondary.
 */
export function formatBestEffortDisplay(
  category: string,
  elapsed_time_s: number | null | undefined,
  value_numeric: number | null | undefined,
  sportGroup: string | undefined,
  unitOptions: UnitFormatOptions,
): BestEffortDisplay {
  // Cycling distance: show the speed as primary, time as secondary
  if (
    sportGroup?.startsWith('cycling') &&
    category.startsWith('dist_') &&
    elapsed_time_s != null &&
    elapsed_time_s > 0
  ) {
    const distM = DIST_METERS[category]
    if (distM) {
      return {
        primary: formatUnitSpeed(distM / elapsed_time_s, unitOptions),
        secondary: fmtDuration(elapsed_time_s),
      }
    }
  }

  // Default: use existing formatter
  return { primary: formatBestEffortValue(category, elapsed_time_s, value_numeric, unitOptions) }
}
