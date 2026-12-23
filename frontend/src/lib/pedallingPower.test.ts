import { describe, expect, it } from 'vitest'
import type { StreamPoint } from '@/api/types'
import { isPedalled, meanPedallingPower } from './pedallingPower'

function points(...samples: [second: number, watts: number | undefined][]): StreamPoint[] {
  return samples.map(([second, power_w]) => ({
    time: new Date(Date.UTC(2026, 0, 1, 10, 0, second)).toISOString(),
    power_w,
  })) as StreamPoint[]
}

describe('meanPedallingPower', () => {
  it('leaves out coasting and missing samples', () => {
    expect(meanPedallingPower(points([0, 200], [1, 0], [2, undefined], [3, 100]))).toBe(150)
  })

  it('counts several entries of one time once', () => {
    expect(meanPedallingPower(points([0, 200], [0, 200], [1, 100], [2, 0]))).toBe(150)
  })

  it('has no value without coasting', () => {
    expect(meanPedallingPower(points([0, 200], [1, undefined], [2, 100]))).toBeNull()
  })

  it('has no value without power', () => {
    expect(meanPedallingPower([])).toBeNull()
    expect(meanPedallingPower(points([0, 0], [1, undefined]))).toBeNull()
  })
})

describe('isPedalled', () => {
  it.each([
    ['cycling', null, true],
    ['cycling', 'indoor_cycling', true],
    ['fitness_equipment', 'indoor_cycling', true],
    ['cycling', 'hand_cycling', false],
    ['fitness_equipment', 'indoor_rowing', false],
    ['running', null, false],
  ])('%s/%s: %s', (sportType, subType, want) => {
    expect(isPedalled(sportType, subType)).toBe(want)
  })
})
