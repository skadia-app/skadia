import { apiClient } from './client'

export interface OSMStatus {
  categories: Record<string, number> // e.g. { summit: 79076, settlement: 124881, gastronomy: 45000, ... }
  ways: number
  lifts: number
  pistes: number
  waterways: number
  forests: number
  glaciers: number
  wetlands: number
  routes: number
  boundaries: number
  landuse: number
  railways: number
  has_data: boolean
  // Legacy fields for backwards-compat (may come from older API versions)
  summits?: number
  passes?: number
  settlements?: number
  amenities?: number
}

export async function fetchOSMStatus(): Promise<OSMStatus> {
  return apiClient<OSMStatus>('/admin/osm-status')
}

export async function importLifts(): Promise<{ imported: number }> {
  return apiClient<{ imported: number }>('/segments/import-lifts', { method: 'POST' })
}

// DEM
export interface DEMRegionStatus {
  id: string
  label: string
  tiles_needed: number
  tiles_present: number
  complete: boolean
}

export interface DEMStatusResponse {
  sources: { source: string; resolution_m: number; tile_count: number }[]
  total_tiles: number
  regions: DEMRegionStatus[]
  missing_tiles: number
  disk_free_bytes: number
}

export async function getDEMRegionStatus(): Promise<DEMStatusResponse> {
  return apiClient<DEMStatusResponse>('/admin/dem/status')
}
