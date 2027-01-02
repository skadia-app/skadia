import type { ActivityPreview } from './activitySummary'
import { apiClient, apiDownload, apiUpload } from './client'
import { isImportReason } from '@/lib/importDiagnostics'

// ---------------------------------------------------------------------------
// Types
// ---------------------------------------------------------------------------

export interface ImportQueueItem {
  id: string
  item_type:
    | 'image_no_exif'
    | 'image_ambiguous'
    | 'image_no_match'
    | 'pdf_untyped'
    | 'duplicate'
    | 'import_error'
    | 'sport_conflict'
  status: 'pending' | 'resolved' | 'dismissed'
  filename: string
  file_size?: number
  created_at: string
  /** The activity a sport conflict or a duplicate is about. */
  activity_summary?: ActivityPreview
  /** Sport conflict without a contradiction: both sources fit the sport of the activity. */
  settled?: boolean
  metadata?: {
    error?: string
    duplicate_of?: string
    duplicate_of_title?: string
    /** Tours a photo may belong to, the most likely one first. Missing time zone: an older server. */
    ambiguous_candidates?: Array<{ activity_id: string; activity_title: string; started_at: string; timezone?: string }>
    activity_id?: string
    // Sport conflict source tuples (see SportConflictMetaFields).
    platform_sport?: string
    platform_sub_type?: string
    platform_is_electric?: boolean
    platform_is_indoor?: boolean
    platform_is_virtual?: boolean
    file_sport?: string
    file_sub_type?: string
    file_is_electric?: boolean
    file_is_indoor?: boolean
    file_is_virtual?: boolean
    platform_source?: string
    file_source?: string
  }
}

export interface MediaUploadResultItem {
  filename: string
  status: 'assigned' | 'queued' | 'duplicate' | 'skipped_limit_reached' | 'storage_quota_exceeded' | 'error'
  activity_id?: string
  activity_title?: string
  queue_id?: string
  queue_type?: string
  error?: string
  error_code?: string
}

export interface MediaUploadResult {
  results: MediaUploadResultItem[]
}

// ---------------------------------------------------------------------------
// API functions
// ---------------------------------------------------------------------------

export async function fetchImportQueue(status?: string): Promise<ImportQueueItem[]> {
  const params = status ? `?status=${encodeURIComponent(status)}` : ''
  return apiClient<ImportQueueItem[]>(`/import-queue${params}`)
}

export async function fetchImportQueueCount(): Promise<number> {
  const res = await apiClient<{ count: number }>('/import-queue/count')
  return res.count
}

export async function assignQueueItem(id: string, activityId: string): Promise<void> {
  return apiClient<void>(`/import-queue/${id}/assign`, {
    method: 'POST',
    body: { activity_id: activityId },
  })
}

export async function patchQueueItem(id: string, updates: object): Promise<void> {
  return apiClient<void>(`/import-queue/${id}`, {
    method: 'PATCH',
    body: updates,
  })
}

export interface ResolvePdfQueueItemPayload {
  doc_type: 'receipt' | 'invoice' | 'other'
  gear_id: string
}

export async function resolvePdfQueueItem(id: string, payload: ResolvePdfQueueItemPayload): Promise<void> {
  return apiClient<void>(`/import-queue/${id}/resolve-pdf`, {
    method: 'POST',
    body: payload,
  })
}

/** Closes every sport conflict without a contradiction; the activities keep their sport. */
export async function resolveSettledSportConflicts(): Promise<number> {
  const { resolved } = await apiClient<{ resolved: number }>('/import-queue/resolve-settled', { method: 'POST' })
  return resolved
}

/** The queued original file. */
export async function downloadQueueFile(id: string): Promise<Blob> {
  return (await apiDownload(`/import-queue/${id}/preview`)).blob
}

/** Number of photos imports no longer ask about. */
export async function fetchIgnoredPhotoCount(): Promise<number> {
  return (await apiClient<{ count: number }>('/import-queue/ignored-photos')).count
}

/** Lets the next import ask about these photos again. */
export async function clearIgnoredPhotos(): Promise<void> {
  return apiClient<void>('/import-queue/ignored-photos', { method: 'DELETE' })
}

export async function deleteQueueItem(id: string): Promise<void> {
  return apiClient<void>(`/import-queue/${id}`, { method: 'DELETE' })
}

export async function uploadMedia(files: File[], signal?: AbortSignal): Promise<MediaUploadResult> {
  const fd = new FormData()
  for (const f of files) fd.append('files', f)
  const response = await apiUpload<{ results: Omit<MediaUploadResultItem, 'filename'>[] }>('/upload/media', fd, {
    signal,
  })
  // One result per multipart file, in submission order. Only display the name
  // selected locally, even when an older server echoes a name or an error.
  return {
    results: files.map((file, index) => {
      const item = response.results?.[index]
      if (!item) return { filename: file.name, status: 'error', error: 'processing failed' }
      return {
        filename: file.name,
        status: item.status,
        activity_id: item.activity_id,
        activity_title: item.activity_title,
        queue_id: item.queue_id,
        queue_type: item.queue_type,
        error: isImportReason(item.error) ? item.error : undefined,
        error_code: item.error_code,
      }
    }),
  }
}
