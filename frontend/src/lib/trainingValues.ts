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

const PENDING_LOAD_INTERVAL_MS = { min: 10_000, max: 5 * 60_000 }
const pendingSince = new WeakMap<object, number>()

/**
 * `refetchInterval` of a detail query whose view shows the computed load: reads it again until the new one is there.
 * The longer that takes, the rarer: a run over all activities can last for hours. The result changes only with a read,
 * because another one would restart the timer on every render.
 */
export function refetchWhileLoadPending(query: { state: { data?: Activity; dataUpdatedAt: number } }): number | false {
  const { data, dataUpdatedAt } = query.state
  if (!data?.load_recompute_pending) {
    pendingSince.delete(query)
    return false
  }
  const since = pendingSince.get(query) ?? dataUpdatedAt
  pendingSince.set(query, since)
  const { min, max } = PENDING_LOAD_INTERVAL_MS
  return Math.min(max, Math.max(min, (dataUpdatedAt - since) / 4))
}
