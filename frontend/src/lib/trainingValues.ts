import type { Activity } from '@/api/types'

/**
 * Which value a view shows where the device and the server both have one. The activity page and both comparison tables
 * read through these, so they never show two different numbers for one activity.
 */

/** The computed load counts in the training load curve, so it goes before the one of the device. None up to zero. */
export function trainingStressScore(activity: Activity): number | null {
  const load = activity.computed_tss ?? activity.tss
  return load != null && load > 0 ? load : null
}

/** The device saw every power sample; the computed value fills in where it delivered none. */
export function normalizedPower(activity: Activity): number | null {
  return activity.normalized_power_w ?? activity.computed_np_w ?? null
}
