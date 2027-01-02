import { apiClient } from './client'

/** Trips on the own map with the filters of the map, each counted once. */
export interface SharedMapSummary {
  total: number
  /** Those of them that others may see. */
  shared: number
}

export function fetchSharedMapSummary(filters: URLSearchParams, signal?: AbortSignal): Promise<SharedMapSummary> {
  return apiClient<SharedMapSummary>(`/shared-map/summary?${filters}`, { signal })
}

/** Address of the tiles with the own trips as others may see them. */
export function sharedMapTileUrl(filters: URLSearchParams): string {
  return `${window.location.origin}/api/v1/shared-map/tiles/{z}/{x}/{y}?${filters}`
}
