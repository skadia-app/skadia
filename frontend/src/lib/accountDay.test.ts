import { describe, expect, it } from 'vitest'
import { dayIn, presetToRange } from './accountDay'

describe('dayIn', () => {
  it('uses the zone of the account, not of the browser', () => {
    const at = new Date('2026-12-08T23:30:00Z')
    expect(dayIn(at, 'Pacific/Kiritimati')).toBe('2026-12-09')
    expect(dayIn(at, 'America/Los_Angeles')).toBe('2026-12-08')
  })
})

describe('presetToRange', () => {
  it.each([
    ['7d', '2026-05-24', '2026-05-31'],
    ['365d', '2025-05-31', '2026-05-31'],
    ['1m', '2026-04-30', '2026-05-31'],
    ['3m', '2026-02-28', '2026-05-31'],
    ['1y', '2025-05-31', '2026-05-31'],
    ['thisMonth', '2026-05-01', '2026-05-31'],
    ['lastMonth', '2026-04-01', '2026-04-30'],
    ['thisYear', '2026-01-01', '2026-12-31'],
    ['ly', '2025-01-01', '2025-12-31'],
    ['all', '0001-01-01', '2026-05-31'],
  ] as const)('%s', (preset, from, to) => {
    expect(presetToRange(preset, '2026-05-31')).toEqual({ from, to })
  })
})
