import { describe, expect, it } from 'vitest'
import { ambiguousDecimal, decimalPattern, parseDecimal, parseDecimalInput, signedDecimalPattern } from './decimalInput'

it('reads both decimal separators and rejects everything else', () => {
  expect(parseDecimal('1,5')).toBe(1.5)
  expect(parseDecimal(' 1.5 ')).toBe(1.5)
  expect(parseDecimal(',5')).toBe(0.5)
  expect(parseDecimal('2,')).toBe(2)
  expect(parseDecimal('12')).toBe(12)
  for (const text of ['', '-1', '1.234,5', '1,2,3', 'abc', '1e3', undefined]) expect(parseDecimal(text)).toBeNaN()
})

it('validates the same inputs in the field pattern', () => {
  const pattern = new RegExp(`^(?:${decimalPattern})$`, 'v')
  expect(['1,5', '1.5', ',5', '12'].every(text => pattern.test(text))).toBe(true)
  expect(['-1', '1.234,5', 'abc'].some(text => pattern.test(text))).toBe(false)
})

it('compiles the signed field pattern the way browsers do', () => {
  const pattern = new RegExp(`^(?:${signedDecimalPattern})$`, 'v')
  expect(['-1,5', '−2', '3.5'].every(text => pattern.test(text))).toBe(true)
  expect(['--1', '1-', 'abc'].some(text => pattern.test(text))).toBe(false)
})

it('flags a separator that may group thousands in the language of the user', () => {
  expect(ambiguousDecimal('1,234', 'en')).toBe(true)
  expect(ambiguousDecimal('1.234', 'de')).toBe(true)
  expect(ambiguousDecimal('12.250', 'fr')).toBe(true)
  // The separator of the language, or one that cannot group thousands, is plainly a decimal.
  for (const [text, language] of [
    ['1.234', 'en'],
    ['1,234', 'de'],
    ['1,5', 'en'],
    ['1.25', 'de'],
    ['1234,567', 'en'],
    ['1234', 'en'],
    [undefined, 'en'],
  ] as const)
    expect(ambiguousDecimal(text, language)).toBe(false)
})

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
