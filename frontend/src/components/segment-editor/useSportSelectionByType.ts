import { useState } from 'react'
import type { SegType } from './constants'
import {
  sportSelectionForType,
  toggleSport,
  toggleSportCategory,
  type SegmentSportSelection,
} from './segmentSportSelection'

/**
 * The sports of a stored segment while its type can still change. Each type keeps what the user chose for it, so
 * looking at another type loses nothing. A type without a choice starts from the latest one, the stored type from the
 * stored sports.
 */
export function useSportSelectionByType(stored: SegmentSportSelection, storedType: SegType, type: SegType) {
  const [choices, setChoices] = useState<{
    byType: Partial<Record<SegType, SegmentSportSelection>>
    latest?: SegmentSportSelection
  }>({ byType: {} })

  const touched = type in choices.byType
  const latest = choices.latest === undefined ? stored : choices.latest
  const untouched = type === storedType ? stored : sportSelectionForType(latest, type)
  const selection = touched ? (choices.byType[type] ?? null) : untouched

  function choose(next: SegmentSportSelection) {
    setChoices(({ byType }) => ({ byType: { ...byType, [type]: next }, latest: next }))
  }

  // If a concurrent edit changes the type, keep compatible local sport choices.
  function rebase(nextType: SegType, next: SegmentSportSelection) {
    if (next === null) {
      setChoices({ byType: {} })
      return
    }
    if (!touched || type === nextType) return
    setChoices(({ byType }) => ({ byType: { ...byType, [nextType]: next }, latest: next }))
  }

  // Stored sports that the type does not accept are not shown, so an edit must not carry them along.
  const accepted = sportSelectionForType(selection, type)
  return {
    selection,
    touched,
    rebase,
    chooseAll: () => choose(null),
    toggleCategory: (key: string) => choose(toggleSportCategory(accepted, type, key)),
    toggleSport: (key: string) => choose(toggleSport(accepted, key)),
  }
}
