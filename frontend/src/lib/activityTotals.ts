import type { Activity } from '@/api/types'

export interface ActivityTotals {
  count: number
  distanceM: number
  durationS: number
  elevationM: number
}

type Summed = Pick<
  Activity,
  'exclude_from_stats' | 'counted_totals' | 'distance_m' | 'moving_time_s' | 'elapsed_time_s' | 'elevation_gain_m'
>

/**
 * Totals of listed activities. Those excluded from statistics are left out, as
 * in the totals the server calculates; the list still shows them. A multisport
 * activity adds only the legs that count.
 */
export function sumActivities(activities: readonly Summed[]): ActivityTotals {
  const totals: ActivityTotals = { count: 0, distanceM: 0, durationS: 0, elevationM: 0 }
  for (const a of activities) {
    if (a.exclude_from_stats) continue
    const counted = a.counted_totals ?? a
    totals.count += a.counted_totals?.count ?? 1
    totals.distanceM += counted.distance_m ?? 0
    totals.durationS += counted.moving_time_s ?? counted.elapsed_time_s ?? 0
    totals.elevationM += counted.elevation_gain_m ?? 0
  }
  return totals
}
