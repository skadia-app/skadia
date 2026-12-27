import type { TFunction } from 'i18next'
import type { Activity, RecordingGroup, RecordingGroupMember } from '@/api/types'
import { canonicalUuid, sameId, UUID_PATTERN } from '@/lib/uuid'

export const ACTIVITY_DETAIL_FRESH_MS = 5 * 60 * 1000

export function matchesRecording(activity: Activity | undefined, id: string, userId: string): activity is Activity {
  return !!userId && !!activity?.id && sameId(activity.id, id) && activity.user_id === userId
}

export function matchingGroup(activity?: Activity, group?: RecordingGroup | null) {
  if (
    !activity?.recording_group_id ||
    !group?.id ||
    !sameId(group.id, activity.recording_group_id) ||
    !group.user_id ||
    group.user_id !== activity.user_id ||
    !Array.isArray(group.members)
  )
    return undefined
  const ids = new Set<string>()
  for (const member of group.members) {
    if (!member?.activity_id) return undefined
    ids.add(canonicalUuid(member.activity_id))
  }
  return ids.size === group.members.length && ids.has(canonicalUuid(activity.id)) ? group : undefined
}

export function isFusion(activity?: Activity, member?: RecordingGroupMember) {
  return !!(
    member?.is_fused ||
    member?.source === 'fusion' ||
    activity?.source === 'fusion' ||
    activity?.fusion_memberships?.length
  )
}

function nameOf(t: TFunction, member?: RecordingGroupMember, detail?: Activity) {
  if (isFusion(detail, member)) return t('activityDetail.overview.combined')
  const name =
    member?.recording_device_name?.trim() ||
    detail?.recording_device_name?.trim() ||
    member?.source_device?.trim() ||
    detail?.source_device?.trim()
  return name && !UUID_PATTERN.test(name) ? name : undefined
}

/** The tab order reserves the first slots. An unresolved recording still occupies its slot. */
export function recordingLabels(
  t: TFunction,
  members: readonly RecordingGroupMember[],
  opened?: Activity,
  others: ReadonlyMap<string, Activity | undefined> = new Map(),
) {
  const names = new Map<string, string | undefined>()
  for (const member of members) {
    const id = canonicalUuid(member.activity_id)
    names.set(id, nameOf(t, member, opened && sameId(id, opened.id) ? opened : undefined))
  }
  const slots = new Map<string, number>()
  for (const id of [...names.keys(), ...others.keys()]) slots.set(id, slots.size + 1)
  for (const [id, detail] of others) if (detail) names.set(id, nameOf(t, undefined, detail))

  return numberedLabels(t, names, slots)
}

function numberedLabels(
  t: TFunction,
  names: ReadonlyMap<string, string | undefined>,
  slots: ReadonlyMap<string, number>,
) {
  const counts = new Map<string, number>()
  for (const name of names.values()) if (name) counts.set(name, (counts.get(name) ?? 0) + 1)
  // Reserve generated labels first. A custom name can match a numbered
  // recording or even another device's name with its position appended.
  const labels = new Map<string, string>()
  const unique: [string, string][] = []
  for (const [id, name] of names) {
    const number = slots.get(id)
    if (!name) labels.set(id, t('activityDetail.overview.numbered', { number }))
    else if (counts.get(name) === 1) unique.push([id, name])
    else labels.set(id, t('activityDetail.overview.duplicate', { name, number }))
  }
  const used = new Set(labels.values())
  // Adding a position only lengthens a name. Handle shorter names first so
  // a chain of custom names can never occupy a position we still need.
  for (const [id, name] of unique.sort((a, b) => a[1].length - b[1].length)) {
    const label = used.has(name) ? t('activityDetail.overview.duplicate', { name, number: slots.get(id) }) : name
    labels.set(id, label)
    used.add(label)
  }
  return labels
}
