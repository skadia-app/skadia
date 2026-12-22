import { describe, expect, it } from 'vitest'
import { parseDecimalInput } from './decimalInput'

describe('parseDecimalInput', () => {
  it('parses comma and point decimals and a typographic minus', () => {
    expect(parseDecimalInput('11,30')).toBe(11.3)
    expect(parseDecimalInput(' 11.3 ')).toBe(11.3)
    expect(parseDecimalInput('-5')).toBe(-5)
    expect(parseDecimalInput('−5,5')).toBe(-5.5)
    expect(parseDecimalInput(',5')).toBe(0.5)
  })

  it('rejects anything that is not a plain number', () => {
    for (const s of ['', 'abc', '1,2,3', '1.000,5', '1e3', '--1', '11°']) {
      expect(parseDecimalInput(s)).toBeNull()
    }
  })
})
