import { allCounted } from '@/test/activityCounting'
import { describe, expect, it } from 'vitest'
import {
  activityQuickEditDraftFromActivity,
  buildActivityQuickEditPatch,
  diffQuickEditTags,
  quickEditModifierSelected,
  quickEditPatchObserved,
  rebaseQuickEditDraft,
  quickEditSyncedModifierForTag,
  quickEditTagRemovalLabel,
  quickEditTagRemovalLocked,
  quickEditTagDraftAfterModifier,
  quickEditTagDraftAfterToggle,
  quickEditTagSuggestions,
} from '../quickEdit'
import type { ActivityQuickEditDraft, QuickEditTagCandidate } from '../quickEdit'
import type { Activity } from '@/api/types'

const baseActivity = {
  id: 'act-1',
  title: 'Old title',
  description: 'Old description',
  sport_type: 'running',
  sub_type: null,
  is_indoor: false,
  is_electric: false,
  is_virtual: true,
  counting: { ...allCounted, heatmap: false, totals: false },
  visibility: 'private',
  workout_rpe: null,
  workout_feel: null,
  tags: ['virtuell', 'Alt'],
} as Activity

function draft(overrides: Partial<ActivityQuickEditDraft> = {}): ActivityQuickEditDraft {
  const base: ActivityQuickEditDraft = {
    title: 'New title',
    description: '',
    sportType: 'cycling',
    subType: 'mountain',
    modifiers: {
      isIndoor: true,
      isElectric: true,
      isVirtual: false,
    },
    counting: { totals: true },
    visibility: 'public',
    hideMap: false,
    dataVisibility: {
      heart_rate: true,
      power: true,
    },
    workoutRpe: 7,
    workoutFeel: 4,
    tags: ['Indoor', 'E-Bike', 'Neu'],
  }
  return {
    ...base,
    ...overrides,
    modifiers: {
      ...base.modifiers,
      ...overrides.modifiers,
    },
  }
}

describe('activity quick edit helpers', () => {
  it('builds the activity patch without mixing tag arrays into modifier changes', () => {
    const patch = buildActivityQuickEditPatch(baseActivity, draft())

    expect(patch).toEqual({
      title: 'New title',
      clear_description: true,
      sport_type: 'cycling',
      sub_type: 'mountain',
      is_indoor: true,
      is_electric: true,
      is_virtual: false,
      counting: { totals: true },
      visibility: 'public',
      workout_rpe: 7,
      workout_feel: 4,
    })
    expect(patch).not.toHaveProperty('tags')
  })

  it('clears nullable quick-edit fields through explicit clear operations', () => {
    const patch = buildActivityQuickEditPatch(
      { ...baseActivity, title: 'Manual title', workout_rpe: 6, workout_feel: 2 },
      draft({ title: '', description: '', workoutRpe: null, workoutFeel: null }),
    )

    expect(patch).toMatchObject({
      clear_title: true,
      clear_description: true,
      clear_workout_rpe: true,
      clear_workout_feel: true,
    })
    expect(patch).not.toHaveProperty('title')
    expect(patch).not.toHaveProperty('description')
    expect(patch).not.toHaveProperty('workout_rpe')
    expect(patch).not.toHaveProperty('workout_feel')
  })

  it('shows the auto title without saving it back unchanged', () => {
    const activity = { ...baseActivity, title: null, title_auto: 'Auto title' }
    const initial = activityQuickEditDraftFromActivity(activity)

    expect(initial.title).toBe('Auto title')
    expect(buildActivityQuickEditPatch(activity, { ...initial })).not.toHaveProperty('title')
  })

  it('normalizes detailed privacy settings to supported sensitive fields', () => {
    const activityWithLegacyVisibility = {
      ...baseActivity,
      hide_map: false,
      data_visibility: {
        speed: false,
        heart_rate: true,
        power: true,
        cadence: false,
        temperature: false,
        altitude: false,
      } as unknown as Activity['data_visibility'],
    }
    const initial = activityQuickEditDraftFromActivity(activityWithLegacyVisibility)

    expect(buildActivityQuickEditPatch(activityWithLegacyVisibility, { ...initial })).not.toHaveProperty(
      'data_visibility',
    )

    const patch = buildActivityQuickEditPatch(activityWithLegacyVisibility, {
      ...initial,
      hideMap: true,
      dataVisibility: { ...initial.dataVisibility, power: false },
    })

    expect(patch).toMatchObject({
      hide_map: true,
    })
    expect(patch.data_visibility).toEqual({ heart_rate: true, power: false })
  })

  it('leaves automatic heatmap changes to the server and allows an explicit outdoor exclusion', () => {
    const initial = activityQuickEditDraftFromActivity(baseActivity)
    expect(buildActivityQuickEditPatch(baseActivity, initial)).toEqual({})
    const outdoor = quickEditTagDraftAfterModifier(initial, 'isVirtual', false)
    expect(buildActivityQuickEditPatch(baseActivity, outdoor)).toEqual({ is_virtual: false })
    expect(buildActivityQuickEditPatch(baseActivity, { ...outdoor, counting: { heatmap: false } })).toEqual({
      is_virtual: false,
      counting: { heatmap: false },
    })

    const real = { ...baseActivity, is_virtual: false, counting: allCounted }
    const marked = quickEditTagDraftAfterModifier(activityQuickEditDraftFromActivity(real), 'isVirtual', true)
    expect(buildActivityQuickEditPatch(real, marked)).toEqual({ is_virtual: true })
  })

  it('restores a heatmap change when virtual is switched on and off', () => {
    const excluded = { ...baseActivity, is_virtual: false }
    const pending = { ...activityQuickEditDraftFromActivity(excluded), counting: { heatmap: true } }
    const on = quickEditTagDraftAfterModifier(pending, 'isVirtual', true)
    expect(buildActivityQuickEditPatch(excluded, on)).toEqual({ is_virtual: true })
    const off = quickEditTagDraftAfterModifier(on, 'isVirtual', false)
    expect(buildActivityQuickEditPatch(excluded, off)).toEqual({ counting: { heatmap: true } })
  })

  it('does not resubmit locked, untouched or unchanged switches after a detail refresh', () => {
    const draft = activityQuickEditDraftFromActivity({ ...baseActivity, counting: undefined })
    const current = {
      ...baseActivity,
      counting: { ...allCounted, gear: false },
      counting_inherited: { load: ['parent'] },
    }
    draft.counting = { load: false, records: false, places: true }
    expect(buildActivityQuickEditPatch(current, draft)).toEqual({ counting: { records: false } })
  })

  it('merges detailed visibility and modifiers individually while keeping a sport selection together', () => {
    const original = activityQuickEditDraftFromActivity(baseActivity)
    const edited = {
      ...original,
      sportType: 'cycling',
      dataVisibility: { ...original.dataVisibility, power: false },
      modifiers: { ...original.modifiers, isIndoor: true },
    }
    const refreshed = {
      ...baseActivity,
      sub_type: 'trail',
      is_virtual: false,
      data_visibility: { heart_rate: false, power: true },
    }
    const pending = rebaseQuickEditDraft(original, edited, activityQuickEditDraftFromActivity(refreshed))
    expect(buildActivityQuickEditPatch(refreshed, pending)).toEqual({
      sport_type: 'cycling',
      sub_type: null,
      is_indoor: true,
      data_visibility: { heart_rate: false, power: false },
    })
  })

  it('only confirms requested values on read-back, independent of inherited exclusions', () => {
    const current = { ...baseActivity, counting_inherited: { gear: ['parent'] } }
    expect(quickEditPatchObserved({ counting: { gear: false } }, current)).toBe(false)
    expect(quickEditPatchObserved({ counting: { totals: false } }, current)).toBe(true)
    expect(quickEditPatchObserved({ clear_title: true }, current)).toBe(false)
    expect(quickEditPatchObserved({ clear_title: true }, { ...current, title: null })).toBe(true)
  })

  it('diffs only normal tag assignments so coupled modifier tags stay trigger-owned', () => {
    const diff = diffQuickEditTags(baseActivity.tags, draft().tags)

    expect(diff).toEqual({
      add: ['Neu'],
      remove: ['Alt'],
    })
  })

  it('keeps virtual locked while the draft flag is true and maps system tags to flags', () => {
    const nextIndoor = quickEditTagDraftAfterToggle(draft({ tags: [] }), 'Indoor', true)
    expect(quickEditModifierSelected(nextIndoor, 'is_indoor')).toBe(true)
    expect(nextIndoor.tags).toContain('Indoor')

    const stillVirtual = quickEditTagDraftAfterToggle(
      draft({ modifiers: { isVirtual: true }, tags: ['virtuell'] }),
      'virtuell',
      false,
    )
    expect(quickEditModifierSelected(stillVirtual, 'is_virtual')).toBe(true)
    expect(stillVirtual.tags).toContain('virtuell')

    const noElectric = quickEditTagDraftAfterToggle(
      draft({ modifiers: { isElectric: true }, tags: ['E-Bike'] }),
      'E-Bike',
      false,
    )
    expect(quickEditModifierSelected(noElectric, 'is_electric')).toBe(false)
    expect(noElectric.tags).not.toContain('E-Bike')
  })

  it('derives synced tag removal affordances from generated modifier metadata', () => {
    const state = draft({
      sportType: 'cycling',
      modifiers: { isIndoor: true, isElectric: true, isVirtual: true },
      tags: ['Indoor', 'E-Bike', 'virtuell'],
    })

    expect(quickEditTagRemovalLabel(state, 'Indoor')).toBe('Indoor entfernen (setzt Indoor aus)')
    expect(quickEditTagRemovalLabel(state, 'E-Bike')).toBe('E-Bike entfernen (setzt E-Antrieb aus)')
    expect(quickEditTagRemovalLocked(state, 'virtuell')).toBe(true)
    expect(quickEditTagRemovalLocked(state, 'Indoor')).toBe(false)
  })

  it('adds the E-Bike tag only for cycling drafts when toggling the electric modifier', () => {
    const cyclingElectric = quickEditTagDraftAfterModifier(
      draft({ sportType: 'cycling', tags: [], modifiers: { isElectric: false } }),
      'isElectric',
      true,
    )
    expect(quickEditModifierSelected(cyclingElectric, 'is_electric')).toBe(true)
    expect(cyclingElectric.tags).toContain('E-Bike')

    const runningElectric = quickEditTagDraftAfterModifier(
      draft({ sportType: 'running', subType: '', tags: [], modifiers: { isElectric: false } }),
      'isElectric',
      true,
    )
    expect(quickEditModifierSelected(runningElectric, 'is_electric')).toBe(true)
    expect(runningElectric.tags).not.toContain('E-Bike')
  })

  it('limits tag suggestions and orders them by usage when search is empty', () => {
    const tags = Array.from({ length: 40 }, (_, i) => ({
      id: `tag-${i}`,
      name: `Tag ${i}`,
      activity_count: i,
    }))

    const suggestions = quickEditTagSuggestions(tags, ['Tag 39'], '')

    expect(suggestions).toHaveLength(18)
    expect(suggestions[0].name).toBe('Tag 38')
    expect(suggestions.at(-1)?.name).toBe('Tag 21')
  })

  it('allows more filtered tag suggestions while still capping the list', () => {
    const tags = Array.from({ length: 40 }, (_, i) => ({
      id: `urlaub-${i}`,
      name: `Urlaub ${i}`,
      activity_count: i,
    }))

    expect(quickEditTagSuggestions(tags, [], 'urlaub')).toHaveLength(30)
  })

  it('resolves coupled modifier tags and virtual removal lock via system_code without hijacking custom tags', () => {
    const allTags: QuickEditTagCandidate[] = [
      { id: 'sys-indoor', name: 'Renamed Indoor', is_system: true, system_code: 'is_indoor' },
      { id: 'sys-virtual', name: 'Renamed Virtual', is_system: true, system_code: 'is_virtual' },
      { id: 'sys-commute', name: 'Renamed Commute', is_system: true, system_code: 'is_commute' },
      { id: 'sys-electric', name: 'Renamed Electric', is_system: true, system_code: 'is_electric' },
      { id: 'cust-indoor', name: 'Indoor', is_system: false, system_code: null },
    ]

    const afterModifier = quickEditTagDraftAfterModifier(
      draft({ sportType: 'cycling', tags: [], modifiers: { isIndoor: false, isVirtual: false } }),
      'is_indoor',
      true,
      allTags,
    )
    expect(afterModifier.tags).toContain('Renamed Indoor')
    expect(quickEditTagRemovalLocked(draft({ modifiers: { isVirtual: true } }), 'Renamed Virtual', allTags)).toBe(true)

    const diff = diffQuickEditTags(['Renamed Indoor', 'Indoor'], ['Renamed Indoor', 'Indoor', 'Neu'], allTags)
    expect(diff).toEqual({ add: ['Neu'], remove: [] })

    // Custom tag named "Indoor" without system_code must not toggle the is_indoor modifier.
    const afterCustomToggle = quickEditTagDraftAfterToggle(
      draft({ tags: [], modifiers: { isIndoor: false } }),
      'Indoor',
      true,
      allTags,
    )
    expect(quickEditModifierSelected(afterCustomToggle, 'is_indoor')).toBe(false)

    // Matches localized display name in suggestions.
    const suggestions = quickEditTagSuggestions(allTags, [], 'commute', tag =>
      tag.system_code === 'is_commute' ? 'Commute' : tag.name,
    )
    expect(suggestions.map(t => t.name)).toEqual(['Renamed Commute'])
  })

  it('preserves case variants separately and requires is_system === true for modifier coupling', () => {
    const allTags: QuickEditTagCandidate[] = [
      { id: 'sys-frost', name: 'Frost', is_system: true, system_code: 'frost' },
      { id: 'cust-frost', name: 'frost', is_system: false, system_code: null },
      { id: 'sys-indoor', name: 'Indoor', is_system: true, system_code: 'is_indoor' },
      { id: 'cust-indoor', name: 'indoor', is_system: false, system_code: null },
    ]

    const seeded = activityQuickEditDraftFromActivity({ ...baseActivity, tags: ['Frost', 'frost'] }, allTags)
    expect(seeded.tags).toEqual(['Frost', 'frost'])
    expect(seeded.tagIds).toEqual({ Frost: 'sys-frost', frost: 'cust-frost' })

    // Removing 'frost' keeps 'Frost' untouched.
    const withoutLowerFrost = quickEditTagDraftAfterToggle(seeded, { name: 'frost', id: 'cust-frost' }, false, allTags)
    expect(withoutLowerFrost.tags).toEqual(['Frost'])
    expect(withoutLowerFrost.tagIds).toEqual({ Frost: 'sys-frost' })

    // Suggestions keep custom 'frost' selectable when system 'Frost' is assigned.
    expect(
      quickEditTagSuggestions(allTags, ['Frost'], 'frost', undefined, { Frost: 'sys-frost' }).map(t => t.id),
    ).toEqual(['cust-frost'])

    // Custom 'indoor' is NOT treated as a coupled modifier tag in diff or toggle.
    const toggledCustomIndoor = quickEditTagDraftAfterToggle(
      draft({ tags: ['Indoor'], modifiers: { isIndoor: true } }),
      { name: 'indoor', id: 'cust-indoor' },
      true,
      allTags,
    )
    expect(toggledCustomIndoor.tags).toEqual(['Indoor', 'indoor'])
    expect(toggledCustomIndoor.tagIds).toEqual({ indoor: 'cust-indoor' })
    expect(diffQuickEditTags(['Indoor'], ['Indoor', 'indoor'], allTags, { indoor: 'cust-indoor' })).toEqual({
      add: ['indoor'],
      remove: [],
    })

    // Ambiguous folded names ('INDOOR', 'FROST') do not hijack a tag or modifier.
    expect(quickEditSyncedModifierForTag(draft({ tags: ['INDOOR'] }), 'INDOOR', allTags)).toBeNull()
    expect(quickEditSyncedModifierForTag(draft({ tags: ['FROST'] }), 'FROST', allTags)).toBeNull()
  })

  it('excludes missing/empty-id orphan candidates and preserves unresolved legacy strings on diff', () => {
    const allTags: QuickEditTagCandidate[] = [
      { id: '', name: 'OrphanEmpty', activity_count: 99 },
      { name: 'OrphanMissing', activity_count: 88 },
      { id: 'real-1', name: 'RealTag', activity_count: 5 },
    ]

    expect(quickEditTagSuggestions(allTags, [], '')).toEqual([{ id: 'real-1', name: 'RealTag', activity_count: 5 }])

    expect(diffQuickEditTags(['LegacyOrphan', 'RealTag'], ['LegacyOrphan'], allTags)).toEqual({
      add: [],
      remove: ['RealTag'],
    })
  })

  it('matches localized system tag display names alongside stored tag names', () => {
    const allTags: QuickEditTagCandidate[] = [
      { id: 'tag-manual', name: 'manuell', is_system: true, system_code: 'manual_entry', activity_count: 5 },
      { id: 'tag-race', name: 'Wettkampf', is_system: true, system_code: 'race', activity_count: 10 },
      { id: 'tag-custom', name: 'Wettkampf', is_system: false, system_code: null, activity_count: 1 },
    ]
    const localized = (tag: QuickEditTagCandidate) => {
      if (!tag.is_system) return tag.name
      if (tag.system_code === 'manual_entry') return 'Manual'
      if (tag.system_code === 'race') return 'Race'
      return tag.name
    }

    expect(quickEditTagSuggestions(allTags, [], 'manual', localized).map(t => t.name)).toEqual(['manuell'])
    expect(quickEditTagSuggestions(allTags, [], 'manuell', localized).map(t => t.name)).toEqual(['manuell'])
    expect(quickEditTagSuggestions(allTags, [], 'race', localized)).toEqual([
      { id: 'tag-race', name: 'Wettkampf', is_system: true, system_code: 'race', activity_count: 10 },
    ])
  })
})
