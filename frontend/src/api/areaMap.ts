import { apiClient } from './client'

/** Forms are SVG paths and positions are in the units of width and height. */
export interface AreaMap {
  width: number
  height: number
  forest: string
  built_up: string
  water: string
  river: string
  main_road: string
  road: string
  /** The most important first. */
  places: { name: string; kind: 'city' | 'town' | 'village'; x: number; y: number }[]
  /** The highest first. */
  summits: { name: string; elevation_m: number; x: number; y: number }[]
}

/** A map of an area from the imported map data, as large as the terrain picture of the same area. */
export function fetchAreaMap(query: string, signal?: AbortSignal): Promise<AreaMap> {
  return apiClient<AreaMap>(`/geo/area-map?${query}`, { signal })
}
