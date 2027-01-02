import { apiClient } from './client'

// Shared filter query string builder
export function buildFilterParams(filters: Record<string, any>): string {
  const params = new URLSearchParams()
  for (const [key, value] of Object.entries(filters)) {
    if (value === undefined || value === null || value === '') continue
    if (Array.isArray(value) && value.length === 0) continue
    if (Array.isArray(value)) {
      params.set(key, value.join(','))
    } else {
      params.set(key, String(value))
    }
  }
  return params.toString()
}

// === Training Tab Types ===

export interface PMCExtended {
  days: PMCDay[]
  acwr: number
  acwr_status: string
  acwr_trend: number
  ramp_rate: number
  monotony: number
  strain: number
  projection: PMCDay[]
  using_default_thresholds: boolean
  default_threshold_fields?: string[]
}

export interface PMCDay {
  date: string
  tss: number
  ctl: number
  atl: number
  tsb: number
  acwr: number
  acwr_ra?: number
}

export interface YearProgressionYearData {
  year: number
  monthly: number[] // 12 values, index 0 = Jan
  cumulative: number[] // 12 cumulative values
  total: number
}

export interface YearProgressionResponse {
  metric: string
  years: YearProgressionYearData[]
  best_year: number // year number of the best year
}

export interface ZoneDistribution {
  zone: number
  zone_label: string
  seconds: number
  percentage: number
}

export interface PersonalRecord {
  type: string
  value: number
  unit: string
  activity_id: string
  activity_name: string
  date: string
}

// === Health Tab Types ===

export interface HRVPoint {
  date: string
  /** Weekly mean. */
  rmssd: number | null
  /** Value of the day itself. */
  day_rmssd: number | null
}

export interface HRVAnalysis {
  points: HRVPoint[]
  baseline_mean: number
  baseline_std: number
  seven_day_avg: number
  anomalies: string[]
}

export interface HRVCorrelationPoint {
  date: string
  rmssd: number
  daily_tss: number
}

export interface HRVCorrelation {
  points: HRVCorrelationPoint[]
  correlation: number
  interpretation: string
}

export interface SleepPoint {
  date: string
  duration_min: number | null
  score_overall: number | null
  deep_sleep_pct: number | null
  rem_sleep_pct: number | null
}

export interface SleepAnalysis {
  points: SleepPoint[]
  avg_duration_min: number
  avg_score: number
  trend: string
}

export interface WeightPoint {
  date: string
  weight_kg: number
  body_fat_pct: number | null
}

export interface WeightAnalysis {
  points: WeightPoint[]
  current_kg: number
  change_30d: number
}

export interface HealthMetric {
  name: string
  current: number
  unit: string
  trend: number
  points: { date: string; value: number }[]
}

// === Training Volume Time-Series (for TrainingVolumeChart) ===

export interface TrainingVolumeSeriesPoint {
  period: string
  sport_type: string
  value: number
  /** Value of the whole period. It can differ from the sum of its sports: the
   * time of a multisport activity includes transitions, which have no sport. */
  period_total: number
}

interface TrainingVolumeResponse {
  periods?: Array<{ period: string; by_sport: Record<string, number>; total: number }>
}

export async function fetchTrainingVolumeSeries(params: string): Promise<TrainingVolumeSeriesPoint[]> {
  const result = await apiClient<TrainingVolumeResponse>(`/analytics/training-volume?${params}`)
  const flat: TrainingVolumeSeriesPoint[] = []
  for (const { period, by_sport, total } of result?.periods ?? []) {
    for (const [sport_type, value] of Object.entries(by_sport ?? {})) {
      flat.push({ period, sport_type, value, period_total: total })
    }
  }
  return flat
}

// === Zone Distribution Time-Series (for ZoneDistributionChart) ===

export interface ZoneDistributionSeriesPoint {
  period: string
  zone_index: number
  total_seconds: number
}

export async function fetchZoneDistributionSeries(params: string): Promise<ZoneDistributionSeriesPoint[]> {
  const result = await apiClient<
    { periods?: Array<{ period: string; zones: Record<string, number> }> } | ZoneDistributionSeriesPoint[]
  >(`/analytics/zone-distribution?${params}`)
  if (Array.isArray(result)) return result
  const flat: ZoneDistributionSeriesPoint[] = []
  for (const period of (result as { periods?: Array<{ period: string; zones: Record<string, number> }> })?.periods ??
    []) {
    for (const [zoneKey, seconds] of Object.entries(period.zones ?? {})) {
      const zone_index = parseInt(zoneKey.replace('zone_', ''), 10)
      if (!isNaN(zone_index)) {
        flat.push({ period: period.period, zone_index, total_seconds: seconds as number })
      }
    }
  }
  return flat
}

// === Stats Tab Types ===

export interface LifetimeStats {
  total_activities: number
  total_distance_m: number
  total_elevation_m: number
  total_elevation_loss_m: number
  total_moving_time_s: number
  total_elapsed_time_s: number
  total_calories: number
  active_days: number
  countries: number
  earth_laps: number
  moon_trips: number
  everest_count: number
  everest_count_down: number
  current_day_streak: number
  max_day_streak: number
  lift_ride_count: number
  lift_ascent_m: number
  lift_descent_m: number
  lift_distance_m: number
  /** Which totals leave out lift rides. An older server leaves it out. */
  lifts_deducted?: { distance: boolean; ascent: boolean; descent: boolean }
}

export interface EddingtonResult {
  metric: string
  number: number
  next_levels: { level: number; remaining: number }[]
  top_values?: number[]
}

export interface Distribution {
  label: string
  count: number
  value: number
  percentage: number
  children?: Distribution[]
}

export interface YearlyOverviewRow {
  year: number
  month?: number
  distance_m: number
  elevation_m: number
  duration_s: number
  count: number
  avg_hr?: number | null
  avg_tss?: number | null
}

// === Readiness Types ===

export type ReadinessLevel = 'critical' | 'low' | 'moderate' | 'good' | 'optimal'
export type ReadinessConfidence = 'high' | 'medium' | 'low'

// Sources that appear on individual ReadinessFactor rows.
// 'skadia' = factor computed by the Skadia ML pipeline (not a device source).
export type ReadinessSource =
  'garmin' | 'garmin_fit' | 'skadia' | 'manual_override' | 'strava' | 'komoot' | 'manual' | 'mobile'

// Path preference stored in user_readiness_preferences.preferred_source.
// Distinct domain from ReadinessSource: 'manufacturer' means "prefer device data
// over Skadia's own computation" — it is not itself a factor source.
export type ReadinessPathPreference = 'manufacturer' | 'skadia' | null

export interface ReadinessFactor {
  key: string
  value: number | null
  raw_value: number | null
  raw_unit: string | null
  source: ReadinessSource
  available_sources: ReadinessSource[]
  stale_hours: number | null
  missing: boolean
}

export interface ReadinessResponse {
  refused: boolean
  refusal_reason: 'no_data' | 'insufficient_factors' | 'service_unavailable' | null
  score: number | null
  level: ReadinessLevel | null
  factors: ReadinessFactor[]
  // Each element is an object {key, reason, last_seen_at} — not a plain string.
  // Consumers must use `.key` for the factor identifier.
  missing_factors: Array<{ key: string; reason: string; last_seen_at: string | null }>
  computed_at: string
  data_window_end: string | null
  preferences_version: string | null
  confidence: ReadinessConfidence | null
  recommendation_code: string | null
  signal_modifier: 'rhr_changepoint_recent' | null
  /** Set by the API only when it serves an old value; the calculation itself does not write it. */
  degraded?: 'service_unavailable' | null
}

export interface ReadinessPreferences {
  preferred_source: ReadinessPathPreference
}

// === Insights Tab Types ===

export interface Warning {
  type: string
  severity: 'info' | 'warning' | 'danger' | 'critical'
  message: string
  message_params?: { date?: string; baseline_mean?: number; baseline_std?: number }
  value: number
  threshold: number
  explanation: string | null
}

export interface Projection {
  metric: string
  target: number
  current: number
  predicted_date: string | null
  on_track: boolean
  weekly_needed: number
  explanation: string | null
}

export interface ActivityCluster {
  id: number
  label: string
  label_key?: string
  size: number
  avg_distance_m: number
  avg_hr: number | null
  sport_types: string[]
  description: string | null
}

export interface CorrelationInsight {
  feature_a: string
  feature_b: string
  /** feature_b is read this many days after feature_a. */
  lag_days: number
  r_pearson: number
  /** Number of days with both values. */
  n: number
}

// === Health Data Types (from /health/* endpoints) ===

export interface HealthStressEntry {
  user_id: string
  calendar_date: string
  measured_at_utc: string
  stress_level: number | null
  source_type: string
  created_at: string
}

export interface HealthSpO2Entry {
  user_id: string
  calendar_date: string
  measured_at_utc: string
  spo2_pct: number | null
  source_type: string
  created_at: string
}

export interface HealthBloodPressureEntry {
  user_id: string
  calendar_date: string
  measured_at_utc: string
  systolic: number | null
  diastolic: number | null
  pulse: number | null
  source_type: string
  created_at: string
}

export interface HealthFitnessAgeEntry {
  user_id: string
  calendar_date: string
  fitness_age: number | null
  source_type: string
  created_at: string
}

// === API Functions ===

export async function fetchAnalyticsPMC(params: string): Promise<PMCExtended> {
  return apiClient(`/analytics/pmc?${params}`)
}

export interface PMCSplitSeries {
  [sportGroup: string]: PMCDay[]
}

export interface PMCSplitResponse extends Omit<PMCExtended, 'days'> {
  series: PMCSplitSeries
}

export async function fetchAnalyticsPMCSplit(
  params: { from: string; to: string } & Record<string, string>,
): Promise<PMCSplitResponse> {
  const p = new URLSearchParams({ ...params, split_by_sport: 'true' })
  return apiClient(`/analytics/pmc?${p.toString()}`)
}

export async function fetchYearProgression(params: string): Promise<YearProgressionResponse> {
  return apiClient(`/analytics/year-progression?${params}`)
}

export interface YearProgressionRollingDataPoint {
  date: string // YYYY-MM-DD
  value: number
}

export interface YearProgressionRollingYearGroup {
  year: number
  points: YearProgressionRollingDataPoint[]
}

export interface YearProgressionRollingResponse {
  metric: string
  period_days: number
  granularity: 'day' | 'week'
  years: YearProgressionRollingYearGroup[]
  best_year: number
}

export async function fetchYearProgressionRolling(params: string): Promise<YearProgressionRollingResponse> {
  return apiClient(`/analytics/year-progression-rolling?${params}`)
}

export async function fetchZoneDistribution(params: string): Promise<ZoneDistribution[]> {
  return apiClient(`/analytics/zone-distribution?${params}`)
}

export async function fetchPersonalRecords(params: string): Promise<PersonalRecord[]> {
  const result = await apiClient<{ records: PersonalRecord[] } | PersonalRecord[]>(
    `/analytics/personal-records?${params}`,
  )
  return Array.isArray(result) ? result : ((result as { records: PersonalRecord[] })?.records ?? [])
}

export async function fetchHRVAnalysis(params: string): Promise<HRVAnalysis> {
  return apiClient(`/analytics/hrv?${params}`)
}

export async function fetchHealthMetrics(params: string): Promise<HealthMetric[]> {
  const result = await apiClient<{ metrics: HealthMetric[] } | HealthMetric[]>(`/analytics/health-metrics?${params}`)
  return Array.isArray(result) ? result : ((result as { metrics: HealthMetric[] })?.metrics ?? [])
}

export async function fetchLifetimeStats(params: string): Promise<LifetimeStats> {
  return apiClient(`/analytics/lifetime-stats?${params}`)
}

export async function fetchEddington(params: string): Promise<EddingtonResult> {
  return apiClient(`/analytics/eddington?${params}`)
}

export async function fetchDistributions(params: string): Promise<Distribution[]> {
  const result = await apiClient<{ rows?: Distribution[] } | Distribution[]>(`/analytics/distributions?${params}`)
  if (Array.isArray(result)) return result
  return (result as { rows?: Distribution[] })?.rows ?? []
}

export async function fetchYearlyOverview(params: string): Promise<YearlyOverviewRow[]> {
  const result = await apiClient<{ rows?: YearlyOverviewRow[] } | YearlyOverviewRow[]>(
    `/analytics/yearly-overview?${params}`,
  )
  if (Array.isArray(result)) return result
  return (result as { rows?: YearlyOverviewRow[] })?.rows ?? []
}

export interface StreakPeriod {
  from: string
  to: string
  count: number
}

export interface StreaksResponse {
  current_streak: number
  max_streak: number
  current_week_streak: number
  max_week_streak: number
  streak_history: StreakPeriod[]
}

export async function fetchStreaks(params: string): Promise<StreaksResponse> {
  return apiClient(`/analytics/streaks?${params}`)
}

export async function fetchInsightsWarnings(params: string): Promise<Warning[]> {
  return apiClient(`/analytics/insights/warnings?${params}`)
}

export async function fetchInsightsProjection(params: string): Promise<Projection[]> {
  return apiClient(`/analytics/insights/projection?${params}`)
}

export async function fetchInsightsClusters(params: string): Promise<ActivityCluster[]> {
  return apiClient(`/analytics/insights/clusters?${params}`)
}

export async function fetchInsightsCorrelations(
  params: string,
): Promise<{ correlations: CorrelationInsight[] | null }> {
  return apiClient(`/analytics/insights/correlations?${params}`)
}

export async function refreshInsights(): Promise<{ status: string }> {
  return apiClient(`/analytics/insights/refresh`, { method: 'POST' })
}

export async function fetchHRVCorrelation(params: string): Promise<HRVCorrelation> {
  return apiClient(`/analytics/hrv/correlation?${params}`)
}

export async function fetchSleepAnalysis(params: string): Promise<SleepAnalysis> {
  return apiClient(`/analytics/sleep?${params}`)
}

export async function fetchWeightAnalysis(params: string): Promise<WeightAnalysis | null> {
  return apiClient(`/analytics/weight?${params}`)
}

// === Health Data Fetch Functions (from /health/* endpoints) ===

export async function fetchHealthStress(from: string, to: string): Promise<HealthStressEntry[]> {
  const params = new URLSearchParams({ from, to }).toString()
  return apiClient(`/health/stress?${params}`)
}

export async function fetchHealthSpO2(from: string, to: string): Promise<HealthSpO2Entry[]> {
  const params = new URLSearchParams({ from, to }).toString()
  return apiClient(`/health/spo2?${params}`)
}

/** Without `to` up to the current day of the account. */
export async function fetchHealthBloodPressure(from: string, to?: string): Promise<HealthBloodPressureEntry[]> {
  const params = new URLSearchParams(to ? { from, to } : { from }).toString()
  return apiClient(`/health/blood-pressure?${params}`)
}

export async function fetchHealthFitnessAge(from: string, to: string): Promise<HealthFitnessAgeEntry[]> {
  const params = new URLSearchParams({ from, to }).toString()
  return apiClient(`/health/fitness-age?${params}`)
}

// === Glucose Analytics Types ===

export interface ActivityGlucosePoint {
  activity_id: string
  calendar_date: string
  started_at: string
  avg_glucose: number
}

export async function fetchActivityGlucose(from: string, to: string): Promise<ActivityGlucosePoint[]> {
  const params = new URLSearchParams({ from, to }).toString()
  return apiClient(`/analytics/activity-glucose?${params}`)
}

// === Running Form Types ===

export interface RunningFormBaseline {
  duty_factor_median: number | null
  vertical_ratio_median: number | null
  gct_asymmetry_median: number | null
  activity_count: number
}

export interface RunningFormPoint {
  activity_id: string
  date: string
  duty_factor: number | null
  vertical_ratio: number | null
  gct_asymmetry: number | null
  tier: number
}

export interface RunningFormTrendResponse {
  points: RunningFormPoint[]
}

export async function fetchRunningFormBaseline(): Promise<RunningFormBaseline> {
  return apiClient('/running-form/baseline')
}

export async function fetchRunningFormTrend(from?: string, to?: string): Promise<RunningFormTrendResponse> {
  const params = new URLSearchParams()
  if (from) params.set('from', from)
  if (to) params.set('to', to)
  const qs = params.toString()
  return apiClient(`/running-form/trend${qs ? `?${qs}` : ''}`)
}

/** The HRV of the last seven days. The mean is null without any night, and can be that of a single one. */
export interface HRVToday {
  mean_ms: number | null
  /** What is normal for the account, from the 60 days before. */
  baseline_ms: number | null
  /** The last seven days, today included, the oldest first. */
  days: { date: string; rmssd_ms: number | null }[]
  /** The limits of the normal range as the device stated them, in ascending order. */
  limits: { low_upper_ms: number; balanced_lower_ms: number; balanced_upper_ms: number } | null
}

/** Sums without lift rides. */
export interface TrainingSums {
  activities: number
  moving_time_s: number
  distance_m: number
  elevation_gain_m: number
  elevation_loss_m: number
  lifts_deducted: { distance: boolean; ascent: boolean; descent: boolean }
}

export interface RecentTraining {
  /** Today and the six days before it, the oldest first. */
  days: (TrainingSums & { date: string })[]
  total: TrainingSums
}

export function fetchRecentTraining(): Promise<RecentTraining> {
  return apiClient('/analytics/recent-training')
}

export interface RidgeWeek extends TrainingSums {
  /** 1 to 52: the first has the days 1 to 7 of the year, the last one also those left over. */
  week: number
  /** The ids of the biggest tours. */
  most_ascent: string
  most_descent: string
}

export interface RidgeYear {
  year: number
  total: TrainingSums
  /** Up to the present day of the year. */
  same_day: TrainingSums
  /** Those with activities, in order. */
  weeks: RidgeWeek[]
}

export interface RidgeTour extends TrainingSums {
  id: string
  title: string | null
  display_title?: string | null
  title_auto?: string | null
  title_is_manual: boolean
  /** The local day on which it began. */
  date: string
  sport_type: string
  sub_type?: string | null
  is_electric: boolean
}

export interface YearRidge {
  today: string
  /** Those with activities, the newest first. */
  years: RidgeYear[]
  tours: RidgeTour[]
}

export function fetchYearRidge(): Promise<YearRidge> {
  return apiClient('/analytics/year-ridge')
}

export async function fetchHRVToday(): Promise<HRVToday> {
  return apiClient('/analytics/hrv/today')
}

// === Readiness (consolidated) API ===

export async function fetchReadiness(): Promise<ReadinessResponse> {
  return apiClient('/analytics/readiness')
}

export async function fetchReadinessPreferences(): Promise<ReadinessPreferences> {
  return apiClient('/user/readiness-preferences')
}

export async function putReadinessPreferences(body: ReadinessPreferences): Promise<ReadinessPreferences> {
  return apiClient('/user/readiness-preferences', {
    method: 'PUT',
    body,
  })
}
