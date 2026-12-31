import type { Activity } from '@/api/types'

export interface NetTotals {
  distanceM: number
  elevationGainM: number
  elevationLossM: number
}

/**
 * Returns activity totals with the lift portion subtracted, unless the
 * user has opted out via exclude_lift_subtraction. Lift portion is
 * direction-agnostic: an upward gondola contributes lift_ascent_m,
 * a downhill cable car contributes lift_descent_m, a bidirectional
 * aerial tramway both. Negative differences clamp to zero (defensive).
 */
export function getNetActivityTotals(activity: Activity): NetTotals {
  const exclude = activity.exclude_lift_subtraction ?? false
  const liftDist = activity.lift_distance_m ?? 0
  const liftAsc = activity.lift_ascent_m ?? 0
  const liftDesc = activity.lift_descent_m ?? 0
  const distanceM = (activity.distance_m ?? 0) - (exclude ? 0 : liftDist)
  const elevationGainM = (activity.elevation_gain_m ?? 0) - (exclude ? 0 : liftAsc)
  const elevationLossM = (activity.elevation_loss_m ?? 0) - (exclude ? 0 : liftDesc)
  return {
    distanceM: Math.max(0, distanceM),
    elevationGainM: Math.max(0, elevationGainM),
    elevationLossM: Math.max(0, elevationLossM),
  }
}

/**
 * Average speed that belongs to the net distance: over the moving time outside
 * lifts. It is unknown (null) when only that time is missing, because the average
 * of the whole recording would not match the distance shown next to it, and when
 * it exceeds the maximum speed, because then too much time counts as lift.
 */
export function getNetAverageSpeedMs(activity: Activity): number | null {
  const average = activity.avg_speed_ms ?? null
  if (average == null || activity.exclude_lift_subtraction || !activity.lift_count) return average
  if (activity.moving_time_s == null || activity.lift_moving_time_s == null) return null
  const movingS = activity.moving_time_s - activity.lift_moving_time_s
  const { distanceM } = getNetActivityTotals(activity)
  if (movingS <= 0 || distanceM <= 0) return null
  const netAverage = distanceM / movingS
  return activity.max_speed_ms != null && netAverage > activity.max_speed_ms ? null : netAverage
}
