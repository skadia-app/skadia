import type { ActivitySummary } from './activitySummary'
import { apiClient } from './client'

export interface TrackPreviewTag {
  id: string
  name: string
  color: string
}

export interface TrackPreviewPhoto {
  id: string
  is_video: boolean
  thumb_url: string
  preview_url: string
}

export interface TrackPreviewItem extends ActivitySummary {
  /** The requested activities this item stands for: the hit recordings of a group. */
  track_ids: string[]
  tags: TrackPreviewTag[]
  photo_count: number
  first_photo?: TrackPreviewPhoto | null
  bbox?: [number, number, number, number] | null
}

export interface TrackPreviewsResponse {
  items: TrackPreviewItem[]
  total: number
}

export async function fetchTrackPreviews(
  activityIds: string[],
  opts?: { limit?: number; offset?: number },
): Promise<TrackPreviewsResponse> {
  return apiClient<TrackPreviewsResponse>('/activities/track-previews', {
    method: 'POST',
    retryAfterRefresh: true,
    body: {
      activity_ids: activityIds,
      ...(opts?.limit != null ? { limit: opts.limit } : {}),
      ...(opts?.offset != null ? { offset: opts.offset } : {}),
    },
  })
}

export async function backfillHeatmap(): Promise<{ processed: number }> {
  return apiClient<{ processed: number }>('/admin/backfill-heatmap', { method: 'POST' })
}
