/** Identifies an activity in lists and previews outside the activity list. */
export interface ActivitySummary {
  id: string
  title: string | null
  display_title?: string | null
  title_auto?: string | null
  title_is_manual?: boolean
  started_at: string
  timezone?: string | null
  sport_type: string
  sub_type?: string | null
  is_electric: boolean
  is_indoor: boolean
  is_virtual: boolean
  has_gps: boolean
  start_city?: string | null
  end_city?: string | null
  start_state?: string | null
  start_country?: string | null
  distance_m?: number | null
  elevation_gain_m?: number | null
  timer_time_s?: number | null
  moving_time_s?: number | null
  elapsed_time_s?: number | null
  avg_speed_ms?: number | null
  avg_heart_rate?: number | null
  avg_power_w?: number | null
}

/** The totals of an activity without its confirmed lift rides. */
export interface WithoutLifts {
  distance_m?: number
  elevation_gain_m?: number
  elevation_loss_m?: number
  /** Which values are smaller than the recorded ones. Missing from an older server. */
  lifts_deducted?: { distance: boolean; ascent: boolean; descent: boolean }
  /** Whether any of them is. An older server tells no more than this. */
  deducted?: boolean
}

/** A summary with the track for a small picture. */
export interface ActivityPreview extends ActivitySummary {
  /** GeoJSON LineString; missing without a recorded track. */
  track_geojson?: string
}
