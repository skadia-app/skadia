import { apiClient, apiUpload } from './client'

export interface CustomMap {
  id: string
  user_id: string
  name: string
  description?: string
  color: string
  is_visible: boolean
  sort_order: number
  marker_count: number
  created_at: string
  updated_at: string
}

export interface CustomMapMarker {
  id: string
  map_id: string
  user_id: string
  name: string
  description?: string
  lat: number
  lng: number
  /** Missing or null: the marker is shown in the color of its map. */
  color?: string | null
  image_file_id?: string | null
  created_at: string
  updated_at: string
}

export async function listCustomMaps(): Promise<CustomMap[]> {
  return apiClient<CustomMap[]>('/custom-maps')
}

export async function createCustomMap(req: { name: string; description?: string; color: string }): Promise<CustomMap> {
  return apiClient<CustomMap>('/custom-maps', { method: 'POST', body: req })
}

export async function updateCustomMap(
  mapID: string,
  req: Partial<{ name: string; description: string; color: string; is_visible: boolean }>,
): Promise<CustomMap> {
  return apiClient<CustomMap>(`/custom-maps/${mapID}`, { method: 'PUT', body: req })
}

export async function deleteCustomMap(mapID: string): Promise<void> {
  return apiClient<void>(`/custom-maps/${mapID}`, { method: 'DELETE' })
}

export async function listCustomMapMarkers(mapID: string): Promise<CustomMapMarker[]> {
  return apiClient<CustomMapMarker[]>(`/custom-maps/${mapID}/markers`)
}

export async function createCustomMapMarker(
  mapID: string,
  req: { name: string; description?: string; lat: number; lng: number; color?: string },
): Promise<CustomMapMarker> {
  return apiClient<CustomMapMarker>(`/custom-maps/${mapID}/markers`, { method: 'POST', body: req })
}

export async function updateCustomMapMarker(
  mapID: string,
  markerID: string,
  /** `color: null` removes the marker's own color. */
  req: Partial<{ name: string; description: string; lat: number; lng: number; color: string | null }>,
): Promise<CustomMapMarker> {
  return apiClient<CustomMapMarker>(`/custom-maps/${mapID}/markers/${markerID}`, { method: 'PUT', body: req })
}

function markerImagePath(mapId: string, markerId: string): string {
  return `/custom-maps/${mapId}/markers/${markerId}/image`
}

export function markerImageUrl(mapId: string, markerId: string, fileId: string): string {
  // A replacement needs a different cache key in the authenticated image component.
  return `${markerImagePath(mapId, markerId)}?v=${encodeURIComponent(fileId)}`
}

type MarkerImageResult = CustomMapMarker & { cleanup_pending?: boolean }

export async function uploadMarkerImage(mapId: string, markerId: string, file: File): Promise<MarkerImageResult> {
  const formData = new FormData()
  formData.append('file', file)
  return apiUpload<MarkerImageResult>(markerImagePath(mapId, markerId), formData)
}

export async function deleteMarkerImage(mapId: string, markerId: string): Promise<MarkerImageResult> {
  return apiClient<MarkerImageResult>(markerImagePath(mapId, markerId), { method: 'DELETE' })
}

export async function deleteCustomMapMarker(mapID: string, markerID: string): Promise<void> {
  return apiClient<void>(`/custom-maps/${mapID}/markers/${markerID}`, { method: 'DELETE' })
}
