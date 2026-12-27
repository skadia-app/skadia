import { expect, it } from 'vitest'
import { metricInput } from '@/lib/gearUsageMetrics'
import { misfittingShare } from './openingShare'

it('accepts a measured boundary as displayed but rejects a distinct entry', () => {
  const miles = metricInput('distance_m', 'imperial')
  const hours = metricInput('moving_time_s', 'metric')
  expect(misfittingShare({ distance_m: 0.1 + 0.2 }, { distance_m: 0.3 })).toBeUndefined()
  expect(misfittingShare({ distance_m: miles.value(miles.text(1609)) }, { distance_m: 1609 })).toBeUndefined()
  expect(misfittingShare({ moving_time_s: hours.value(hours.text(3599)) }, { moving_time_s: 3599 })).toBeUndefined()
  expect(misfittingShare({ moving_time_s: 3599.5 }, { moving_time_s: 3599 })).toBe('moving_time_s')
  expect(misfittingShare({ distance_m: 100000001 }, { distance_m: 100000000 })).toBe('distance_m')
  expect(misfittingShare({ activity_count: 10000001 }, { activity_count: 10000000 })).toBe('activity_count')
})
