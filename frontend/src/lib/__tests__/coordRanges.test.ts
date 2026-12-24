import { describe, it, expect } from 'vitest'
import { rangeLine } from '../coordRanges'

describe('rangeLine', () => {
  const line = ['a', 'b', 'c', 'd']

  it('contains the first and the last point of the range', () => {
    expect(rangeLine(line, { from: 1, to: 2 })).toEqual(['b', 'c'])
  })

  it('ends with the line', () => {
    expect(rangeLine(line, { from: 2, to: 4 })).toEqual(['c', 'd'])
  })

  it('has no line for a single point', () => {
    expect(rangeLine(line, { from: 1, to: 1 })).toBeNull()
    expect(rangeLine(line, { from: 3, to: 4 })).toBeNull()
  })
})
