import { apiClient } from './client'

export interface SummitVisit {
  /** OSM object type ('N', 'W', 'R'); null when unknown for older visits. With osm_id the summit's identity. */
  osm_type: string | null
  osm_id: number | null
  /** 'summit' or 'pass'; passes include saddles. */
  category: 'summit' | 'pass'
  /** POI subtype, e.g. 'peak', 'volcano', 'saddle', 'road'; null when the POI is not imported. */
  subtype: string | null
  name: string
  /** The name is only a stand-in. Missing from an older server. */
  unnamed?: boolean
  elevation_m: number | null
  visit_count: number
  first_visit: string
  /** The local day on which the activity of the first visit began. Missing from an older server. */
  first_visit_day?: string
  last_visit: string
  lat: number | null
  lng: number | null
  country_codes: string[]
}

export interface SummitCollectionFilter {
  country?: string
  min_elevation?: number
  max_elevation?: number
  year?: number
}

export interface SummitActivity {
  activity_id: string
  title: string
  started_at: string
  sport_type: string
  distance_m: number | null
  elevation_gain_m: number | null
  timezone?: string | null
}

export async function fetchSummitCollection(filter?: SummitCollectionFilter): Promise<SummitVisit[]> {
  const params = new URLSearchParams()
  if (filter?.country) params.set('country', filter.country)
  if (filter?.min_elevation != null) params.set('min_elevation', String(filter.min_elevation))
  if (filter?.max_elevation != null) params.set('max_elevation', String(filter.max_elevation))
  if (filter?.year != null) params.set('year', String(filter.year))
  const qs = params.toString()
  return apiClient<SummitVisit[]>(`/summits/collection${qs ? '?' + qs : ''}`)
}

export async function fetchSummitTileVersion(): Promise<string> {
  const res = await apiClient<{ version: string }>('/summits/tile-version')
  return res.version
}

/** The visits of an entry of the collection, which is that of the year if one is given. */
export async function fetchSummitActivities(
  summit: Pick<SummitVisit, 'osm_type' | 'osm_id' | 'category' | 'name'>,
  year?: number,
): Promise<SummitActivity[]> {
  const params = new URLSearchParams({ category: summit.category })
  if (year != null) params.set('year', String(year))
  if (summit.osm_id != null) {
    // 'unknown' selects visits whose OSM type could not be determined; without
    // the parameter the server would match the id across all types.
    params.set('osm_type', summit.osm_type ?? 'unknown')
    return apiClient<SummitActivity[]>(`/summits/${summit.osm_id}/activities?${params}`)
  }
  params.set('name', summit.name)
  return apiClient<SummitActivity[]>(`/summits/by-name/activities?${params}`)
}
