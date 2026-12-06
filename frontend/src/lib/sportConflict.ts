import type { ResolveSportConflictPayload } from '@/api/sportConflict'
import type { SupportedLanguage } from '@/i18n/languages'
import { isSelectableSportTuple, normalizeSportTuple, sportDetailLabel } from '@/lib/sportTaxonomy'
import { modifierLabel } from '@/lib/sportModifiers'

export type SportConflictSide = 'platform' | 'file'

/**
 * Complete sport tuple of one side of a sport conflict. Modifiers are the
 * effective values: set when the source reports them or when the taxonomy
 * defaults them for this tuple (e.g. a treadmill run is indoor).
 */
export interface SportConflictSourceTuple {
  sportType: string
  subType: string
  isElectric: boolean
  isIndoor: boolean
  isVirtual: boolean
}

/**
 * Conflict metadata fields shared by the activity payload (`sport_conflict`)
 * and sport-conflict import queue items (`metadata`). Modifier flags may be
 * absent when false.
 */
export interface SportConflictMetaFields {
  platform_sport?: string
  platform_sub_type?: string
  platform_is_electric?: boolean
  platform_is_indoor?: boolean
  platform_is_virtual?: boolean
  file_sport?: string
  file_sub_type?: string
  file_is_electric?: boolean
  file_is_indoor?: boolean
  file_is_virtual?: boolean
}

export type SportConflictSources = Record<SportConflictSide, SportConflictSourceTuple>

/** Reads one side's tuple, or null when that side has no sport type. */
export function sportConflictSourceTuple(
  meta: SportConflictMetaFields | null | undefined,
  side: SportConflictSide,
): SportConflictSourceTuple | null {
  const sportType = side === 'platform' ? meta?.platform_sport : meta?.file_sport
  if (!meta || !sportType) return null
  const subType = (side === 'platform' ? meta.platform_sub_type : meta.file_sub_type) ?? ''
  const reported =
    side === 'platform'
      ? {
          isElectric: meta.platform_is_electric,
          isIndoor: meta.platform_is_indoor,
          isVirtual: meta.platform_is_virtual,
        }
      : { isElectric: meta.file_is_electric, isIndoor: meta.file_is_indoor, isVirtual: meta.file_is_virtual }
  const defaults = normalizeSportTuple(sportType, subType).modifiers
  return {
    sportType,
    subType,
    isElectric: reported.isElectric === true || defaults.isElectric === true,
    isIndoor: reported.isIndoor === true || defaults.isIndoor === true,
    isVirtual: reported.isVirtual === true || defaults.isVirtual === true,
  }
}

/** Reads both source tuples, or null when either side has no sport type. */
export function sportConflictSources(meta: SportConflictMetaFields | null | undefined): SportConflictSources | null {
  const platform = sportConflictSourceTuple(meta, 'platform')
  const file = sportConflictSourceTuple(meta, 'file')
  return platform && file ? { platform, file } : null
}

/** Compares sport type, subtype and modifiers after taxonomy normalization. */
export function sportConflictTuplesEqual(a: SportConflictSourceTuple, b: SportConflictSourceTuple): boolean {
  const left = normalizeSportTuple(a.sportType, a.subType)
  const right = normalizeSportTuple(b.sportType, b.subType)
  return (
    left.sportType === right.sportType &&
    left.subType === right.subType &&
    a.isElectric === b.isElectric &&
    a.isIndoor === b.isIndoor &&
    a.isVirtual === b.isVirtual
  )
}

/** Whether the resolve endpoint accepts this source tuple as is. */
export function isSelectableSportConflictSource(tuple: SportConflictSourceTuple): boolean {
  return isSelectableSportTuple(tuple.sportType, tuple.subType)
}

/**
 * Builds the resolve payload that applies `chosen` as the activity's sport.
 * All modifiers are sent with their effective values, so the activity ends
 * up exactly as `sportConflictTupleLabel` describes the choice.
 */
export function sportConflictSourcePayload(chosen: SportConflictSourceTuple): ResolveSportConflictPayload {
  return {
    sport_type: chosen.sportType,
    sub_type: chosen.subType || undefined,
    is_electric: chosen.isElectric,
    is_indoor: chosen.isIndoor,
    is_virtual: chosen.isVirtual,
  }
}

/** Display label with subtype and active modifier labels joined by " · ". */
export function sportConflictTupleLabel(tuple: SportConflictSourceTuple, language?: SupportedLanguage): string {
  const modifiers = [
    tuple.isElectric ? modifierLabel('is_electric', language) : '',
    tuple.isIndoor ? modifierLabel('is_indoor', language) : '',
    tuple.isVirtual ? modifierLabel('is_virtual', language) : '',
  ].filter(Boolean)
  return [sportDetailLabel(tuple.sportType, tuple.subType || null, language), ...modifiers].join(' · ')
}
