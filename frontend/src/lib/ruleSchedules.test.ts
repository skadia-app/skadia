import { describe, expect, it } from 'vitest'
import { isRuleTargetSchedule, sameId } from './ruleSchedules'
import type { ScheduleTiming } from '@/api/tasks'

function target(timing: ScheduleTiming, overrides: { interactive?: boolean; retired?: boolean } = {}) {
  return { timing, interactive: false, retired: false, ...overrides }
}

describe('isRuleTargetSchedule', () => {
  it.each(['manual', 'interval', 'calendar'] as const)('accepts a %s schedule', kind => {
    expect(isRuleTargetSchedule(target({ kind }))).toBe(true)
  })

  it.each(['once', 'event'] as const)('refuses a %s schedule', kind => {
    expect(isRuleTargetSchedule(target({ kind }))).toBe(false)
  })

  it('refuses direct starts and retired schedules', () => {
    expect(isRuleTargetSchedule(target({ kind: 'manual' }, { interactive: true }))).toBe(false)
    expect(isRuleTargetSchedule(target({ kind: 'manual' }, { retired: true }))).toBe(false)
  })

  it('accepts a disabled schedule', () => {
    const disabled = { ...target({ kind: 'manual' }), enabled: false }
    expect(isRuleTargetSchedule(disabled)).toBe(true)
  })
})

describe('sameId', () => {
  it('ignores the case of the id', () => {
    expect(sameId('AAAAAAAA-aaaa-4aaa-8aaa-aaaaaaaaaaaa', 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa')).toBe(true)
    expect(sameId('a', 'b')).toBe(false)
  })
})
