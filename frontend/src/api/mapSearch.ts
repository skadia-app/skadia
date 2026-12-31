import type { MapArea } from '@/lib/mapLayerArea'
import { apiClient } from './client'
import type { TrackPreviewItem } from './heatmap'

type Position = [lng: number, lat: number]
type Control = { center: Position; radius_m: number }
type MapSearchArea = { polygon: Position[] } | Control

export interface PassageOptions {
  direction: 'forward' | 'reverse'
  sort: 'date' | 'duration' | 'distance'
  order: 'asc' | 'desc'
}

export type PassageCounts = Record<PassageOptions['direction'], number>

export type MapSearchTarget =
  { mode: 'area'; area: MapSearchArea } | ({ mode: 'passages'; controls: Control[] } & PassageOptions)

export type MapSearch = MapSearchTarget & { filters: Record<string, string> }

export interface OutingItem extends TrackPreviewItem {
  sports: { sport_type: string; sub_type?: string; is_electric: boolean }[]
}

export interface PassageItem {
  id: string
  passage_revision: string
  outing_id: string
  title: string | null
  display_title?: string
  started_at: string
  ended_at: string
  timezone?: string
  sport_type: string
  sub_type?: string
  is_electric: boolean
  duration_s: number
  distance_m: number | null
  elevation_gain_m: number | null
  occurrence: number
  direction: PassageOptions['direction']
}

export type MapSearchItem = OutingItem | PassageItem

export interface MapSum {
  sum: number | null
  count: number
}

export interface OutingTotals {
  first_started_at: string | null
  first_timezone?: string
  last_started_at: string | null
  last_timezone?: string
  distance_m: MapSum
  elevation_gain_m: MapSum
  duration_s: MapSum
  elapsed_fallback_count: number
}

export interface MapSearchPage {
  total: number
  totals?: OutingTotals
  counts?: PassageCounts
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

type PageRequest = ({ anchor_id?: string } | { offset: number; revision: string }) & { limit?: number }

function postSearch<T>(body: MapSearch, signal: AbortSignal) {
  return apiClient<T>('/activities/map-search', {
    method: 'POST',
    signal,
    cache: 'no-store',
    retryAfterRefresh: true,
    body,
  })
}

export function fetchMapSearchPage(search: MapSearch, page: PageRequest, signal: AbortSignal) {
  return postSearch<MapSearchPage>({ ...search, ...page }, signal)
}

function detailIdentity(search: MapSearch, item: MapSearchItem) {
  if (search.mode === 'area') return { outing_id: item.id }
  if (!('outing_id' in item) || !item.outing_id || !/^[a-f0-9]{64}$/.test(item.passage_revision)) {
    throw new Error('Missing passage identity')
  }
  const { id: passage_id, outing_id, passage_revision } = item
  return { passage_id, outing_id, passage_revision }
}

export async function fetchMapSearchDetail(search: MapSearch, item: MapSearchItem, signal: AbortSignal) {
  return postSearch<MapSearchDetail>({ ...search, ...detailIdentity(search, item) }, signal)
}
