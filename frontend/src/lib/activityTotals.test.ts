import { allCounted } from '@/test/activityCounting'
import { describe, expect, it } from 'vitest'
import { sumActivities } from './activityTotals'

const ride = {
  counting: { ...allCounted, records: false },
  distance_m: 1000,
  moving_time_s: 100,
  elapsed_time_s: 150,
  elevation_gain_m: 10,
}

describe('sumActivities', () => {
  it('leaves out activities excluded from statistics', () => {
    const own = { ...ride, counting: { ...allCounted, totals: false } }
    const inherited = { ...ride, counting_inherited: { totals: ['parent'] } }
    expect(sumActivities([ride, own, inherited, ride])).toEqual({
      count: 2,
      distanceM: 2000,
      durationS: 200,
      elevationM: 20,
    })
  })

  it('adds only the legs of a multisport activity that count', () => {
    const partial = {
      ...ride,
      distance_m: 52000,
      counted_totals: {
        count: 1,
        distance_m: 12000,
        elapsed_time_s: 4440,
        moving_time_s: 3900,
        elevation_gain_m: 50,
      },
    }
    expect(sumActivities([ride, partial])).toEqual({
      count: 2,
      distanceM: 13000,
      durationS: 4000,
      elevationM: 60,
    })
    expect(sumActivities([ride, { ...partial, counted_totals: { count: 0 } }])).toEqual({
      count: 1,
      distanceM: 1000,
      durationS: 100,
      elevationM: 10,
    })
  })

  it('uses the elapsed time without a moving time and counts missing values as zero', () => {
    const entry = { ...ride, moving_time_s: undefined, distance_m: null, elevation_gain_m: null }
    expect(sumActivities([entry])).toEqual({ count: 1, distanceM: 0, durationS: 150, elevationM: 0 })
  })
})
