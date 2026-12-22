import { describe, expect, it } from 'vitest'
import { cumulativeDistancesM, formatRadius } from './geoUtils'

describe('geo radius formatting', () => {
  it('formats radius with active unit preferences when provided', () => {
    expect(formatRadius(1609.344, { units: 'imperial', locale: 'en-US' })).toBe('1.0 mi')
    expect(formatRadius(250, { units: 'imperial', locale: 'en-US' })).toBe('820 ft')
  })
})

describe('cumulativeDistancesM', () => {
  it('adds up the distances along the line', () => {
    const [start, middle, end] = cumulativeDistancesM([
      [11, 47],
      [11, 47.001],
      [11, 47.003],
    ])
    expect(start).toBe(0)
    expect(middle).toBeCloseTo(111.2, 1)
    expect(end).toBeCloseTo(333.6, 1)
  })

  it('returns nothing for an empty line', () => {
    expect(cumulativeDistancesM([])).toEqual([])
  })
})
