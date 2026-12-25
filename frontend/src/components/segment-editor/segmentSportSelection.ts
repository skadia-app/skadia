import { expandCategoryToSportTypes, isCategoryFullyActive, whitelistForSegmentType } from '@/lib/sportCategoryHelpers'
import type { SegType } from './constants'

/** Keys of the chosen sports; null counts for all sports of the segment type. */
export type SegmentSportSelection = string[] | null

export function removeSegmentSportSelectionKeys(
  current: SegmentSportSelection,
  keys: readonly string[],
): SegmentSportSelection {
  if (current === null) return null
  const remove = new Set(keys)
  return current.filter(key => !remove.has(key))
}

/**
 * Drops the sports that a segment type does not allow; an allowed sport includes its subtypes. If none is left, all
 * sports of the type count: a segment without any sport would have no times.
 */
export function sportSelectionForType(current: SegmentSportSelection, segType: SegType): SegmentSportSelection {
  const allowed = whitelistForSegmentType(segType)
  if (!allowed || current === null || current.length === 0) return current
  const kept = current.filter(key => allowed.includes(key) || allowed.includes(key.split(':')[0]))
  return kept.length > 0 ? kept : null
}

export function toggleSportCategory(
  current: SegmentSportSelection,
  segType: SegType,
  categoryKey: string,
): SegmentSportSelection {
  const allowed = whitelistForSegmentType(segType)
  const types = expandCategoryToSportTypes(categoryKey, allowed)
  const others = removeSegmentSportSelectionKeys(current, types) ?? []
  return isCategoryFullyActive(categoryKey, current, allowed) ? others : [...others, ...types]
}

export function toggleSport(current: SegmentSportSelection, key: string): SegmentSportSelection {
  if (current === null) return [key]
  return current.includes(key) ? removeSegmentSportSelectionKeys(current, [key]) : [...current, key]
}
