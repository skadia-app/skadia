import { describe, it, expect } from 'vitest'
import { getNetActivityTotals, getNetAverageSpeedMs } from './netActivityTotals'
import type { Activity } from '@/api/types'

function makeActivity(overrides: Partial<Activity> = {}): Activity {
  return {
    id: 'test-id',
    user_id: 'user-1',
    title: 'Test',
    sport_type: 'cycling',
    started_at: '2024-01-01T10:00:00Z',
    elapsed_time_s: 3600,
    has_gps: false,
    is_virtual: false,
    tags: [],
    ...overrides,
  } as Activity
}

describe('getNetActivityTotals', () => {
  it('returns unmodified values when activity has no lifts', () => {
    const activity = makeActivity({
      distance_m: 10000,
      elevation_gain_m: 500,
      elevation_loss_m: 400,
    })
    const result = getNetActivityTotals(activity)
    expect(result.distanceM).toBe(10000)
    expect(result.elevationGainM).toBe(500)
    expect(result.elevationLossM).toBe(400)
  })

  it('returns unmodified values when exclude_lift_subtraction is true', () => {
    const activity = makeActivity({
      distance_m: 10000,
      elevation_gain_m: 500,
      elevation_loss_m: 400,
      lift_distance_m: 2000,
      lift_ascent_m: 300,
      lift_descent_m: 200,
      exclude_lift_subtraction: true,
    })
    const result = getNetActivityTotals(activity)
    expect(result.distanceM).toBe(10000)
    expect(result.elevationGainM).toBe(500)
    expect(result.elevationLossM).toBe(400)
  })

  it('subtracts lift values when exclude_lift_subtraction is false', () => {
    const activity = makeActivity({
      distance_m: 10000,
      elevation_gain_m: 500,
      elevation_loss_m: 400,
      lift_distance_m: 2000,
      lift_ascent_m: 300,
      lift_descent_m: 200,
      exclude_lift_subtraction: false,
    })
    const result = getNetActivityTotals(activity)
    expect(result.distanceM).toBe(8000)
    expect(result.elevationGainM).toBe(200)
    expect(result.elevationLossM).toBe(200)
  })

  it('subtracts lift values when exclude_lift_subtraction is undefined', () => {
    const activity = makeActivity({
      distance_m: 5000,
      elevation_gain_m: 200,
      elevation_loss_m: 150,
      lift_distance_m: 1000,
      lift_ascent_m: 100,
      lift_descent_m: 80,
    })
    const result = getNetActivityTotals(activity)
    expect(result.distanceM).toBe(4000)
    expect(result.elevationGainM).toBe(100)
    expect(result.elevationLossM).toBe(70)
  })

  it('clamps to zero when lift values exceed activity values (defensive)', () => {
    const activity = makeActivity({
      distance_m: 500,
      elevation_gain_m: 100,
      elevation_loss_m: 80,
      lift_distance_m: 2000,
      lift_ascent_m: 300,
      lift_descent_m: 200,
      exclude_lift_subtraction: false,
    })
    const result = getNetActivityTotals(activity)
    expect(result.distanceM).toBe(0)
    expect(result.elevationGainM).toBe(0)
    expect(result.elevationLossM).toBe(0)
  })

  it('returns zeros when all fields are undefined', () => {
    const activity = makeActivity()
    const result = getNetActivityTotals(activity)
    expect(result.distanceM).toBe(0)
    expect(result.elevationGainM).toBe(0)
    expect(result.elevationLossM).toBe(0)
  })
})

describe('getNetAverageSpeedMs', () => {
  const skiDay = {
    distance_m: 30_000,
    avg_speed_ms: 3,
    moving_time_s: 10_000,
    lift_count: 5,
    lift_distance_m: 12_000,
    lift_duration_s: 6000,
    lift_moving_time_s: 4000,
  }

  it('divides the net distance by the moving time outside lifts', () => {
    expect(getNetAverageSpeedMs(makeActivity(skiDay))).toBe(3)
    expect(getNetAverageSpeedMs(makeActivity({ ...skiDay, lift_distance_m: 9000 }))).toBe(3.5)
  })

  it('keeps the average of the recording without lifts or when the activity counts them', () => {
    expect(getNetAverageSpeedMs(makeActivity({ avg_speed_ms: 4, distance_m: 100, moving_time_s: 10 }))).toBe(4)
    expect(getNetAverageSpeedMs(makeActivity({ ...skiDay, avg_speed_ms: 2, exclude_lift_subtraction: true }))).toBe(2)
    expect(getNetAverageSpeedMs(makeActivity({ ...skiDay, avg_speed_ms: undefined }))).toBeNull()
  })

  it('is unknown when the moving time outside lifts is', () => {
    expect(getNetAverageSpeedMs(makeActivity({ ...skiDay, lift_moving_time_s: undefined }))).toBeNull()
    expect(getNetAverageSpeedMs(makeActivity({ ...skiDay, moving_time_s: undefined }))).toBeNull()
    expect(getNetAverageSpeedMs(makeActivity({ ...skiDay, lift_moving_time_s: 10_000 }))).toBeNull()
  })

  it('is unknown above the maximum speed', () => {
    expect(getNetAverageSpeedMs(makeActivity({ ...skiDay, max_speed_ms: 20 }))).toBe(3)
    expect(getNetAverageSpeedMs(makeActivity({ ...skiDay, max_speed_ms: 3 }))).toBe(3)
    expect(getNetAverageSpeedMs(makeActivity({ ...skiDay, max_speed_ms: 20, lift_moving_time_s: 9500 }))).toBeNull()
  })
})
