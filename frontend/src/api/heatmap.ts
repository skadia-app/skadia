import type { ActivitySummary } from './activitySummary'
import { apiClient } from './client'
import { getTileBaseUrl } from '@/lib/mapRequestTransform'

export function getHeatmapTileUrl(params?: {
  user_id?: string
  sport_type?: string
  date_from?: string
  date_to?: string
}): string {
  const base = `${getTileBaseUrl()}/heatmap_lines/{z}/{x}/{y}`
  if (!params) return base

  const qs = new URLSearchParams()
  if (params.user_id) qs.set('user_id', params.user_id)
  if (params.sport_type) qs.set('sport_type', params.sport_type)
  if (params.date_from) qs.set('date_from', params.date_from)
  if (params.date_to) qs.set('date_to', params.date_to)

  const str = qs.toString()
  return str ? `${base}?${str}` : base
}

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
