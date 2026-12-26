import type { Activity, ActivityCounting, DataVisibility } from '@/api/types'
import { countingEditor } from '@/lib/activityCounting'
import { COUNTING_AREAS } from '@/lib/ruleCatalog.generated'
import { editableActivityTitleSeed } from '@/lib/activityTitle'
import {
  modifierFromTSField,
  modifierJSONKey,
  modifierLabel,
  modifierTagSync,
  modifierTagSyncOnlySportType,
  modifierTSField,
  type SportModifierKey,
  type SportModifierTSField,
} from '@/lib/sportModifiers'
import { QuickEditApplicableModifierKeys } from '@/lib/generatedQuickEditApplicableModifiers'
import { isSystemModifierTag, resolveTagByIdOrName, resolveTagByName, selectableTags } from '@/lib/tagUtils'
import type { updateActivity } from '@/api/activities'

export type ActivityQuickEditPatch = Parameters<typeof updateActivity>[1]

export interface ActivityQuickEditDraft {
  title: string
  description: string
  sportType: string
  subType: string
  modifiers: Partial<Record<SportModifierTSField, boolean>>
  counting: Partial<ActivityCounting>
  visibility: Activity['visibility']
  hideMap: boolean
  dataVisibility: DataVisibility
  workoutRpe: number | null
  workoutFeel: number | null
  tags: string[]
  tagIds?: Record<string, string>
}

export type QuickEditTagInput = string | { name: string; id?: string }

const COUPLED_TAGS = new Set(
  QuickEditApplicableModifierKeys.flatMap(key => {
    const tag = modifierTagSync(key)?.systemTag
    return tag ? [normalizedTagName(tag)] : []
  }),
)

const HEATMAP_LOCKING_MODIFIER: SportModifierKey = 'is_virtual'
const DEFAULT_DATA_VISIBILITY: DataVisibility = {
  heart_rate: true,
  power: true,
}

export interface QuickEditTagCandidate {
  id?: string
  name: string
  activity_count?: number
  system_code?: string | null
  is_system?: boolean
  display_key?: string | null
}

function tagInputName(input: QuickEditTagInput): string {
  return (typeof input === 'string' ? input : input.name).trim()
}

function tagInputId(draft: ActivityQuickEditDraft, input: QuickEditTagInput): string | undefined {
  if (typeof input !== 'string' && input.id) return input.id
  return draft.tagIds?.[tagInputName(input)]
}

function resolvedSystemTag(
  modifierKey: SportModifierKey,
  allTags?: QuickEditTagCandidate[],
): { name: string; id?: string } | null {
  if (allTags && allTags.length > 0) {
    const match = selectableTags(allTags).find(tag => isSystemModifierTag(tag) && tag.system_code === modifierKey)
    return match ? { name: match.name, id: match.id } : null
  }
  const fallback = modifierTagSync(modifierKey)?.systemTag
  return fallback ? { name: fallback } : null
}

function modifierKeyForTag(
  tagName: string,
  allTags?: QuickEditTagCandidate[],
  tagId?: string,
): SportModifierKey | null {
  if (allTags && allTags.length > 0) {
    const match = resolveTagByIdOrName(allTags, tagId, tagName)
    if (
      match &&
      isSystemModifierTag(match) &&
      QuickEditApplicableModifierKeys.includes(match.system_code as SportModifierKey)
    ) {
      return match.system_code as SportModifierKey
    }
    return null
  }
  const key = normalizedTagName(tagName)
  for (const modifierKey of QuickEditApplicableModifierKeys) {
    const sync = modifierTagSync(modifierKey)
    if (sync && normalizedTagName(sync.systemTag) === key) return modifierKey
  }
  return null
}

function isCoupledModifierTag(tagName: string, allTags?: QuickEditTagCandidate[], tagId?: string): boolean {
  if (allTags && allTags.length > 0) {
    return modifierKeyForTag(tagName, allTags, tagId) !== null
  }
  return COUPLED_TAGS.has(normalizedTagName(tagName))
}

function sameNullableString(a: string | null | undefined, b: string | null | undefined): boolean {
  return (a ?? '') === (b ?? '')
}

function normalizedTagName(name: string): string {
  return name.trim().toLowerCase()
}

function uniqueTags(tags: string[]): string[] {
  const seen = new Set<string>()
  const out: string[] = []
  for (const raw of tags) {
    const tag = raw.trim()
    if (!tag || seen.has(tag)) continue
    seen.add(tag)
    out.push(tag)
  }
  return out
}

export function activityQuickEditDraftFromActivity(
  activity: Activity,
  allTags?: QuickEditTagCandidate[],
): ActivityQuickEditDraft {
  const modifiers = quickEditModifiersFromActivity(activity)
  const tags = uniqueTags(activity.tags ?? [])
  const tagIds: Record<string, string> = {}
  if (allTags && allTags.length > 0) {
    for (const name of tags) {
      const resolved = resolveTagByName(allTags, name)
      if (resolved?.id) tagIds[name] = resolved.id
    }
  }
  return {
    title: editableActivityTitleSeed(activity),
    description: activity.description ?? '',
    sportType: activity.sport_type,
    subType: activity.sub_type ?? '',
    modifiers,
    counting: {},
    visibility: activity.visibility,
    hideMap: activity.hide_map ?? false,
    dataVisibility: dataVisibilityFromActivity(activity.data_visibility),
    workoutRpe: activity.workout_rpe ?? null,
    workoutFeel: activity.workout_feel ?? null,
    tags,
    ...(Object.keys(tagIds).length > 0 ? { tagIds } : {}),
  }
}

/** Carry only local edits across a refreshed detail. Tags are independent assignments. */
export function rebaseQuickEditDraft(
  base: ActivityQuickEditDraft,
  draft: ActivityQuickEditDraft,
  current: ActivityQuickEditDraft,
): ActivityQuickEditDraft {
  if (base === current) return draft
  const next = { ...current, counting: draft.counting }
  for (const key of ['title', 'description', 'visibility', 'hideMap', 'workoutRpe', 'workoutFeel'] as const) {
    if (draft[key] !== base[key]) Object.assign(next, { [key]: draft[key] })
  }
  if (draft.sportType !== base.sportType || draft.subType !== base.subType) {
    next.sportType = draft.sportType
    next.subType = draft.subType
  }
  next.dataVisibility = { ...current.dataVisibility }
  for (const key of ['heart_rate', 'power'] as const) {
    if (draft.dataVisibility[key] !== base.dataVisibility[key]) next.dataVisibility[key] = draft.dataVisibility[key]
  }
  next.modifiers = { ...current.modifiers }
  for (const modifier of QuickEditApplicableModifierKeys) {
    const field = modifierTSField(modifier)
    if (draft.modifiers[field] !== base.modifiers[field]) next.modifiers[field] = draft.modifiers[field]
  }

  return { ...next, ...rebaseQuickEditTags(base, draft, current) }
}

function rebaseQuickEditTags(
  base: ActivityQuickEditDraft,
  draft: ActivityQuickEditDraft,
  current: ActivityQuickEditDraft,
) {
  // Keep modifier tags in the displayed draft. Only assignment requests filter them out.
  const { add, remove } = diffTagNames(base.tags, draft.tags)
  const tags = uniqueTags([...current.tags.filter(name => !remove.includes(name)), ...add])
  const tagIds = { ...current.tagIds }
  for (const name of remove) delete tagIds[name]
  for (const name of add) {
    const id = draft.tagIds?.[name]
    if (id) tagIds[name] = id
  }
  return { tags, tagIds }
}

/** A failed request can still leave changes in the database. Only count requested values seen on read-back. */
export function quickEditPatchObserved(patch: ActivityQuickEditPatch, current: Activity): boolean {
  return Object.entries(patch).some(([key, value]) => {
    if (key === 'counting') {
      return COUNTING_AREAS.some(
        area => patch.counting?.[area] != null && patch.counting[area] === current.counting?.[area],
      )
    }
    if (key === 'data_visibility' && patch.data_visibility) {
      return sameDataVisibility(patch.data_visibility, dataVisibilityFromActivity(current.data_visibility))
    }
    if (key.startsWith('clear_')) return current[key.slice('clear_'.length) as keyof Activity] == null
    return current[key as keyof Activity] === value
  })
}

export function buildActivityQuickEditPatch(activity: Activity, draft: ActivityQuickEditDraft): ActivityQuickEditPatch {
  const patch: ActivityQuickEditPatch = {}
  const title = draft.title.trim()
  const description = draft.description.trim()
  const subType = draft.subType.trim()
  const originalTitle = editableActivityTitleSeed(activity)
  const draftVirtual = quickEditModifierSelected(draft, 'is_virtual')
  const { patch: counting } = countingEditor(activity, draft.counting, draftVirtual)

  if (title) {
    if (originalTitle !== title) patch.title = title
  } else if (activity.title != null) {
    patch.clear_title = true
  }
  if (description) {
    if ((activity.description ?? '').trim() !== description) patch.description = description
  } else if (activity.description) {
    patch.clear_description = true
  }
  if (activity.sport_type !== draft.sportType) patch.sport_type = draft.sportType
  if (!sameNullableString(activity.sub_type, subType)) patch.sub_type = subType || null
  for (const modifierKey of QuickEditApplicableModifierKeys) {
    const jsonKey = modifierJSONKey(modifierKey) as keyof ActivityQuickEditPatch & keyof Activity
    const selected = quickEditModifierSelected(draft, modifierKey)
    if (activity[jsonKey] !== selected) {
      ;(patch as Record<string, unknown>)[jsonKey] = selected
    }
  }
  if (Object.keys(counting).length) patch.counting = counting
  if (activity.visibility !== draft.visibility) patch.visibility = draft.visibility
  if ((activity.hide_map ?? false) !== draft.hideMap) patch.hide_map = draft.hideMap
  if (!sameDataVisibility(dataVisibilityFromActivity(activity.data_visibility), draft.dataVisibility)) {
    patch.data_visibility = draft.dataVisibility
  }
  if ((activity.workout_rpe ?? null) !== draft.workoutRpe) {
    if (draft.workoutRpe == null) patch.clear_workout_rpe = true
    else patch.workout_rpe = draft.workoutRpe
  }
  if ((activity.workout_feel ?? null) !== draft.workoutFeel) {
    if (draft.workoutFeel == null) patch.clear_workout_feel = true
    else patch.workout_feel = draft.workoutFeel
  }

  return patch
}

export function defaultDataVisibility(): DataVisibility {
  return { ...DEFAULT_DATA_VISIBILITY }
}

export function diffQuickEditTags(
  currentTags: string[],
  draftTags: string[],
  allTags?: QuickEditTagCandidate[],
  draftTagIds?: Record<string, string>,
): { add: string[]; remove: string[] } {
  const current = uniqueTags(currentTags).filter(tag => !isCoupledModifierTag(tag, allTags))
  const next = uniqueTags(draftTags).filter(tag => !isCoupledModifierTag(tag, allTags, draftTagIds?.[tag]))
  return diffTagNames(current, next)
}

function diffTagNames(current: string[], next: string[]) {
  const currentSet = new Set(current)
  const nextSet = new Set(next)

  return {
    add: next.filter(tag => !currentSet.has(tag)),
    remove: current.filter(tag => !nextSet.has(tag)),
  }
}

export function quickEditTagSuggestions(
  allTags: QuickEditTagCandidate[],
  draftTags: string[],
  search: string,
  getDisplayName?: (tag: QuickEditTagCandidate) => string,
  draftTagIds?: Record<string, string>,
): QuickEditTagCandidate[] {
  const pool = selectableTags(allTags)
  const selectedIds = new Set(
    draftTags.flatMap(tagName => {
      const resolved = resolveTagByIdOrName(pool, draftTagIds?.[tagName], tagName)
      return resolved?.id ? [resolved.id] : []
    }),
  )
  const selectedExactNames = new Set(draftTags.map(tag => tag.trim()).filter(Boolean))
  const q = search.trim().toLowerCase()
  const limit = q ? 30 : 18
  return pool
    .filter(tag => !(tag.id && selectedIds.has(tag.id)) && !selectedExactNames.has(tag.name.trim()))
    .filter(
      tag =>
        !q ||
        tag.name.toLowerCase().includes(q) ||
        (getDisplayName ? getDisplayName(tag).toLowerCase().includes(q) : false),
    )
    .sort((a, b) => (b.activity_count ?? 0) - (a.activity_count ?? 0))
    .slice(0, limit)
}

export function quickEditTagDraftAfterToggle(
  draft: ActivityQuickEditDraft,
  tagInput: QuickEditTagInput,
  selected: boolean,
  allTags?: QuickEditTagCandidate[],
): ActivityQuickEditDraft {
  const tag = tagInputName(tagInput)
  if (!tag) return draft
  const explicitId = tagInputId(draft, tagInput)
  if (quickEditTagRemovalLocked(draft, { name: tag, id: explicitId }, allTags) && !selected) {
    return draft
  }

  const withoutTag = draft.tags.filter(t => t.trim() !== tag)
  const tags = selected ? uniqueTags([...withoutTag, tag]) : withoutTag
  const nextTagIds = { ...(draft.tagIds ?? {}) }
  if (selected) {
    const resolvedId = explicitId || resolveTagByName(allTags, tag)?.id
    if (resolvedId) nextTagIds[tag] = resolvedId
  } else {
    delete nextTagIds[tag]
  }
  const next: ActivityQuickEditDraft = {
    ...draft,
    tags,
    ...(Object.keys(nextTagIds).length > 0 ? { tagIds: nextTagIds } : { tagIds: undefined }),
  }

  const modifierKey = quickEditSyncedModifierForTag(next, { name: tag, id: explicitId }, allTags)
  if (modifierKey) {
    setQuickEditModifier(next, modifierKey, selected)
  }

  return next
}

export function quickEditTagDraftAfterModifier(
  draft: ActivityQuickEditDraft,
  modifier: SportModifierKey | SportModifierTSField,
  selected: boolean,
  allTags?: QuickEditTagCandidate[],
): ActivityQuickEditDraft {
  const modifierKey = normalizeQuickEditModifierKey(modifier)
  if (!modifierKey) return draft
  const next = { ...draft }
  setQuickEditModifier(next, modifierKey, selected)
  const sysTag = resolvedSystemTag(modifierKey, allTags)
  const onlySportType = modifierTagSyncOnlySportType(modifierKey)
  if (sysTag && (!onlySportType || onlySportType === draft.sportType)) {
    return quickEditTagDraftAfterToggle(next, sysTag, selected, allTags)
  }
  return next
}

function normalizeQuickEditModifierKey(modifier: SportModifierKey | SportModifierTSField): SportModifierKey | null {
  if (QuickEditApplicableModifierKeys.includes(modifier as SportModifierKey)) {
    return modifier as SportModifierKey
  }
  const key = modifierFromTSField(modifier)
  return key && QuickEditApplicableModifierKeys.includes(key) ? key : null
}

function setQuickEditModifier(draft: ActivityQuickEditDraft, modifier: SportModifierKey, selected: boolean) {
  if (!QuickEditApplicableModifierKeys.includes(modifier)) return
  const field = modifierTSField(modifier)
  draft.modifiers = { ...draft.modifiers, [field]: selected }
}

export function quickEditModifierSelected(draft: ActivityQuickEditDraft, modifier: SportModifierKey): boolean {
  return Boolean(draft.modifiers[modifierTSField(modifier)])
}

export function quickEditSyncedModifierForTag(
  draft: ActivityQuickEditDraft,
  tagInput: QuickEditTagInput,
  allTags?: QuickEditTagCandidate[],
): SportModifierKey | null {
  const tagName = tagInputName(tagInput)
  const tagId = tagInputId(draft, tagInput)
  const modifierKey = modifierKeyForTag(tagName, allTags, tagId)
  if (!modifierKey) return null
  const onlySportType = modifierTagSyncOnlySportType(modifierKey)
  if (onlySportType && onlySportType !== draft.sportType) return null
  return modifierKey
}

export function quickEditTagRemovalLocked(
  draft: ActivityQuickEditDraft,
  tagInput: QuickEditTagInput,
  allTags?: QuickEditTagCandidate[],
): boolean {
  return (
    quickEditSyncedModifierForTag(draft, tagInput, allTags) === HEATMAP_LOCKING_MODIFIER &&
    quickEditModifierSelected(draft, HEATMAP_LOCKING_MODIFIER)
  )
}

export function quickEditTagRemovalLabel(
  draft: ActivityQuickEditDraft,
  tagInput: QuickEditTagInput,
  allTags?: QuickEditTagCandidate[],
): string {
  const tagName = tagInputName(tagInput)
  const modifierKey = quickEditSyncedModifierForTag(draft, tagInput, allTags)
  if (modifierKey && quickEditModifierSelected(draft, modifierKey)) {
    return `${tagName} entfernen (setzt ${modifierLabel(modifierKey)} aus)`
  }
  return `${tagName} entfernen`
}

function quickEditModifiersFromActivity(activity: Activity): Partial<Record<SportModifierTSField, boolean>> {
  const modifiers: Partial<Record<SportModifierTSField, boolean>> = {}
  for (const modifierKey of QuickEditApplicableModifierKeys) {
    const jsonKey = modifierJSONKey(modifierKey) as keyof Activity
    modifiers[modifierTSField(modifierKey)] = Boolean(activity[jsonKey])
  }
  return modifiers
}

function dataVisibilityFromActivity(
  value: DataVisibility | Record<string, unknown> | null | undefined,
): DataVisibility {
  return {
    heart_rate: value?.heart_rate !== false,
    power: value?.power !== false,
  }
}

function sameDataVisibility(a: DataVisibility, b: DataVisibility): boolean {
  return a.heart_rate === b.heart_rate && a.power === b.power
}
