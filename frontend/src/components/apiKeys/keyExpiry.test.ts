import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { dateInputInDays, keyExpiryDays } from './keyExpiry'

describe('keyExpiryDays', () => {
  beforeEach(() => vi.useFakeTimers({ now: new Date(2027, 0, 15, 22, 30) }))
  afterEach(() => vi.useRealTimers())

  it('returns the days of a fixed option and null without expiry', () => {
    expect(keyExpiryDays({ option: '90', customDate: '' })).toBe(90)
    expect(keyExpiryDays({ option: 'never', customDate: '2027-02-01' })).toBeNull()
  })

  it('counts calendar days up to the chosen date', () => {
    expect(keyExpiryDays({ option: 'custom', customDate: '2027-01-16' })).toBe(1)
    expect(keyExpiryDays({ option: 'custom', customDate: '2027-07-15' })).toBe(181)
    expect(keyExpiryDays({ option: 'custom', customDate: dateInputInDays(3650) })).toBe(3650)
  })

  it.each(['', '2027-01-15', '2026-12-01', '2037-01-14'])('rejects the date "%s"', customDate => {
    expect(keyExpiryDays({ option: 'custom', customDate })).toBeUndefined()
  })
})
