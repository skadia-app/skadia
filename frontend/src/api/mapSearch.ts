import type { MapArea } from '@/lib/mapLayerArea'
import { apiClient } from './client'
import type { TrackPreviewItem } from './heatmap'

type Position = [lng: number, lat: number]
export type MapSearchArea = { polygon: Position[] } | { center: Position; radius_m: number }

export interface MapSearch {
  area: MapSearchArea
  filters: Record<string, string>
}

export interface MapSearchItem extends TrackPreviewItem {
  sports: { sport_type: string; sub_type?: string; is_electric: boolean }[]
}

export interface MapSum {
  sum: number | null
  count: number
}

export interface MapSearchPage {
  total: number
  totals: {
    first_started_at: string | null
    first_timezone?: string
    last_started_at: string | null
    last_timezone?: string
    distance_m: MapSum
    elevation_gain_m: MapSum
    duration_s: MapSum
    elapsed_fallback_count: number
  }
  items: MapSearchItem[]
  limit: number
  offset: number
  next_offset: number | null
  revision: string
  incomplete: boolean
}

export interface MapSearchDetail {
  id: string
  lines: { track_id: string; geometry: GeoJSON.LineString | GeoJSON.MultiLineString }[]
  bbox: MapArea
  incomplete: boolean
}

type PageRequest = { anchor_id?: string } | { offset: number; revision: string }

function postSearch<T>(search: MapSearch, options: PageRequest | { outing_id: string }, signal: AbortSignal) {
  return apiClient<T>('/activities/map-search', {
    method: 'POST',
    signal,
    cache: 'no-store',
    retryAfterRefresh: true,
    body: { mode: 'area', ...search, ...options },
  })
}

export function fetchMapSearchPage(search: MapSearch, page: PageRequest, signal: AbortSignal) {
  return postSearch<MapSearchPage>(search, page, signal)
}

export function fetchMapSearchDetail(search: MapSearch, outingId: string, signal: AbortSignal) {
  return postSearch<MapSearchDetail>(search, { outing_id: outingId }, signal)
}
