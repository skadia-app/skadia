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

export const fetchGeoNoticeStatus = () => apiClient<GeoNoticeStatus>('/geo-notices/status')

export const fetchGeoNotice = (id: number) => apiClient<GeoNotice>(`/geo-notices/${id}`)
