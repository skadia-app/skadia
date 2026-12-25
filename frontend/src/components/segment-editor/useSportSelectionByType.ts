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
    latest: SegmentSportSelection
  }>({ byType: {}, latest: stored })

  const touched = type in choices.byType
  const untouched = type === storedType ? stored : sportSelectionForType(choices.latest, type)
  const selection = touched ? (choices.byType[type] ?? null) : untouched

  function choose(next: SegmentSportSelection) {
    setChoices(({ byType }) => ({ byType: { ...byType, [type]: next }, latest: next }))
  }

  // Stored sports that the type does not accept are not shown, so an edit must not carry them along.
  const accepted = sportSelectionForType(selection, type)
  return {
    selection,
    touched,
    chooseAll: () => choose(null),
    toggleCategory: (key: string) => choose(toggleSportCategory(accepted, type, key)),
    toggleSport: (key: string) => choose(toggleSport(accepted, key)),
  }
}
