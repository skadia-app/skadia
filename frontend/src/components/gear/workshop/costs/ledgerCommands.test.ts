import { expect, it } from 'vitest'
import { parseAmount } from './ledgerCommands'

it.each([
  ['12,50', '12.5'],
  ['2000.5', '2000.5'],
  ['2.000,50', '2000.5'],
  ['2,000.50', '2000.5'],
  ['1.234.567', '1234567'],
  ['1 234,56', '1234.56'],
  ['1’234.50', '1234.5'],
  ["1'234", '1234'],
  // A single separator stays a decimal; the field says how it reads it.
  ['2.000', '2'],
])('reads the amount %s as %s', (text, amount) => {
  expect(parseAmount(text)).toBe(amount)
})

it.each(['', '-5', '12.34,5', '1.2.3', '1.000.00', '12 5', 'abc'])('takes %j as no amount', text => {
  expect(parseAmount(text)).toBeUndefined()
})
