import type { ActivityPreview } from './activitySummary'
import { apiClient } from './client'
import type { RecordingGroup, RecordingGroupMember } from './types'

export interface RecordingPreview extends ActivityPreview {
  source_device?: string
  source?: string
  recording_device_name?: string
  original_file_format?: string
  is_primary: boolean
  is_fused: boolean
  /** Missing from an API process of the previous version. */
  fusion_source_count?: number
}

export interface RecordingOverlap {
  min_percent: number | null
  max_percent: number | null
  compared_pairs: number
  possible_pairs: number
}

export interface RecordingSport {
  sport_type: string
  sub_type: string | null
  is_electric: boolean
  is_indoor: boolean
}

export interface RecordingSportQuestion {
  choices: RecordingSport[]
  suggested: RecordingSport
}

export interface RecordingFusionResult {
  id: string
  display_title?: string | null
  started_at: string
  distance_m?: number | null
}

/** Absent on older servers. Only the server determines the action and its targets. */
interface RecordingSeparation {
  action: 'dissolve' | 'release' | 'revert' | 'blocked'
  connected_ids: string[]
  release_ids: string[]
  revert_results: RecordingFusionResult[]
}

export interface RecordingGroupDetail extends RecordingGroup {
  separation?: RecordingSeparation
  sport_question: RecordingSportQuestion | null
}

export interface GroupOverview {
  separation?: RecordingSeparation
  sport_question?: RecordingSportQuestion | null
  id: string
  recordings: RecordingPreview[]
  overlap: RecordingOverlap
}

export interface GroupPage {
  groups: GroupOverview[]
  total: number
}

export const GROUP_PAGE_SIZE = 50

export function fetchGroupOverview(offset: number, signal: AbortSignal, questionsOnly = false) {
  const filter = questionsOnly ? '&sport_question=true' : ''
  return apiClient<GroupPage>(`/recording-groups/overview?limit=${GROUP_PAGE_SIZE}&offset=${offset}${filter}`, {
    signal,
  })
}

export function fetchRecordingGroup(id: string) {
  return apiClient<RecordingGroupDetail>(`/recording-groups/${id}`)
}

export async function fetchRecordingGroupMembers(id: string): Promise<RecordingGroupMember[]> {
  return apiClient<RecordingGroupMember[]>(`/recording-groups/${id}/members`)
}

export async function dissolveRecordingGroup(id: string): Promise<void> {
  return apiClient<void>(`/recording-groups/${id}/dissolve`, { method: 'POST' })
}

export function releaseRecordings(id: string, activityIds: string[], releaseIds: string[]) {
  return apiClient<{ group: RecordingGroupDetail; released_ids: string[] }>(`/recording-groups/${id}/release`, {
    method: 'POST',
    body: { activity_ids: activityIds, release_ids: releaseIds },
  })
}

export async function setGroupPrimary(groupId: string, activityId: string): Promise<void> {
  return apiClient<void>(`/recording-groups/${groupId}/primary`, {
    method: 'PATCH',
    body: { activity_id: activityId },
  })
}

/** Lets the automatic rule choose the primary recording, now and after every change of the members. */
export async function setGroupPrimaryAuto(groupId: string): Promise<void> {
  return apiClient<void>(`/recording-groups/${groupId}/primary`, { method: 'PATCH', body: { automatic: true } })
}

/** Virtual status belongs to each recording, even when the sport comes from a member. */
export function setGroupSportType(groupId: string, sport: RecordingSport) {
  const { sport_type, sub_type, is_electric, is_indoor } = sport
  return apiClient<void>(`/recording-groups/${groupId}/sport-type`, {
    method: 'PATCH',
    body: { sport_type, sub_type, is_electric, is_indoor },
  })
}

export function keepGroupSports(groupId: string, choices: RecordingSport[]) {
  return apiClient<void>(`/recording-groups/${groupId}/keep-sports`, { method: 'POST', body: { choices } })
}

/**
 * Group recordings of the same trip without merging them.
 * Throws ApiError with status 409 if an activity belongs to a group already,
 * and otherwise with the codes of addGroupMember.
 */
export async function createRecordingGroup(activityIds: string[]): Promise<Pick<RecordingGroup, 'id'>> {
  return apiClient<Pick<RecordingGroup, 'id'>>('/recording-groups', {
    method: 'POST',
    body: { activity_ids: activityIds },
  })
}

/**
 * Add an activity to an existing recording group.
 * With confirmed members a changed set returns 409 groups_changed.
 * Throws ApiError with status 409 if the activity belongs to a different group,
 * with the code multisport_leg if it is a leg of a multisport activity, and with
 * fusion_busy while another fusion operation of the user runs.
 * Status 400 with the code fusion_source means that it was merged into another
 * activity.
 */
export async function addGroupMember(groupId: string, activityId: string, confirmed: string[]): Promise<void> {
  return apiClient<void>(`/recording-groups/${groupId}/members`, {
    method: 'POST',
    body: { activity_id: activityId, activity_ids: confirmed },
  })
}

/** Keep the first group and confirm the exact set shown in the dialog. */
export function mergeRecordingGroups(target: string, source: string, activityIds: string[]) {
  return apiClient<Pick<RecordingGroup, 'id' | 'primary_activity_id'>>(`/recording-groups/${target}/merge`, {
    method: 'POST',
    body: { group_id: source, activity_ids: activityIds },
  })
}
