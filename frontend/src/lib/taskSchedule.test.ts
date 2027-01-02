import { describe, expect, it } from 'vitest'
import type { TaskDefinition, TaskSchedule } from '@/api/tasks'
import {
  buildSchedulePatch,
  buildTiming,
  canRunNow,
  pendingRunNowStatus,
  defaultScheduleForm,
  formFromTiming,
  frequencyKind,
  frequencyOffered,
  initialParams,
  meetsMinInterval,
  nextMatchingDay,
  offeredFrequencies,
  startsOutsideWindow,
  timeInWindow,
  timingPeriodSeconds,
  windowAppliesToTask,
  zonedLocalToInstant,
} from './taskSchedule'

function task(overrides: Partial<TaskDefinition> = {}): TaskDefinition {
  return {
    key: 'geodata.osm_update',
    job_type: 'geodata.osm_update',
    scope: 'system',
    locality: 'cluster',
    resource: 'geodata',
    requests: ['geodata.osm_update'],
    hidden: false,
    user_schedulable: false,
    min_interval_s: 0,
    enabled: true,
    param_fields: [],
    schedule_kinds: ['once', 'interval', 'calendar'],
    ...overrides,
  }
}

function schedule(overrides: Partial<TaskSchedule> = {}): TaskSchedule {
  return {
    id: 'sched-1',
    task_key: 'geodata.osm_update',
    builtin: true,
    timing_locked: false,
    required: false,
    retired: false,
    label: null,
    params: {},
    timing: { kind: 'calendar', frequency: 'weekly', every: 1, weekday: 1, time: '03:00', timezone: 'UTC' },
    enabled: true,
    next_run_at: null,
    last_run_at: null,
    last_status: null,
    last_error: null,
    last_job_id: null,
    consecutive_failures: 0,
    running_job_id: null,
    rerun_requested: false,
    ...overrides,
  }
}

describe('buildTiming', () => {
  it('builds every N weeks with weekday and anchor', () => {
    const form = {
      ...defaultScheduleForm('Europe/Berlin'),
      frequency: 'weekly' as const,
      every: 2,
      weekday: 2,
      time: '04:30',
      anchor: '2026-12-15',
    }
    expect(buildTiming(form)).toEqual({
      ok: true,
      timing: {
        kind: 'calendar',
        frequency: 'weekly',
        every: 2,
        weekday: 2,
        time: '04:30',
        timezone: 'Europe/Berlin',
        anchor: '2026-12-15',
      },
    })
  })

  it('requires an anchor when every is above 1', () => {
    const form = { ...defaultScheduleForm('UTC'), frequency: 'daily' as const, every: 3, anchor: '' }
    expect(buildTiming(form)).toEqual({ ok: false, errors: ['anchor'] })
  })

  it('builds a monthly day without weekday or anchor', () => {
    const form = { ...defaultScheduleForm('UTC'), frequency: 'monthly' as const, day: 31, time: '05:00' }
    expect(buildTiming(form)).toEqual({
      ok: true,
      timing: { kind: 'calendar', frequency: 'monthly', every: 1, day: 31, time: '05:00', timezone: 'UTC' },
    })
  })

  it('rejects a day outside 1..31 and every outside 1..99', () => {
    const form = { ...defaultScheduleForm('UTC'), frequency: 'monthly' as const, day: 32, every: 100 }
    const res = buildTiming(form)
    expect(res.ok).toBe(false)
    if (!res.ok) expect(res.errors).toEqual(expect.arrayContaining(['day', 'every']))
  })

  it('builds a single run as an instant in the schedule zone', () => {
    const form = {
      ...defaultScheduleForm('Europe/Berlin'),
      frequency: 'once' as const,
      onceDate: '2026-12-24',
      onceTime: '18:00',
    }
    expect(buildTiming(form)).toEqual({
      ok: true,
      timing: { kind: 'once', run_at: '2026-12-24T17:00:00.000Z', timezone: 'Europe/Berlin' },
    })
  })

  it('builds intervals in seconds and enforces one minute', () => {
    const form = { ...defaultScheduleForm('UTC'), frequency: 'interval' as const, intervalValue: 10 }
    expect(buildTiming({ ...form, intervalUnit: 'minutes' })).toEqual({
      ok: true,
      timing: { kind: 'interval', interval_seconds: 600 },
    })
    expect(buildTiming({ ...form, intervalValue: 0 })).toEqual({ ok: false, errors: ['interval'] })
  })

  it('round-trips an existing calendar timing', () => {
    const timing = {
      kind: 'calendar' as const,
      frequency: 'weekly' as const,
      every: 2,
      anchor: '2026-12-01',
      weekday: 2,
      time: '03:00',
      timezone: 'UTC',
    }
    const res = buildTiming(formFromTiming(timing, 'UTC'))
    expect(res).toEqual({ ok: true, timing })
  })
})

describe('zonedLocalToInstant', () => {
  it('takes the first occurrence of an ambiguous time', () => {
    // 2026-10-25 02:30 happens twice in Berlin; the first is CEST (+02:00).
    expect(zonedLocalToInstant('2026-10-25', '02:30', 'Europe/Berlin').toISOString()).toBe('2026-10-25T00:30:00.000Z')
  })

  it('moves a skipped time to the end of the gap', () => {
    // 2026-03-29 02:30 does not exist in Berlin; the gap ends at 03:00 CEST.
    expect(zonedLocalToInstant('2026-03-29', '02:30', 'Europe/Berlin').toISOString()).toBe('2026-03-29T01:00:00.000Z')
    // US gap 2026-03-08 02:00-03:00 in New York ends at 03:00 EDT (07:00Z).
    expect(zonedLocalToInstant('2026-03-08', '02:15', 'America/New_York').toISOString()).toBe(
      '2026-03-08T07:00:00.000Z',
    )
  })

  it('resolves a regular time with the offset of that day', () => {
    expect(zonedLocalToInstant('2026-07-01', '03:00', 'Europe/Berlin').toISOString()).toBe('2026-07-01T01:00:00.000Z')
    expect(zonedLocalToInstant('2026-12-01', '03:00', 'Europe/Berlin').toISOString()).toBe('2026-12-01T02:00:00.000Z')
  })
})

describe('nextMatchingDay', () => {
  const now = new Date('2026-12-08T10:00:00Z') // Tuesday

  it('returns today for daily', () => {
    expect(nextMatchingDay('daily', 1, 1, 'UTC', now)).toBe('2026-12-08')
  })

  it('returns the next matching weekday, today included', () => {
    expect(nextMatchingDay('weekly', 2, 1, 'UTC', now)).toBe('2026-12-08')
    expect(nextMatchingDay('weekly', 1, 1, 'UTC', now)).toBe('2026-12-14')
  })

  it('returns the next matching day of month, clamped', () => {
    expect(nextMatchingDay('monthly', 1, 5, 'UTC', now)).toBe('2027-01-05')
    expect(nextMatchingDay('monthly', 1, 31, 'UTC', now)).toBe('2026-12-31')
    expect(nextMatchingDay('monthly', 1, 31, 'UTC', new Date('2027-02-03T00:00:00Z'))).toBe('2027-02-28')
  })

  it('skips today once the time has passed', () => {
    // now is 10:00 UTC on Tuesday 2026-12-08.
    expect(nextMatchingDay('daily', 1, 1, 'UTC', now, '09:00')).toBe('2026-12-09')
    expect(nextMatchingDay('daily', 1, 1, 'UTC', now, '11:00')).toBe('2026-12-08')
    expect(nextMatchingDay('weekly', 2, 1, 'UTC', now, '10:00')).toBe('2026-12-15')
    expect(nextMatchingDay('weekly', 2, 1, 'UTC', now, '23:00')).toBe('2026-12-08')
    expect(nextMatchingDay('monthly', 1, 8, 'UTC', now, '03:00')).toBe('2027-01-08')
    expect(nextMatchingDay('monthly', 1, 8, 'UTC', now, '12:00')).toBe('2026-12-08')
  })

  it.each([
    ['daily', '2026-10-26'],
    ['weekly', '2026-11-01'],
    ['monthly', '2026-11-25'],
  ] as const)('uses the next %s date after the first occurrence in a repeated hour', (frequency, expected) => {
    // The second 02:15 in Berlin is already after the first 02:30.
    const now = new Date('2026-10-25T01:15:00Z')
    expect(nextMatchingDay(frequency, 7, 25, 'Europe/Berlin', now, '02:30')).toBe(expected)
  })

  it('takes today and the time from the schedule zone near midnight', () => {
    // 23:30 UTC on Tuesday is already 00:30 on Wednesday in Berlin.
    const late = new Date('2026-12-08T23:30:00Z')
    expect(nextMatchingDay('daily', 1, 1, 'Europe/Berlin', late)).toBe('2026-12-09')
    expect(nextMatchingDay('weekly', 3, 1, 'Europe/Berlin', late, '00:15')).toBe('2026-12-16')
    expect(nextMatchingDay('weekly', 3, 1, 'Europe/Berlin', late, '03:00')).toBe('2026-12-09')
    expect(nextMatchingDay('weekly', 2, 1, 'UTC', late, '23:45')).toBe('2026-12-08')
  })
})

describe('maintenance window', () => {
  it('handles windows within a day and across midnight', () => {
    expect(timeInWindow('03:00', { start: '00:00', end: '06:00' })).toBe(true)
    expect(timeInWindow('06:00', { start: '00:00', end: '06:00' })).toBe(false)
    expect(timeInWindow('23:30', { start: '22:00', end: '04:00' })).toBe(true)
    expect(timeInWindow('12:00', { start: '22:00', end: '04:00' })).toBe(false)
  })

  it('checks a run instant in the window zone', () => {
    const win = { enabled: true, start: '00:00', end: '06:00' }
    // 04:00 UTC is 05:00 in Berlin (inside), 23:00 UTC is 00:00 next day in Berlin (inside).
    expect(startsOutsideWindow(new Date('2026-12-14T04:00:00Z'), win, 'Europe/Berlin')).toBe(false)
    expect(startsOutsideWindow(new Date('2026-12-14T12:00:00Z'), win, 'Europe/Berlin')).toBe(true)
    expect(startsOutsideWindow(new Date('2026-12-14T12:00:00Z'), { ...win, enabled: false }, 'UTC')).toBe(false)
  })

  it('applies to geodata tasks and tasks that request one', () => {
    const geodata = task()
    const refresh = task({ key: 'geodata.refresh', resource: '', requests: ['geodata.osm_update'] })
    const cleanup = task({ key: 'maintenance.token_cleanup', resource: '', requests: [] })
    const byKey = new Map([geodata, refresh, cleanup].map(t => [t.key, t]))
    expect(windowAppliesToTask(geodata, byKey)).toBe(true)
    expect(windowAppliesToTask(refresh, byKey)).toBe(true)
    expect(windowAppliesToTask(cleanup, byKey)).toBe(false)
  })

  it('applies to the offline map task and to a task that requests it', () => {
    const offline = task({ key: 'geodata.offline_map', resource: 'offline_map', requests: [] })
    const requester = task({ key: 'geodata.offline_refresh', resource: '', requests: ['geodata.offline_map'] })
    const other = task({ key: 'maintenance.token_cleanup', resource: '', requests: [] })
    const byKey = new Map([offline, requester, other].map(t => [t.key, t]))
    expect(windowAppliesToTask(offline, byKey)).toBe(true)
    expect(windowAppliesToTask(requester, byKey)).toBe(true)
    expect(windowAppliesToTask(other, byKey)).toBe(false)
  })
})

describe('buildSchedulePatch', () => {
  it('sends only the changed timing', () => {
    const s = schedule()
    const form = { ...formFromTiming(s.timing, 'UTC'), every: 2, anchor: '2026-12-14' }
    const res = buildSchedulePatch(s, task(), { form, enabled: true, params: {} }, 'UTC')
    expect(res).toEqual({
      ok: true,
      patch: {
        timing: {
          kind: 'calendar',
          frequency: 'weekly',
          every: 2,
          weekday: 1,
          time: '03:00',
          timezone: 'UTC',
          anchor: '2026-12-14',
        },
      },
    })
  })

  it('omits timing when locked and enabled when required', () => {
    const s = schedule({ timing_locked: true, required: true, timing: { kind: 'interval', interval_seconds: 600 } })
    const form = { ...formFromTiming(s.timing, 'UTC'), intervalValue: 99 }
    const res = buildSchedulePatch(s, task(), { form, enabled: false, params: {} }, 'UTC')
    expect(res).toEqual({ ok: true, patch: {} })
  })

  it('sends enabled changes and params limited to the declared fields', () => {
    const t = task({
      param_fields: [{ key: 'mode', kind: 'enum', options: ['ask', 'always'], default: 'ask' }],
    })
    const s = schedule({ params: { mode: 'ask', other: 'x' } })
    const form = formFromTiming(s.timing, 'UTC')
    expect(initialParams(s, t)).toEqual({ mode: 'ask' })
    const res = buildSchedulePatch(s, t, { form, enabled: false, params: { mode: 'always' } }, 'UTC')
    expect(res).toEqual({ ok: true, patch: { enabled: false, params: { mode: 'always' } } })
  })

  it('returns form errors instead of a patch', () => {
    const s = schedule()
    const form = { ...formFromTiming(s.timing, 'UTC'), time: '' }
    expect(buildSchedulePatch(s, task(), { form, enabled: true, params: {} }, 'UTC')).toEqual({
      ok: false,
      errors: ['time'],
    })
  })
})

describe('offeredFrequencies', () => {
  it('offers every frequency of once, interval and calendar', () => {
    expect(offeredFrequencies(task(), 'weekly')).toEqual(['once', 'interval', 'daily', 'weekly', 'monthly'])
  })

  it('offers every frequency while the task definition is unknown', () => {
    expect(offeredFrequencies(undefined, 'weekly')).toEqual(['once', 'interval', 'daily', 'weekly', 'monthly'])
  })

  it('offers only the frequencies of the allowed timing kinds', () => {
    expect(offeredFrequencies(task({ schedule_kinds: ['once'] }), 'once')).toEqual(['once'])
    expect(offeredFrequencies(task({ schedule_kinds: ['interval', 'calendar'] }), 'daily')).toEqual([
      'interval',
      'daily',
      'weekly',
      'monthly',
    ])
  })

  it('keeps the frequency a schedule already has', () => {
    expect(offeredFrequencies(task({ schedule_kinds: ['once'] }), 'weekly')).toEqual(['once', 'weekly'])
  })
})

describe('manual frequency', () => {
  const kindsWithManual = task({ schedule_kinds: ['once', 'calendar', 'manual'] })

  it('is offered only where the task lists the manual kind', () => {
    expect(offeredFrequencies(kindsWithManual, 'weekly')).toEqual(['once', 'daily', 'weekly', 'monthly', 'manual'])
    expect(offeredFrequencies(task(), 'weekly')).not.toContain('manual')
    expect(offeredFrequencies(task({ schedule_kinds: ['manual'] }), 'manual')).toEqual(['manual'])
  })

  it('is not offered while the task definition is unknown or lists no kind', () => {
    expect(offeredFrequencies(undefined, 'weekly')).not.toContain('manual')
    expect(offeredFrequencies(task({ schedule_kinds: [] }), 'weekly')).not.toContain('manual')
    expect(frequencyOffered('manual', undefined)).toBe(false)
    expect(frequencyOffered('weekly', undefined)).toBe(true)
  })

  it('stays selectable for a schedule that already is manual', () => {
    expect(offeredFrequencies(task({ schedule_kinds: ['once'] }), 'manual')).toEqual(['once', 'manual'])
  })

  it('ignores the minimum rhythm', () => {
    expect(offeredFrequencies(kindsWithManual, 'weekly', { minIntervalS: 7 * 86400 })).toEqual([
      'once',
      'weekly',
      'monthly',
      'manual',
    ])
    expect(meetsMinInterval({ kind: 'manual' }, 7 * 86400)).toBe(true)
    expect(timingPeriodSeconds({ kind: 'manual' })).toBe(0)
  })

  it('maps to its own timing kind', () => {
    expect(frequencyKind('manual')).toBe('manual')
    expect(frequencyKind('weekly')).toBe('calendar')
  })

  it('builds a timing without zone, time or any other field, even from an invalid form', () => {
    const form = { ...defaultScheduleForm('Not/AZone'), frequency: 'manual' as const, time: '', every: 0 }
    expect(buildTiming(form)).toEqual({ ok: true, timing: { kind: 'manual' } })
    expect(buildTiming(form, { minIntervalS: 7 * 86400 })).toEqual({ ok: true, timing: { kind: 'manual' } })
  })

  it('reads a manual timing back into the form', () => {
    expect(formFromTiming({ kind: 'manual' }, 'UTC').frequency).toBe('manual')
  })

  it('patches a weekly schedule to manual and leaves an unchanged manual schedule alone', () => {
    const weekly = schedule()
    const toManual = { ...formFromTiming(weekly.timing, 'UTC'), frequency: 'manual' as const }
    expect(buildSchedulePatch(weekly, kindsWithManual, { form: toManual, enabled: true, params: {} }, 'UTC')).toEqual({
      ok: true,
      patch: { timing: { kind: 'manual' } },
    })

    const manual = schedule({ timing: { kind: 'manual' } })
    const same = formFromTiming(manual.timing, 'UTC')
    expect(buildSchedulePatch(manual, kindsWithManual, { form: same, enabled: true, params: {} }, 'UTC')).toEqual({
      ok: true,
      patch: {},
    })
  })
})

const WEEK_S = 7 * 86400
const SCHEDULE_FREQUENCIES_ALL = ['once', 'interval', 'daily', 'weekly', 'monthly']

describe('minimum rhythm of user schedules', () => {
  it('offers users of a 7-day task only once, weekly and monthly', () => {
    const userTask = { schedule_kinds: ['once', 'calendar'] as TaskDefinition['schedule_kinds'] }
    expect(offeredFrequencies(userTask, 'weekly', { minIntervalS: WEEK_S })).toEqual(['once', 'weekly', 'monthly'])
  })

  it('keeps the daily frequency of a schedule that already has it', () => {
    const userTask = { schedule_kinds: ['once', 'calendar'] as TaskDefinition['schedule_kinds'] }
    expect(offeredFrequencies(userTask, 'daily', { minIntervalS: WEEK_S })).toEqual([
      'once',
      'daily',
      'weekly',
      'monthly',
    ])
  })

  it('filters nothing without a minimum', () => {
    expect(offeredFrequencies(task(), 'weekly', { minIntervalS: 0 })).toEqual(SCHEDULE_FREQUENCIES_ALL)
  })

  it('computes the nominal period as the server does', () => {
    expect(timingPeriodSeconds({ kind: 'calendar', frequency: 'daily', every: 7 })).toBe(WEEK_S)
    expect(timingPeriodSeconds({ kind: 'calendar', frequency: 'weekly' })).toBe(WEEK_S)
    expect(timingPeriodSeconds({ kind: 'calendar', frequency: 'monthly', every: 2 })).toBe(60 * 86400)
    expect(timingPeriodSeconds({ kind: 'interval', interval_seconds: 3600 })).toBe(3600)
    expect(timingPeriodSeconds({ kind: 'once' })).toBe(0)
    expect(timingPeriodSeconds({ kind: 'event' })).toBe(0)
  })

  it('accepts daily only every 7 days or more, weekly and monthly always', () => {
    const daily = (every: number) => ({ kind: 'calendar' as const, frequency: 'daily' as const, every })
    expect(meetsMinInterval(daily(1), WEEK_S)).toBe(false)
    expect(meetsMinInterval(daily(6), WEEK_S)).toBe(false)
    expect(meetsMinInterval(daily(7), WEEK_S)).toBe(true)
    expect(meetsMinInterval({ kind: 'calendar', frequency: 'weekly', every: 1 }, WEEK_S)).toBe(true)
    expect(meetsMinInterval({ kind: 'calendar', frequency: 'monthly', every: 1 }, WEEK_S)).toBe(true)
    expect(meetsMinInterval({ kind: 'interval', interval_seconds: 86400 }, WEEK_S)).toBe(false)
    expect(meetsMinInterval({ kind: 'once', run_at: '2026-12-20T03:00:00Z' }, WEEK_S)).toBe(true)
    expect(meetsMinInterval(daily(1), 0)).toBe(true)
  })

  it('refuses a form below the minimum and builds one that keeps it', () => {
    const form = { ...defaultScheduleForm('UTC'), frequency: 'daily' as const, every: 3, anchor: '2026-12-10' }
    expect(buildTiming(form, { minIntervalS: WEEK_S })).toEqual({ ok: false, errors: ['belowMinInterval'] })
    expect(buildTiming(form).ok).toBe(true)
    expect(buildTiming({ ...form, every: 7 }, { minIntervalS: WEEK_S }).ok).toBe(true)
    expect(buildTiming({ ...form, frequency: 'weekly', every: 1 }, { minIntervalS: WEEK_S }).ok).toBe(true)
  })

  it('reports form errors before the minimum', () => {
    const form = { ...defaultScheduleForm('UTC'), frequency: 'daily' as const, time: '' }
    expect(buildTiming(form, { minIntervalS: WEEK_S })).toEqual({ ok: false, errors: ['time'] })
  })

  it('checks the minimum when a schedule patch changes the timing', () => {
    const s = schedule()
    const form = { ...formFromTiming(s.timing, 'UTC'), frequency: 'daily' as const, every: 1 }
    expect(buildSchedulePatch(s, task(), { form, enabled: true, params: {} }, 'UTC', { minIntervalS: WEEK_S })).toEqual(
      { ok: false, errors: ['belowMinInterval'] },
    )
  })
})

describe('Run now availability', () => {
  it('uses the server decision and falls back to the switch on older servers', () => {
    expect(canRunNow(schedule(), task())).toBe(true)
    expect(canRunNow(schedule({ enabled: false }), task())).toBe(false)
    const off = schedule({ enabled: false, run_now_allowed: true })
    expect(canRunNow(off, task())).toBe(true)
    expect(canRunNow(off, task({ enabled: false }))).toBe(false)
    expect(canRunNow(schedule({ run_now_allowed: false }), task())).toBe(false)
  })

  it('prefers the server queue over the local request', () => {
    const hint = { status: 'requested' as const, runningJobId: null, lastRunAt: null }
    expect(pendingRunNowStatus(hint, schedule())).toBe('requested')
    expect(pendingRunNowStatus(hint, schedule({ run_now_pending: false }))).toBeUndefined()
    const queued = schedule({ running_job_id: 'running', run_now_pending: true })
    expect(pendingRunNowStatus(undefined, queued)).toBe('queued_after_current')
    expect(canRunNow(queued, task())).toBe(false)
  })
})
