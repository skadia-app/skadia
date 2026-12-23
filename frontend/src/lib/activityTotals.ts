import type { Activity } from '@/api/types'

export interface ActivityTotals {
  count: number
  distanceM: number
  durationS: number
  elevationM: number
  tss: number
}

type Summed = Pick<
  Activity,
  'exclude_from_stats' | 'distance_m' | 'moving_time_s' | 'elapsed_time_s' | 'elevation_gain_m' | 'tss'
>

/**
 * Totals of listed activities. Those excluded from statistics are left out, as
 * in the totals the server calculates; the list still shows them.
 */
export function sumActivities(activities: readonly Summed[]): ActivityTotals {
  const totals: ActivityTotals = { count: 0, distanceM: 0, durationS: 0, elevationM: 0, tss: 0 }
  for (const a of activities) {
    if (a.exclude_from_stats) continue
    totals.count++
    totals.distanceM += a.distance_m ?? 0
    totals.durationS += a.moving_time_s ?? a.elapsed_time_s ?? 0
    totals.elevationM += a.elevation_gain_m ?? 0
    totals.tss += a.tss ?? 0
  }
  return totals
}
