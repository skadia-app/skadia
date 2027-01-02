import { apiClient, apiUpload } from './client'

export interface ActivityPhoto {
  id: string
  user_id: string
  activity_id?: string
  original_filename: string
  content_type: string
  file_size_bytes: number
  taken_at?: string
  lat?: number
  lng?: number
  location_source?: 'exif' | 'activity_track' | 'manual'
  created_at: string
  thumb_url: string
  card_url: string // for tiles, up to 800 px, a still picture for videos too
  preview_url: string // large preview, same as full_url when no preview was generated
  full_url: string
  // Video fields (optional, only present for video files)
  is_video?: boolean
  duration_s?: number | null
  video_width?: number | null
  video_height?: number | null
}

/** Returns true if the given photo is a video based on content_type or is_video flag */
export function isVideoPhoto(photo: ActivityPhoto): boolean {
  return photo.is_video === true || (photo.content_type?.startsWith('video/') ?? false)
}

export interface MapPhotoEntry {
  id: string
  activity_id?: string
  activity_title?: string
  lat: number
  lng: number
  taken_at?: string
  thumb_url: string
}

export async function listActivityPhotos(activityId: string): Promise<ActivityPhoto[]> {
  return apiClient<ActivityPhoto[]>(`/activities/${activityId}/photos`)
}

export interface UploadPhotoResult {
  status: 'created' | 'duplicate'
  photo?: ActivityPhoto
}

export async function uploadActivityPhoto(activityId: string, file: File): Promise<UploadPhotoResult> {
  const formData = new FormData()
  formData.append('photo', file)
  const result = await apiUpload<ActivityPhoto | { status: string }>(`/activities/${activityId}/photos`, formData)
  if ('status' in result && result.status === 'duplicate') {
    return { status: 'duplicate' }
  }
  return { status: 'created', photo: result as ActivityPhoto }
}

export async function deleteActivityPhoto(activityId: string, photoId: string): Promise<void> {
  return apiClient<void>(`/activities/${activityId}/photos/${photoId}`, { method: 'DELETE' })
}

export async function listMapPhotos(): Promise<MapPhotoEntry[]> {
  return apiClient<MapPhotoEntry[]>('/map/photos')
}

export interface PatchPhotoLocationPayload {
  lat: number
  lng: number
  taken_at?: string
  location_source: 'manual'
}

export async function patchActivityPhotoLocation(
  activityId: string,
  photoId: string,
  payload: PatchPhotoLocationPayload,
): Promise<ActivityPhoto> {
  return apiClient<ActivityPhoto>(`/activities/${activityId}/photos/${photoId}`, {
    method: 'PATCH',
    body: payload,
  })
}

export async function recomputePhotoPreviews(): Promise<{ job_id: string }> {
  return apiClient('/admin/photos/recompute-previews', { method: 'POST' })
}

export async function recomputePhotoEmbeddings(): Promise<{ job_id: string; queued: number }> {
  return apiClient('/admin/photos/recompute-embeddings', { method: 'POST' })
}

export async function recomputePhotoThumbnails(): Promise<{
  job_id?: string
  queued?: number
  fixed?: number
  status?: string
}> {
  return apiClient('/admin/photos/recompute-thumbnails', { method: 'POST' })
}

export async function backfillPhash(): Promise<{ job_id?: string; queued?: number; status?: string }> {
  return apiClient('/admin/phash-backfill', { method: 'POST' })
}
