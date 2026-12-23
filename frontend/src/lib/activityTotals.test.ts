import { describe, expect, it } from 'vitest'
import { sumActivities } from './activityTotals'

const ride = {
  exclude_from_stats: false,
  distance_m: 1000,
  moving_time_s: 100,
  elapsed_time_s: 150,
  elevation_gain_m: 10,
  tss: 5,
}

describe('sumActivities', () => {
  it('leaves out activities excluded from statistics', () => {
    expect(sumActivities([ride, { ...ride, exclude_from_stats: true }, ride])).toEqual({
      count: 2,
      distanceM: 2000,
      durationS: 200,
      elevationM: 20,
      tss: 10,
    })
  })

  it('uses the elapsed time without a moving time and counts missing values as zero', () => {
    const entry = { ...ride, moving_time_s: undefined, distance_m: null, elevation_gain_m: null, tss: null }
    expect(sumActivities([entry])).toEqual({ count: 1, distanceM: 0, durationS: 150, elevationM: 0, tss: 0 })
  })
})
