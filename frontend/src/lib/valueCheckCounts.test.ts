import { describe, expect, it } from 'vitest'

import type { ValueCheckJobCounts, ValueMetricCounts } from '@/api/valueCheck'
import { canStartValueCheck, valueCheckCountLines } from './valueCheckCounts'

const NONE: ValueMetricCounts = { auto: 0, device_rule: 0, hints: 0, new_hints: 0, removals: 0 }

function counts(changed: number, activities: Partial<ValueMetricCounts> = {}): ValueCheckJobCounts {
  return { dry_run: true, processed: 10, changed, errors: 0, activities: { ...NONE, ...activities } }
}

describe('value re-check counts', () => {
  it('lists the non-zero lines: total, its parts indented, resets, new hints, the hint state muted', () => {
    const lines = valueCheckCountLines(counts(6, { device_rule: 2, auto: 3, removals: 1, new_hints: 4, hints: 7 }))
    expect(lines).toEqual([
      { key: 'changed', count: 6, indent: false, muted: false },
      { key: 'deviceRule', count: 2, indent: true, muted: false },
      { key: 'auto', count: 3, indent: true, muted: false },
      { key: 'removals', count: 1, indent: false, muted: false },
      { key: 'newHints', count: 4, indent: false, muted: false },
      { key: 'hints', count: 7, indent: false, muted: true },
    ])
    expect(valueCheckCountLines(counts(0))).toEqual([])
  })

  it('offers the start on any change count, never on the hint state alone', () => {
    expect(canStartValueCheck(null)).toBe(false)
    expect(canStartValueCheck(counts(0))).toBe(false)
    expect(canStartValueCheck(counts(0, { hints: 5 }))).toBe(false)
    expect(canStartValueCheck(counts(1))).toBe(true)
    for (const field of ['device_rule', 'auto', 'removals', 'new_hints'] as const) {
      expect(canStartValueCheck(counts(0, { [field]: 1 }))).toBe(true)
    }
  })
})
