import { apiClient } from './client'

/** Someone behind a notice. The name is text from outside. */
export interface NoticeParty {
  name: string
  url?: string
}

export interface NoticeCredit {
  author: NoticeParty
  license: { name: string; uri: string }
  /** The license asks for the author to be named. */
  required: boolean
  /** The author's own offers of the notices. */
  datasets: { title: string; url: string }[]
}

export interface NoticeSourceStatus {
  key: string
  name: string
  url: string
  /** Null when nothing was ever loaded. */
  last_success: string | null
  stale: boolean
  /** How many notices are missing because nobody checked their license. */
  unlicensed: number
  credits: NoticeCredit[]
}

export interface GeoNoticeStatus {
  server_time: string
  /** Names the content of the tiles and belongs into their address. */
  tile_state: string
  sources: NoticeSourceStatus[]
}

export interface GeoNotice {
  id: number
  kind: 'closure' | 'hint'
  reason: string
  activities: string[]
  /** By language. */
  names: Record<string, string>
  descriptions: Record<string, string>
  url?: string
  from: string
  /** The first moment after the end. */
  until: string
  /** The source knows no end; `until` is a technical date. */
  end_provisional: boolean
  /** Days at the place of the notice. */
  first_day: string
  last_day: string
  /** "HH:MM" */
  day_from?: string
  day_until?: string
  one_way: boolean
  organization: NoticeParty | null
  publisher: NoticeParty
  credit: NoticeCredit
  source: NoticeParty
  last_success: string | null
  stale: boolean
}

/** Where a route runs on a closure. A place it passes has one point and no length. */
interface ClosureStretch {
  /** Number of the line in the request. */
  line: number
  from_m: number
  to_m: number
  path: [lng: number, lat: number][]
}

export interface RouteClosure extends GeoNotice {
  /** In the order of the route. */
  stretches: ClosureStretch[]
}

export interface RouteClosures {
  server_time: string
  /** The state of the notices that were compared. */
  tile_state: string
  last_success: string | null
  stale: boolean
  /** In the order of the route. Some may start later. */
  closures: RouteClosure[]
}

export interface RouteClosuresRequest {
  /** The parts of the route that have a line. */
  lines: [lng: number, lat: number][][]
  routing_engine: string
  /** Empty when it is not known. */
  profile: string
  sport_type: string
}

export const findRouteClosures = (route: RouteClosuresRequest, signal?: AbortSignal) =>
  apiClient<RouteClosures>('/geo-notices/route-closures', {
    method: 'POST',
    body: route,
    signal,
    retryAfterRefresh: true, // it only reads
  })

export const fetchGeoNoticeStatus = () => apiClient<GeoNoticeStatus>('/geo-notices/status')

export const fetchGeoNotice = (id: number) => apiClient<GeoNotice>(`/geo-notices/${id}`)

/** The state of the reports of one avalanche warning service. */
export interface AvalancheService {
  id: string
  /** The key of its source. */
  source: string
  name: string
  /** Its current report. */
  url: string
  /** Where the service asks for observations. */
  feedback?: string
  /** The end of its last report, null when there never was one. */
  until: string | null
  /**
   * The last success of its source, or, while a report that still applies is
   * missing there, when the source last had it. Null when it was never loaded.
   */
  last_success: string | null
  /** An update of its reports can be missing, also when the source itself answers. */
  stale: boolean
  /** How many regions are missing because this version of Skadia lacks their outline. */
  unknown_regions: number
}

export interface AvalancheStatus extends GeoNoticeStatus {
  services: AvalancheService[]
}

/** Why there is no danger level. */
type NoLevel = 'no_report' | 'not_rated' | 'no_snow' | 'unreadable' | 'old_regions'

/** Where and when a statement of a report applies. */
export interface ReportBand {
  /** Meters or "treeline". */
  above?: string
  below?: string
  time?: 'all_day' | 'earlier' | 'later'
  /** The report has a limit that Skadia cannot read. */
  unclear?: boolean
}

export interface AvalancheRating extends ReportBand {
  /** 1 to 5, 0 with `no_level`. */
  level: number
  no_level?: NoLevel
  /** The place within the level. */
  step?: '-' | '=' | '+'
}

export interface AvalancheProblem extends ReportBand {
  type: string
  aspects: string[]
}

export interface AvalancheReport {
  region: string
  /** By language, like the texts of the service. */
  names: Record<string, string>
  level: number | null
  no_level?: NoLevel
  ratings: AvalancheRating[]
  problems: AvalancheProblem[]
  published?: string
  titles: Record<string, string>
  texts: Record<string, string>
  url: string
  from: string
  /** The first moment after the end. */
  until: string
  publisher: NoticeParty
  credit: NoticeCredit
  source: NoticeParty
  last_success: string | null
  stale: boolean
}

export const fetchAvalancheStatus = () => apiClient<AvalancheStatus>('/geo-notices/avalanche/status')

export const fetchAvalancheReport = (region: string) =>
  apiClient<AvalancheReport>(`/geo-notices/avalanche/report?region=${encodeURIComponent(region)}`)

export interface WeatherSource {
  key: string
  name: string
  url: string
  license: NoticeCredit['license']
  credit: string
  enabled: boolean
  last_success: string | null
  produced: string | null
  deadline: string | null
  state: 'ready' | 'loading' | 'failed' | 'interrupted' | 'license' | 'disabled' | 'stale'
  unmapped: number
  changes: number[]
}

export interface WeatherStatus {
  server_time: string
  tile_state: string
  sources: WeatherSource[]
}

export const fetchWeatherStatus = () => apiClient<WeatherStatus>('/geo-notices/weather/status')

export const setWeatherSource = ({ key, enabled }: Pick<WeatherSource, 'key' | 'enabled'>) =>
  apiClient<void>(`/admin/weather-sources/${encodeURIComponent(key)}`, { method: 'PATCH', body: { enabled } })
