import { describe, expect, it } from 'vitest'
import { segmentEligibleSelectionKeys } from '@/lib/segmentProjection'
import { getVisibleCategories } from '@/lib/sportCategoryHelpers'
import {
  removeSegmentSportSelectionKeys,
  sportSelectionForType,
  toggleSport,
  toggleSportCategory,
} from './segmentSportSelection'

describe('segment sport selection helpers', () => {
  it('keeps an explicit empty selection when the last selected sport is removed', () => {
    expect(removeSegmentSportSelectionKeys(['cycling'], ['cycling'])).toEqual([])
  })

  it('keeps null as all sports when no restricted selection exists', () => {
    expect(removeSegmentSportSelectionKeys(null, ['cycling'])).toBeNull()
  })

  it('drops what the type does not allow and keeps the subtypes of an allowed sport', () => {
    expect(sportSelectionForType(['swimming', 'cycling:mountain'], 'standard')).toEqual(['cycling:mountain'])
    expect(sportSelectionForType(['alpine_skiing', 'running'], 'wintersport')).toEqual(['alpine_skiing'])
    expect(sportSelectionForType(['cycling'], 'lift')).toEqual(['cycling'])
  })

  it('counts for all sports of the type when none of the chosen ones is left', () => {
    expect(sportSelectionForType(['cycling'], 'wintersport')).toBeNull()
    expect(sportSelectionForType(null, 'wintersport')).toBeNull()
    expect(sportSelectionForType([], 'wintersport')).toEqual([])
  })

  it.each(['standard', 'trail', 'lap', 'wintersport', 'wassersport'] as const)(
    'chooses only sports that a segment of type %s accepts',
    segType => {
      const accepted = segmentEligibleSelectionKeys(segType)
      for (const { key } of getVisibleCategories(segType)) {
        const chosen = toggleSportCategory([], segType, key)
        expect(chosen).not.toHaveLength(0)
        expect(accepted).toEqual(expect.arrayContaining(chosen ?? []))
        expect(toggleSportCategory(chosen, segType, key)).toEqual([])
      }
    },
  )

  it('takes the only category of winter segments as chosen when all sports count', () => {
    expect(toggleSportCategory(null, 'wintersport', 'winter')).toEqual([])
    expect(toggleSportCategory(null, 'standard', 'bike')).toEqual(['cycling'])
  })

  it('adds and removes a single sport', () => {
    expect(toggleSport(null, 'cycling')).toEqual(['cycling'])
    expect(toggleSport(['cycling'], 'running')).toEqual(['cycling', 'running'])
    expect(toggleSport(['cycling', 'running'], 'cycling')).toEqual(['running'])
  })
})
