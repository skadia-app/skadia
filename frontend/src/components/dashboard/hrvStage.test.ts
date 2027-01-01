import { describe, expect, it } from 'vitest'
import { hrvStage } from './hrvStage'

const limits = { low_upper_ms: 49, balanced_lower_ms: 55, balanced_upper_ms: 67 }

describe('hrvStage', () => {
  it.each([
    [10, 0, 0],
    [49, 0, 1],
    [49.4, 0, 1],
    [52, 1, 0.5],
    [54.6, 2, 0],
    [61, 2, 0.5],
    [67, 2, 1],
    [67.4, 2, 1],
    [73, 3, 0.5],
    [200, 3, 1],
  ])('puts %d ms on level %d at %d', (mean, level, position) => {
    expect(hrvStage(mean, limits)).toEqual({ level, position })
  })

  it('prefers the normal range where rounded limits coincide', () => {
    const narrow = { low_upper_ms: 54.6, balanced_lower_ms: 55.1, balanced_upper_ms: 55.3 }
    expect(hrvStage(55, narrow)).toEqual({ level: 2, position: 0.5 })
    expect(hrvStage(60, narrow)).toEqual({ level: 3, position: 0.5 })
  })
})
