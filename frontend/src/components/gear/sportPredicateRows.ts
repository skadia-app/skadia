import type { GearDefaultModifiers, GearDefaultSportPredicate } from '@/api/types'
import { GearApplicableModifierKeys } from '@/lib/generatedGearApplicableModifiers'
import type { SportModifierKey } from '@/lib/sportModifiers'

export type ModifierChoice = 'any' | 'true' | 'false'
export interface GearPredicateRow {
  id: string
  sportKey: string
  modifiers: Partial<Record<SportModifierKey, ModifierChoice>>
}

export function sportTupleKey(sportType: string, subType?: string | null): string {
  return subType ? `${sportType}:${subType}` : sportType
}

export function splitSportTupleKey(key: string): { sportType: string; subType?: string } {
  const separator = key.indexOf(':')
  if (separator < 0) return { sportType: key }
  const sportType = key.slice(0, separator)
  const subType = key.slice(separator + 1)
  return subType ? { sportType, subType } : { sportType }
}

export function predicateRowFromPredicate(predicate: GearDefaultSportPredicate, id: string): GearPredicateRow {
  return {
    id,
    sportKey: sportTupleKey(predicate.sport_type, predicate.sub_type),
    modifiers: Object.fromEntries(
      GearApplicableModifierKeys.map(key => {
        const value = predicate.modifiers?.[key as keyof GearDefaultModifiers]
        return [key, value === true ? 'true' : value === false ? 'false' : 'any']
      }),
    ),
  }
}

export function predicateFromRow(row: GearPredicateRow): GearDefaultSportPredicate | null {
  const { sportType, subType } = splitSportTupleKey(row.sportKey)
  if (!sportType) return null
  const modifiers: GearDefaultModifiers = {}
  for (const key of GearApplicableModifierKeys) {
    const choice = row.modifiers[key]
    if (choice === 'true' || choice === 'false') modifiers[key as keyof GearDefaultModifiers] = choice === 'true'
  }
  return {
    sport_type: sportType,
    ...(subType ? { sub_type: subType } : {}),
    ...(Object.keys(modifiers).length ? { modifiers } : {}),
  }
}

/** Validate and serialize the same normalized predicates, without parsing each row twice. */
export function analyzePredicateRows(rows: GearPredicateRow[]) {
  const firstByKey = new Map<string, string>()
  const duplicates = new Set<string>()
  const predicates: GearDefaultSportPredicate[] = []
  for (const row of rows) {
    const predicate = predicateFromRow(row)
    if (!predicate) continue
    const key = [
      predicate.sport_type,
      predicate.sub_type ?? '',
      ...GearApplicableModifierKeys.map(key => {
        const value = predicate.modifiers?.[key as keyof GearDefaultModifiers]
        return value === undefined ? '' : `${key}=${value}`
      }),
    ].join(':')
    const first = firstByKey.get(key)
    if (first) {
      duplicates.add(first)
      duplicates.add(row.id)
    } else {
      firstByKey.set(key, row.id)
      predicates.push(predicate)
    }
  }
  return { predicates, duplicates }
}
