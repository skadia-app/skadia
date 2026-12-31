import type { RecordingPreview } from './recordingGroups'
import { apiClient } from './client'

export type ConflictStrategy = 'enrich_missing' | 'replace_all' | 'skip'

export interface ImportOptions {
  categories?: string[]
  date_from?: string // ISO date string "YYYY-MM-DD"
  date_to?: string
  conflict_strategy: ConflictStrategy
  /** Creates deleted activities of a Garmin export again. */
  include_deleted?: boolean
}

export interface CategoryStats {
  found: number
  existing: number
  new: number
  /** Splits the found items if the category holds several kinds. */
  kinds?: { kind: string; found: number }[]
  /** A part of the category could not be read, so the counts may be too low. */
  unreadable?: boolean
}

export interface ScanResult {
  activities?: CategoryStats
  gear?: CategoryStats
  profile?: CategoryStats
  privacy_zones?: CategoryStats
  health?: CategoryStats
  monitoring?: CategoryStats
  [key: string]: CategoryStats | undefined // for additional categories
}

export interface ImportSettings {
  conflict_strategy: ConflictStrategy
  gps_duplicate_threshold: number
  fusion_time_window_min: number
}

export async function scanGarminExport(sourcePath: string): Promise<ScanResult> {
  return apiClient<ScanResult>('/import/garmin/scan', {
    method: 'POST',
    body: { source_path: sourcePath },
  })
}

export async function scanStravaExport(sourcePath: string): Promise<ScanResult> {
  return apiClient<ScanResult>('/import/strava/scan', {
    method: 'POST',
    body: { source_path: sourcePath },
  })
}

export async function startGarminImport(sourcePath: string, options: ImportOptions): Promise<void> {
  return apiClient<void>('/import/garmin/start', {
    method: 'POST',
    body: { source_path: sourcePath, options },
  })
}

export async function startStravaImport(sourcePath: string, options: ImportOptions): Promise<void> {
  return apiClient<void>('/import/strava/start', {
    method: 'POST',
    body: { source_path: sourcePath, options },
  })
}

export async function getImportSettings(): Promise<ImportSettings> {
  return apiClient<ImportSettings>('/settings/import')
}

export async function updateImportSettings(s: ImportSettings): Promise<ImportSettings> {
  return apiClient<ImportSettings>('/settings/import', {
    method: 'PUT',
    body: s,
  })
}

// Fusion API
export interface FusionCandidate {
  id: string
  title: string
  started_at: string
  distance_m: number
  sport_type: string
  sub_type: string | null
  is_electric: boolean
  is_indoor: boolean
  is_virtual: boolean
}

export async function getFusionCandidates(activityId: string): Promise<FusionCandidate[]> {
  return apiClient<FusionCandidate[]>(`/activities/${activityId}/fusion-candidates`)
}

export interface CasePair {
  activity_id_a: string
  activity_id_b: string
  overlap_percent: number
}

export interface RecordingSide {
  group_id: string | null
  recordings: RecordingPreview[]
}

interface RecordingBlocker {
  recording_id: string
  reason: 'multisport_leg' | 'fusion_source'
  activity: Pick<RecordingPreview, 'id' | 'title' | 'display_title' | 'title_auto' | 'title_is_manual'> | null
}

export interface RecordingCase {
  key: string
  kind: 'pair' | 'join' | 'merge'
  blocked: boolean
  blockers: RecordingBlocker[]
  pairs: CasePair[]
  possible_pairs: number
  sides: [RecordingSide, RecordingSide]
}

export interface RecordingCases {
  sport_question_count?: number
  cases: RecordingCase[]
  total: number
  computing: boolean
}

/** Debounced reads let a batch of uploads finish before starting a new comparison. */
export function getFusionCases(limit: number, signal?: AbortSignal, trigger?: 'debounced') {
  return apiClient<RecordingCases>(`/fusion-queue/cases?limit=${limit}${trigger ? '&trigger=debounced' : ''}`, {
    signal,
  })
}

/** Compares all recordings again, not only new and changed ones. */
export async function rescanFusionQueue(): Promise<Pick<RecordingCases, 'computing'>> {
  return apiClient<Pick<RecordingCases, 'computing'>>('/fusion-queue/rescan', { method: 'POST' })
}

/** Only a newly stored decision returns an undo token. Keep the full
 * timestamp as text because a Date would discard microseconds. */
export function dismissFusionCandidate(activityIdA: string, activityIdB: string) {
  return apiClient<{ dismissed_at: string } | null>('/fusion-candidates/dismiss', {
    method: 'POST',
    body: { activity_id_a: activityIdA, activity_id_b: activityIdB },
  })
}

export function restoreFusionCandidate(activityIdA: string, activityIdB: string, dismissedAt: string) {
  return apiClient<void>('/fusion-candidates/restore', {
    method: 'POST',
    body: { activity_id_a: activityIdA, activity_id_b: activityIdB, dismissed_at: dismissedAt },
  })
}
