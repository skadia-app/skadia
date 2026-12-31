import type { ActivitySummary } from '@/api/activitySummary'
import { fmtDuration } from '@/lib/format'
import { formatSpeedValue } from '@/lib/sportFieldLabels'
import { formatHeartRate, formatPower } from '@/lib/units'
import type { UnitFormatters } from '@/lib/useUnitFormatters'

type ActivityPlace = Partial<Pick<ActivitySummary, 'start_city' | 'end_city' | 'start_state' | 'start_country'>>

/** Start and, if different, end place with the region, or null without a place. */
export function activityPlaceText(activity: ActivityPlace): string | null {
  const { start_city, end_city, start_state, start_country } = activity
  if (!start_city) return null
  const region = [start_state, start_country].filter(Boolean).join(', ')
  const place = end_city && end_city !== start_city ? `${start_city} → ${end_city}` : start_city
  return region ? `${place} · ${region}` : place
}

export function trackMeasurements(
  item: Pick<ActivitySummary, 'distance_m' | 'elevation_gain_m' | 'moving_time_s' | 'elapsed_time_s'>,
  units: UnitFormatters,
) {
  return [
    units.formatDistance(item.distance_m),
    item.elevation_gain_m === 0 ? units.formatElevation(0) : units.formatElevationGain(item.elevation_gain_m),
    fmtDuration(item.moving_time_s ?? item.elapsed_time_s, 'human'),
  ].filter((value): value is string => value !== null)
}

export interface ActivityFacts {
  /** Distance, elevation gain and duration. */
  main: string[]
  /** Speed or pace, heart rate and power. */
  averages: string[]
}

const positive = (value: number | null | undefined): value is number => value != null && value > 0

/**
 * Key figures the activity has a value for, so an indoor session shows its
 * duration and heart rate instead of an empty distance.
 */
export function activityFacts(
  activity: Pick<
    ActivitySummary,
    | 'distance_m'
    | 'elevation_gain_m'
    | 'moving_time_s'
    | 'elapsed_time_s'
    | 'timer_time_s'
    | 'avg_speed_ms'
    | 'avg_heart_rate'
    | 'avg_power_w'
    | 'sport_type'
  >,
  units: UnitFormatters,
): ActivityFacts {
  const { distance_m, avg_speed_ms, avg_heart_rate, avg_power_w } = activity
  const duration = [activity.moving_time_s, activity.elapsed_time_s, activity.timer_time_s].find(positive)
  const elevationGain = units.formatElevationGain(activity.elevation_gain_m)

  const main: string[] = []
  if (positive(distance_m)) main.push(units.formatDistance(distance_m))
  if (elevationGain !== null) main.push(elevationGain)
  if (duration !== undefined) main.push(fmtDuration(duration, 'human'))

  const averages: string[] = []
  if (positive(avg_speed_ms)) {
    averages.push(formatSpeedValue(avg_speed_ms, activity.sport_type, undefined, units.options))
  }
  if (positive(avg_heart_rate)) averages.push(formatHeartRate(avg_heart_rate, units.options))
  if (positive(avg_power_w)) averages.push(formatPower(avg_power_w, units.options))
  return { main, averages }
}
