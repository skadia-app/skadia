// Pure helpers for the schedule editor and the tasks view: form <-> timing
// conversion, validation, time-zone arithmetic and maintenance-window checks.
import type {
  MaintenanceWindow,
  RunNowResponse,
  ScheduleKind,
  ScheduleParams,
  ScheduleTiming,
  TaskDefinition,
  TaskSchedule,
  UpdateTaskScheduleRequest,
} from '@/api/tasks'

export type ScheduleFrequency = 'once' | 'interval' | 'daily' | 'weekly' | 'monthly' | 'manual'

/** Every frequency of the editor, in its order. */
export const SCHEDULE_FREQUENCIES: readonly ScheduleFrequency[] = [
  'once',
  'interval',
  'daily',
  'weekly',
  'monthly',
  'manual',
]

/** Timing kind of a frequency. */
export function frequencyKind(f: ScheduleFrequency): ScheduleKind {
  return f === 'once' || f === 'interval' || f === 'manual' ? f : 'calendar'
}

/**
 * Whether a task that allows `kinds` offers `f`. Every frequency while the
 * definition is unknown or lists no kind, except `manual`: that kind exists
 * only where a task lists it, so an unknown definition does not offer it.
 */
export function frequencyOffered(f: ScheduleFrequency, kinds: readonly ScheduleKind[] | undefined): boolean {
  if (f === 'manual') return Boolean(kinds?.includes('manual'))
  return !kinds || kinds.length === 0 || kinds.includes(frequencyKind(f))
}

/**
 * Frequencies the editor offers for `task`: those of the timing kinds the
 * task allows (`schedule_kinds`), plus `current` so that a schedule always
 * shows its own frequency. Every frequency but `manual` while the definition
 * is unknown; the server then still refuses a kind it does not offer.
 */
export function offeredFrequencies(
  task: Pick<TaskDefinition, 'schedule_kinds'> | undefined,
  current: ScheduleFrequency,
  options: FrequencyOptions = {},
): ScheduleFrequency[] {
  const kinds = task?.schedule_kinds
  const minIntervalS = options.minIntervalS ?? 0
  return SCHEDULE_FREQUENCIES.filter(
    f => f === current || (frequencyOffered(f, kinds) && frequencyMeetsMinInterval(f, minIntervalS)),
  )
}

export interface FrequencyOptions {
  /**
   * Shortest rhythm the server accepts (`min_interval_s` of a task users
   * schedule); leaves out the calendar frequencies whose single step is
   * shorter. Admin schedules have no minimum.
   */
  minIntervalS?: number
}

const DAY_SECONDS = 86400

/** Nominal period of one step of a calendar frequency: a month counts 30 days, as on the server. */
const CALENDAR_STEP_SECONDS: Record<'daily' | 'weekly' | 'monthly', number> = {
  daily: DAY_SECONDS,
  weekly: 7 * DAY_SECONDS,
  monthly: 30 * DAY_SECONDS,
}

/**
 * Whether a frequency with one step (every 1) meets the minimum rhythm.
 * `once` has no rhythm (its spacing is checked by the server), `manual`
 * has none at all and `interval` takes any length, so all three always pass.
 */
function frequencyMeetsMinInterval(f: ScheduleFrequency, minIntervalS: number): boolean {
  if (minIntervalS <= 0 || f === 'once' || f === 'interval' || f === 'manual') return true
  return CALENDAR_STEP_SECONDS[f] >= minIntervalS
}

/**
 * Nominal period of a timing in seconds, as the server computes it: the
 * interval, or the calendar rhythm (every × day, week or 30-day month);
 * 0 for `once`, `event` and `manual`, which have none.
 */
export function timingPeriodSeconds(
  timing: Pick<ScheduleTiming, 'kind' | 'interval_seconds' | 'frequency' | 'every'>,
): number {
  if (timing.kind === 'interval') return timing.interval_seconds ?? 0
  if (timing.kind !== 'calendar' || !timing.frequency) return 0
  return Math.max(timing.every ?? 1, 1) * CALENDAR_STEP_SECONDS[timing.frequency]
}

/**
 * Whether a timing keeps the minimum rhythm: calendar and interval timings
 * need a period of at least `minIntervalS` (daily therefore only every 7
 * days or more for a 7-day minimum); `once`, `event` and `manual` have no
 * rhythm.
 */
export function meetsMinInterval(timing: ScheduleTiming, minIntervalS: number): boolean {
  if (minIntervalS <= 0 || (timing.kind !== 'calendar' && timing.kind !== 'interval')) return true
  return timingPeriodSeconds(timing) >= minIntervalS
}
export type IntervalUnit = 'minutes' | 'hours' | 'days'

export interface ScheduleForm {
  frequency: ScheduleFrequency
  /** Every N days / weeks / months (calendar frequencies). */
  every: number
  /** `YYYY-MM-DD`, required when `every > 1`. */
  anchor: string
  /** `HH:MM` */
  time: string
  /** ISO weekday, 1 = Monday. */
  weekday: number
  day: number
  timezone: string
  intervalValue: number
  intervalUnit: IntervalUnit
  /** `YYYY-MM-DD` and `HH:MM` of a single run, local to `timezone`. */
  onceDate: string
  onceTime: string
}

export type ScheduleFormError =
  | 'time'
  | 'weekday'
  | 'day'
  | 'every'
  | 'anchor'
  | 'timezone'
  | 'interval'
  | 'intervalMin'
  | 'onceDate'
  | 'belowMinInterval'

const UNIT_SECONDS: Record<IntervalUnit, number> = { minutes: 60, hours: 3600, days: 86400 }
const TIME_RE = /^([01]\d|2[0-3]):[0-5]\d$/
const DATE_RE = /^\d{4}-\d{2}-\d{2}$/

export function isValidTimeZone(zone: string): boolean {
  if (!zone) return false
  try {
    new Intl.DateTimeFormat('en-US', { timeZone: zone })
    return true
  } catch {
    return false
  }
}

/** The browser's own name for a zone, so that aliases of one zone compare equal. */
export function canonicalTimeZone(zone: string): string {
  try {
    return new Intl.DateTimeFormat('en-US', { timeZone: zone }).resolvedOptions().timeZone
  } catch {
    return zone
  }
}

/** The browser's time zone, UTC when it has none the scheduler knows. */
export function browserTimeZone(): string {
  try {
    const zone = Intl.DateTimeFormat().resolvedOptions().timeZone
    return zone && isValidTimeZone(zone) ? zone : 'UTC'
  } catch {
    return 'UTC'
  }
}

/** IANA zones offered by the browser, with UTC and the one in use guaranteed to be present. */
export function supportedTimeZones(current?: string): string[] {
  let zones: string[] = []
  try {
    zones = Intl.supportedValuesOf('timeZone')
  } catch {
    zones = []
  }
  if (!zones.includes('UTC')) zones = ['UTC', ...zones]
  return !current || zones.includes(current) ? zones : [current, ...zones]
}

interface ZonedParts {
  year: number
  month: number
  day: number
  hour: number
  minute: number
  second: number
  /** ISO weekday, 1 = Monday. */
  weekday: number
}

const WEEKDAY_INDEX: Record<string, number> = { Mon: 1, Tue: 2, Wed: 3, Thu: 4, Fri: 5, Sat: 6, Sun: 7 }

/** Wall-clock parts of an instant in a zone. */
export function zonedParts(instant: Date, zone: string): ZonedParts {
  const fmt = new Intl.DateTimeFormat('en-US', {
    timeZone: zone,
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
    second: '2-digit',
    weekday: 'short',
    hourCycle: 'h23',
  })
  const parts: Record<string, string> = {}
  for (const p of fmt.formatToParts(instant)) parts[p.type] = p.value
  return {
    year: Number(parts.year),
    month: Number(parts.month),
    day: Number(parts.day),
    hour: Number(parts.hour) % 24,
    minute: Number(parts.minute),
    second: Number(parts.second),
    weekday: WEEKDAY_INDEX[parts.weekday] ?? 1,
  }
}

/** `HH:MM` of an instant in a zone. */
export function zonedTimeOfDay(instant: Date, zone: string): string {
  const p = zonedParts(instant, zone)
  return `${pad2(p.hour)}:${pad2(p.minute)}`
}

/** `YYYY-MM-DD` of an instant in a zone. */
export function zonedDate(instant: Date, zone: string): string {
  const p = zonedParts(instant, zone)
  return `${p.year}-${pad2(p.month)}-${pad2(p.day)}`
}

function zoneOffsetMs(instant: number, zone: string): number {
  const p = zonedParts(new Date(instant), zone)
  const asUTC = Date.UTC(p.year, p.month - 1, p.day, p.hour, p.minute, p.second)
  return asUTC - Math.floor(instant / 1000) * 1000
}

/**
 * Instant of a local wall-clock time in a zone. A time skipped by a DST change
 * resolves to the end of the gap (the first valid instant after it, as the
 * server does); an ambiguous one to its first occurrence.
 */
export function zonedLocalToInstant(date: string, time: string, zone: string): Date {
  const [y, mo, d] = date.split('-').map(Number)
  const [h, mi] = time.split(':').map(Number)
  const wall = Date.UTC(y, mo - 1, d, h, mi)
  // Offsets a day before and after cover both sides of any DST change that
  // night; zones never change twice within two days.
  const offsetBefore = zoneOffsetMs(wall - 86400000, zone)
  const offsetAfter = zoneOffsetMs(wall + 86400000, zone)
  const candidates = [wall - offsetBefore, wall - offsetAfter].sort((a, b) => a - b)
  for (const c of candidates) {
    const at = new Date(c)
    if (zonedDate(at, zone) === date && zonedTimeOfDay(at, zone) === time) return at
  }
  // Skipped by a DST change: the transition lies between the two candidates.
  // Search it to the second; the first instant with the new offset is the
  // end of the gap.
  let [lo, hi] = candidates
  const offsetLo = zoneOffsetMs(lo, zone)
  while (hi - lo > 1000) {
    const mid = Math.floor((lo + (hi - lo) / 2) / 1000) * 1000
    if (zoneOffsetMs(mid, zone) === offsetLo) lo = mid
    else hi = mid
  }
  return new Date(hi)
}

function pad2(n: number): string {
  return String(n).padStart(2, '0')
}

function daysInMonth(year: number, month: number): number {
  return new Date(Date.UTC(year, month, 0)).getUTCDate()
}

/**
 * First day on or after today (in `zone`) that matches the calendar rule:
 * today for daily, the next `weekday` for weekly, the next `day` (clamped to
 * the month's last day) for monthly. Today counts only while `time` (local
 * `HH:MM`, when given) is still ahead, because the server takes only run
 * times after now.
 */
export function nextMatchingDay(
  frequency: 'daily' | 'weekly' | 'monthly',
  weekday: number,
  day: number,
  zone: string,
  now: Date = new Date(),
  time?: string,
): string {
  const today = zonedParts(now, zone)
  const base = Date.UTC(today.year, today.month - 1, today.day)
  const fmt = (ms: number) => new Date(ms).toISOString().slice(0, 10)
  const todayPassed =
    time !== undefined && TIME_RE.test(time) && zonedLocalToInstant(fmt(base), time, zone).getTime() <= now.getTime()
  if (frequency === 'daily') return fmt(base + (todayPassed ? 86400000 : 0))
  if (frequency === 'weekly') {
    let delta = (weekday - today.weekday + 7) % 7
    if (delta === 0 && todayPassed) delta = 7
    return fmt(base + delta * 86400000)
  }
  let year = today.year
  let month = today.month
  for (let i = 0; i < 2; i++) {
    const clamped = Math.min(day, daysInMonth(year, month))
    if (i > 0 || clamped > today.day || (clamped === today.day && !todayPassed)) {
      return `${year}-${pad2(month)}-${pad2(clamped)}`
    }
    month += 1
    if (month > 12) {
      month = 1
      year += 1
    }
  }
  return fmt(base)
}

export function defaultScheduleForm(timezone: string): ScheduleForm {
  return {
    frequency: 'daily',
    every: 1,
    anchor: '',
    time: '03:00',
    weekday: 1,
    day: 1,
    timezone,
    intervalValue: 1,
    intervalUnit: 'hours',
    onceDate: '',
    onceTime: '03:00',
  }
}

/** Form state for an existing timing. `event` timings have no form. */
export function formFromTiming(timing: ScheduleTiming, fallbackZone: string): ScheduleForm {
  const form = defaultScheduleForm(timing.timezone || fallbackZone)
  switch (timing.kind) {
    case 'interval': {
      const secs = timing.interval_seconds ?? 3600
      const unit: IntervalUnit = secs % 86400 === 0 ? 'days' : secs % 3600 === 0 ? 'hours' : 'minutes'
      return {
        ...form,
        frequency: 'interval',
        intervalUnit: unit,
        intervalValue: Math.max(1, Math.round(secs / UNIT_SECONDS[unit])),
      }
    }
    case 'calendar':
      return {
        ...form,
        frequency: timing.frequency ?? 'daily',
        every: timing.every ?? 1,
        anchor: timing.anchor ?? '',
        time: timing.time ?? form.time,
        weekday: timing.weekday ?? form.weekday,
        day: timing.day ?? form.day,
      }
    case 'once': {
      if (!timing.run_at) return { ...form, frequency: 'once' }
      const at = new Date(timing.run_at)
      return {
        ...form,
        frequency: 'once',
        onceDate: zonedDate(at, form.timezone),
        onceTime: zonedTimeOfDay(at, form.timezone),
      }
    }
    case 'manual':
      return { ...form, frequency: 'manual' }
    default:
      return form
  }
}

export type BuildTimingResult = { ok: true; timing: ScheduleTiming } | { ok: false; errors: ScheduleFormError[] }

/**
 * Validate the form and build the API timing object. With `minIntervalS`
 * a calendar or interval rhythm shorter than that fails with
 * `belowMinInterval`.
 */
export function buildTiming(form: ScheduleForm, options: FrequencyOptions = {}): BuildTimingResult {
  const built = buildTimingUnchecked(form)
  if (!built.ok || meetsMinInterval(built.timing, options.minIntervalS ?? 0)) return built
  return { ok: false, errors: ['belowMinInterval'] }
}

function buildTimingUnchecked(form: ScheduleForm): BuildTimingResult {
  // A manual schedule has no timing, so no zone or time to validate.
  if (form.frequency === 'manual') return { ok: true, timing: { kind: 'manual' } }

  const errors: ScheduleFormError[] = []
  if (!isValidTimeZone(form.timezone)) errors.push('timezone')

  if (form.frequency === 'interval') {
    if (!Number.isInteger(form.intervalValue) || form.intervalValue < 1) {
      errors.push('interval')
    } else if (form.intervalValue * UNIT_SECONDS[form.intervalUnit] < 60) {
      errors.push('intervalMin')
    }
    if (errors.length > 0) return { ok: false, errors }
    return {
      ok: true,
      timing: { kind: 'interval', interval_seconds: form.intervalValue * UNIT_SECONDS[form.intervalUnit] },
    }
  }

  if (form.frequency === 'once') {
    if (!DATE_RE.test(form.onceDate)) errors.push('onceDate')
    if (!TIME_RE.test(form.onceTime)) errors.push('time')
    if (errors.length > 0) return { ok: false, errors }
    const at = zonedLocalToInstant(form.onceDate, form.onceTime, form.timezone)
    return { ok: true, timing: { kind: 'once', run_at: at.toISOString(), timezone: form.timezone } }
  }

  if (!TIME_RE.test(form.time)) errors.push('time')
  if (!Number.isInteger(form.every) || form.every < 1 || form.every > 99) errors.push('every')
  if (form.frequency === 'weekly' && !(Number.isInteger(form.weekday) && form.weekday >= 1 && form.weekday <= 7)) {
    errors.push('weekday')
  }
  if (form.frequency === 'monthly' && !(Number.isInteger(form.day) && form.day >= 1 && form.day <= 31)) {
    errors.push('day')
  }
  if (form.every > 1 && !DATE_RE.test(form.anchor)) errors.push('anchor')
  if (errors.length > 0) return { ok: false, errors }

  const timing: ScheduleTiming = {
    kind: 'calendar',
    frequency: form.frequency,
    every: form.every,
    time: form.time,
    timezone: form.timezone,
  }
  if (form.frequency === 'weekly') timing.weekday = form.weekday
  if (form.frequency === 'monthly') timing.day = form.day
  if (form.every > 1) timing.anchor = form.anchor
  return { ok: true, timing }
}

/** Membership of a `HH:MM` time in a window (§ start = end is invalid). */
export function timeInWindow(time: string, window: Pick<MaintenanceWindow, 'start' | 'end'>): boolean {
  const { start, end } = window
  if (start < end) return time >= start && time < end
  if (start > end) return time >= start || time < end
  return false
}

export function isValidWindow(window: Pick<MaintenanceWindow, 'start' | 'end'>): boolean {
  return TIME_RE.test(window.start) && TIME_RE.test(window.end) && window.start !== window.end
}

/** Resource classes whose automatic runs wait for the maintenance window. */
const WINDOW_RESOURCES: readonly string[] = ['geodata', 'offline_map']

/**
 * Whether the maintenance window applies to a task: tasks of class `geodata`
 * or `offline_map` and tasks that request a run of one.
 */
export function windowAppliesToTask(
  task: TaskDefinition | undefined,
  tasksByKey: Map<string, TaskDefinition>,
): boolean {
  if (!task) return false
  if (WINDOW_RESOURCES.includes(task.resource)) return true
  return (task.requests ?? []).some(key => WINDOW_RESOURCES.includes(tasksByKey.get(key)?.resource ?? ''))
}

/**
 * Whether a schedule's run at `instant` would start outside an enabled window.
 * `windowZone` is the zone of the window (`tasks.timezone`).
 */
export function startsOutsideWindow(instant: Date, window: MaintenanceWindow, windowZone: string): boolean {
  if (!window.enabled || !isValidWindow(window)) return false
  return !timeInWindow(zonedTimeOfDay(instant, windowZone), window)
}

export interface ScheduleEditState {
  form: ScheduleForm
  enabled: boolean
  params: ScheduleParams
}

export type BuildPatchResult =
  { ok: true; patch: UpdateTaskScheduleRequest } | { ok: false; errors: ScheduleFormError[] }

/** Whether the editor may change a schedule's timing. */
export function timingEditable(schedule: Pick<TaskSchedule, 'timing_locked' | 'timing'>): boolean {
  return !schedule.timing_locked && schedule.timing.kind !== 'event'
}

/** Current params of a schedule for the task's editable fields, defaults filled in. */
export function initialParams(
  schedule: Pick<TaskSchedule, 'params'>,
  task: TaskDefinition | undefined,
): ScheduleParams {
  const out: ScheduleParams = {}
  for (const field of task?.param_fields ?? []) {
    const current = schedule.params?.[field.key]
    if (current !== undefined) out[field.key] = current
    else if (field.default !== null && field.default !== undefined) out[field.key] = field.default
    else out[field.key] = field.kind === 'bool' ? false : (field.options?.[0] ?? '')
  }
  return out
}

/**
 * PATCH body for the editor state: only what changed, and only what the
 * schedule lets an admin change (no timing when locked, no `enabled` for a
 * required schedule, params limited to the task's `param_fields`). With
 * `minIntervalS` the new timing must keep that rhythm (see buildTiming).
 */
export function buildSchedulePatch(
  schedule: TaskSchedule,
  task: TaskDefinition | undefined,
  state: ScheduleEditState,
  fallbackZone: string,
  options: FrequencyOptions = {},
): BuildPatchResult {
  const patch: UpdateTaskScheduleRequest = {}

  if (timingEditable(schedule)) {
    const built = buildTiming(state.form, options)
    if (!built.ok) return built
    const original = buildTiming(formFromTiming(schedule.timing, fallbackZone))
    if (!original.ok || JSON.stringify(original.timing) !== JSON.stringify(built.timing)) {
      patch.timing = built.timing
    }
  }

  if (!schedule.required && state.enabled !== schedule.enabled) {
    patch.enabled = state.enabled
  }

  const fields = task?.param_fields ?? []
  if (fields.length > 0) {
    const before = initialParams(schedule, task)
    const changed = fields.some(f => before[f.key] !== state.params[f.key])
    if (changed) {
      const params: ScheduleParams = {}
      for (const f of fields) params[f.key] = state.params[f.key]
      patch.params = params
    }
  }

  return { ok: true, patch }
}

/**
 * Instant at which a schedule's next run would start, for the window check:
 * `next_run_at` when the server has one; else, for a running or not yet
 * computed calendar schedule, its time of day today in the schedule's zone,
 * and for a `once` schedule its `run_at`. Interval and event schedules
 * without `next_run_at` have no start to check.
 */
export function scheduleStartInstant(
  schedule: Pick<TaskSchedule, 'next_run_at' | 'timing'>,
  fallbackZone: string,
  now: Date = new Date(),
): Date | null {
  if (schedule.next_run_at) return new Date(schedule.next_run_at)
  const { timing } = schedule
  if (timing.kind === 'once') return timing.run_at ? new Date(timing.run_at) : null
  if (timing.kind !== 'calendar' || !timing.time || !TIME_RE.test(timing.time)) return null
  const zone = timing.timezone && isValidTimeZone(timing.timezone) ? timing.timezone : fallbackZone
  return zonedLocalToInstant(zonedDate(now, zone), timing.time, zone)
}

/** Older servers only accept run-now on enabled schedules. */
export function canRunNow(schedule: TaskSchedule<object>, task: { enabled: boolean } | undefined): boolean {
  return Boolean(task?.enabled && (schedule.run_now_allowed ?? schedule.enabled) && !schedule.run_now_pending)
}

/** What a run-now request answered, with the schedule state it answered for. */
export interface RunNowSnapshot {
  status: RunNowResponse['status']
  runningJobId: string | null
  lastRunAt: string | null
}

/**
 * Use the server's pending state across reloads. On older servers a local
 * hint expires when the running job or the last start changes.
 */
export function pendingRunNowStatus(
  snapshot: RunNowSnapshot | undefined,
  schedule: Pick<TaskSchedule, 'running_job_id' | 'last_run_at' | 'run_now_pending'>,
): RunNowResponse['status'] | undefined {
  if (schedule.run_now_pending !== undefined) {
    if (!schedule.run_now_pending) return undefined
    return schedule.running_job_id ? 'queued_after_current' : 'requested'
  }
  if (!snapshot) return undefined
  if (snapshot.runningJobId !== schedule.running_job_id || snapshot.lastRunAt !== schedule.last_run_at) {
    return undefined
  }
  return snapshot.status
}
