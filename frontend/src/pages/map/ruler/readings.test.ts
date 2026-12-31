import { expect, it } from 'vitest'
import { pointerTotal } from './readings'

const air = { mode: 'air', closed: false } as const
const reading = { total: 250, closed: false }

it('shows the straight-line preview, else the confirmed total', () => {
  expect(pointerTotal(air, 100, { problem: null, reading })).toBe(250)
  expect(pointerTotal(air, 100, null)).toBe(100)
  expect(pointerTotal(air, 100, { problem: 'duplicate', reading: null })).toBe(100)
  expect(pointerTotal({ ...air, mode: 'ways' }, 100, { problem: null, reading })).toBe(100)
  expect(pointerTotal(air, null, null)).toBeNull()
})

it('shows nothing over a target that cannot be placed', () => {
  expect(pointerTotal(air, 100, { problem: 'outside', reading: null })).toBeNull()
})
