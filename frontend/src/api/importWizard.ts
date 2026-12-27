import type { RecordingPreview } from './recordingGroups'
import { apiClient } from './client'

export type ConflictStrategy = 'enrich_missing' | 'replace_all' | 'skip'

export interface ImportOptions {
  categories?: string[]
  date_from?: string // ISO date string "YYYY-MM-DD"
  date_to?: string
  conflict_strategy: ConflictStrategy
}

export interface CategoryStats {
  found: number
  existing: number
  new: number
  /** Splits the found items if the category holds several kinds. */
  kinds?: { kind: string; found: number }[]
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

export interface RecordingCase {
  key: string
  kind: 'pair' | 'join' | 'merge'
  blocked: boolean
  pairs: CasePair[]
  possible_pairs: number
  sides: [RecordingSide, RecordingSide]
}

export interface RecordingCases {
  cases: RecordingCase[]
  total: number
  computing: boolean
}

export function getFusionCases(limit: number, signal?: AbortSignal, trigger?: 'debounced') {
  return apiClient<RecordingCases>(`/fusion-queue/cases?limit=${limit}${trigger ? '&trigger=debounced' : ''}`, {
    signal,
  })
}

// Fusion Queue (Tier-2 GPS-Similarity)
export interface FusionQueueEntry {
  activity_id_a: string
  activity_id_b: string
  title_a: string
  title_b: string
  started_at_a: string
  started_at_b: string
  sport_type_a: string // may differ, e.g. "cycling" vs "hiking"
  sport_type_b: string
  sub_type_a: string
  sub_type_b: string
  is_electric_a: boolean
  is_electric_b: boolean
  is_indoor_a: boolean
  is_indoor_b: boolean
  is_virtual_a: boolean
  is_virtual_b: boolean
  distance_m_a: number
  distance_m_b: number
  overlap_percent: number
  field_richness_a: number
  field_richness_b: number
  time_diff_sec: number
  source_device_a: string
  source_a: string
  original_file_format_a: string
  source_device_b: string
  source_b: string
  original_file_format_b: string
  /** Non-null if activity A is already member of a recording group */
  group_id_a?: string | null
  /** Non-null if activity B is already member of a recording group */
  group_id_b?: string | null
}

export interface FusionQueueResponse {
  items: FusionQueueEntry[]
  computing: boolean
}

/**
 * Reading the queue starts an outdated comparison at once. With `debounced` it
 * waits until an upload batch is through: for readers that ask again after
 * every finished run.
 */
export async function getFusionQueue(
  limit = 20,
  signal?: AbortSignal,
  trigger?: 'debounced',
): Promise<FusionQueueResponse> {
  return apiClient<FusionQueueResponse>(`/fusion-queue?limit=${limit}${trigger ? `&trigger=${trigger}` : ''}`, {
    signal,
  })
}

/** Compares all recordings again, not only new and changed ones. */
export async function rescanFusionQueue(): Promise<Pick<FusionQueueResponse, 'computing'>> {
  return apiClient<Pick<FusionQueueResponse, 'computing'>>('/fusion-queue/rescan', { method: 'POST' })
}

export async function dismissFusionCandidate(activityIdA: string, activityIdB: string): Promise<void> {
  return apiClient<void>('/fusion-candidates/dismiss', {
    method: 'POST',
    body: { activity_id_a: activityIdA, activity_id_b: activityIdB },
  })
}

/** Takes back `dismissFusionCandidate`: the pair is open again. */
export async function restoreFusionCandidate(activityIdA: string, activityIdB: string): Promise<void> {
  return apiClient<void>('/fusion-candidates/restore', {
    method: 'POST',
    body: { activity_id_a: activityIdA, activity_id_b: activityIdB },
  })
}
