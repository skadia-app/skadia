// Localized labels and formatting for the admin tasks view.
import { ApiError } from '@/api/client'
import { i18n } from '@/i18n/i18n'
import { prepareMessageParams } from '@/lib/messageParams'
import {
  taskApiErrorCode,
  userTaskErrorText,
  type ScheduleTiming,
  type TaskDefinition,
  type TaskRun,
  type TaskSchedule,
} from '@/api/tasks'

/** i18n prefix of a task: dots in the key become underscores. */
export function taskCatalogPrefix(taskKey: string): string {
  return `tasks.catalog.${taskKey.replace(/\./g, '_')}`
}

export function getTaskLabel(taskKey: string): string {
  const key = `${taskCatalogPrefix(taskKey)}.label`
  return i18n.exists(key) ? i18n.t(key) : taskKey
}

export function getTaskDescription(taskKey: string): string | null {
  const key = `${taskCatalogPrefix(taskKey)}.description`
  return i18n.exists(key) ? i18n.t(key) : null
}

/** Where a task's locked timing is configured, when the catalogue says so. */
export function getTaskTimingSource(taskKey: string): string | null {
  const key = `${taskCatalogPrefix(taskKey)}.timingSource`
  return i18n.exists(key) ? i18n.t(key) : null
}

export function getTaskParamLabel(taskKey: string, field: string): string {
  const key = `${taskCatalogPrefix(taskKey)}.params.${field}`
  return i18n.exists(key) ? i18n.t(key) : field
}

export function getTaskParamOptionLabel(taskKey: string, field: string, option: string): string {
  const key = `${taskCatalogPrefix(taskKey)}.paramOptions.${field}.${option}`
  return i18n.exists(key) ? i18n.t(key) : option
}

const TRIGGERS = new Set(['schedule', 'manual', 'retry', 'event', 'start', 'task'])

/**
 * Label of what started a run. A run started by an event is named after the
 * event when `eventKey` (the event of its schedule) has a text of its own,
 * e.g. a map data update; otherwise it is the generic event label.
 */
export function getTriggeredByLabel(triggeredBy: string | null | undefined, eventKey?: string | null): string {
  const value = triggeredBy ?? 'schedule'
  if (value === 'event' && eventKey) {
    const key = `tasks.triggeredBy.events.${eventKey.replace(/\./g, '_')}`
    if (i18n.exists(key)) return i18n.t(key)
  }
  return TRIGGERS.has(value) ? i18n.t(`tasks.triggeredBy.${value}`) : i18n.t('tasks.triggeredBy.unknown')
}

const RUN_STATUSES = new Set(['running', 'completed', 'failed', 'cancelled', 'skipped', 'queued', 'pending'])

export function getRunStatusLabel(status: string | null | undefined): string {
  return status && RUN_STATUSES.has(status) ? i18n.t(`tasks.status.${status}`) : i18n.t('tasks.status.unknown')
}

/** Code (stored as the error and as the message code) of a run that was stopped on request. */
export const CANCELLED_CODE = 'cancelled'

/**
 * Display status of a run: a completed run that skipped its work shows as
 * `skipped`, and a run that was stopped on request (stored as failed with
 * the code `cancelled`) as `cancelled`, not as a failure.
 */
export function runDisplayStatus(
  run: Pick<TaskRun, 'status' | 'skipped'> & Partial<Pick<TaskRun, 'error' | 'message_code'>>,
): string {
  if (run.status === 'completed' && run.skipped) return 'skipped'
  if (run.status === 'failed' && (run.error === CANCELLED_CODE || run.message_code === CANCELLED_CODE)) {
    return 'cancelled'
  }
  return run.status
}

/** Display status of a schedule's last run (see runDisplayStatus); null when it never ran. */
export function scheduleDisplayStatus(
  schedule: Pick<TaskSchedule, 'last_status' | 'last_error'> & { last_message_code?: string | null },
): string | null {
  if (!schedule.last_status) return null
  return runDisplayStatus({
    status: schedule.last_status,
    error: schedule.last_error,
    message_code: schedule.last_message_code,
  })
}

/**
 * Reason of a skipped run: the localized text for a known reason, else the
 * reason as the server wrote it, or nothing when there is none.
 */
export function getSkipReasonText(reason: string | null | undefined): string | null {
  if (!reason) return null
  const key = `tasks.skipReasons.${reason}`
  return i18n.exists(key) ? i18n.t(key) : reason
}

/** Code the engine stores as a schedule's error when it switched the schedule off because its owner may no longer run the task. */
export const OWNER_NOT_PERMITTED_CODE = 'owner_not_permitted'

/**
 * Why the engine switched a schedule off by itself (its owner may no longer
 * run the task), localized; null for a schedule that is on or was switched
 * off otherwise. The code is stored as the schedule's last error, so the
 * error is not a failure of the last run then.
 */
export function getScheduleOffReason(schedule: Pick<TaskSchedule, 'enabled' | 'last_error'>): string | null {
  if (schedule.enabled || schedule.last_error !== OWNER_NOT_PERMITTED_CODE) return null
  return i18n.t(`tasks.messages.${OWNER_NOT_PERMITTED_CODE}`)
}

/**
 * Why the server configuration switches a task off: the localized text for
 * its stable code, else a generic text; the raw configuration is returned
 * separately as a technical detail.
 */
export function getDisabledReason(task: Pick<TaskDefinition, 'disabled_reason' | 'disabled_reason_code'>): {
  text: string
  detail: string | null
} {
  const code = task.disabled_reason_code
  const key = code ? `tasks.disabledReasons.${code}` : ''
  const text = key && i18n.exists(key) ? i18n.t(key) : i18n.t('tasks.disabledReasons.unknown')
  return { text, detail: task.disabled_reason || null }
}

const AREAS_FAILED_CODE = 'geodata.errors.areas_failed'

function messageFromCode(code: string, params?: Record<string, unknown> | null): string | null {
  if (!code) return null
  const prepared = prepareMessageParams(params, code).params
  // Areas failed and the landmark preprocessing as well: one code, the
  // landmarks as a flag, one sentence for both.
  if (code === AREAS_FAILED_CODE && params?.landmarks_failed === true) {
    return i18n.t('geodata.errors.areas_failedLandmarksToo', prepared)
  }
  // Full i18n keys (as written by the job pipelines) first, then the engine's bare codes.
  // The params go to exists as well: a text with plural forms only exists for a count.
  if (code.includes('.') && i18n.exists(code, prepared)) return i18n.t(code, prepared)
  const engineKey = `tasks.messages.${code}`
  if (i18n.exists(engineKey, prepared)) return i18n.t(engineKey, prepared)
  return null
}

/** A run's own message as text, with its untranslated technical detail apart. */
export interface RunMessage {
  text: string
  detail: string | null
}

/**
 * Message codes a run leaves as a note on what it did (files a cleanup
 * kept, a map file that stayed). They never stand for a failure: a failed
 * run with such a note shows its failure, and the note beside it.
 */
export const RUN_NOTE_CODES: ReadonlySet<string> = new Set([
  'geodata.cleanup.skipped_desired',
  'geodata.cleanup.files_kept',
  'geodata.cleanup.intermediate_kept',
  'geodata.cleanup.intermediate_changed',
  'geodata.source_remove.file_kept',
])

/**
 * Message a run left (e.g. files a cleanup kept), localized; null when the
 * run has none or its code has no text. The technical detail (an operating
 * system error) is never part of the text.
 */
export function getRunMessage(run: Pick<TaskRun, 'message_code' | 'params'> | null | undefined): RunMessage | null {
  if (!run?.message_code) return null
  const text = messageFromCode(run.message_code, run.params)
  if (!text) return null
  return { text, detail: prepareMessageParams(run.params, run.message_code).detail }
}

/**
 * Note of a run shown beside its result: any message of a run that did not
 * fail, and a note (RUN_NOTE_CODES) of a failed one, whose message is
 * otherwise its failure.
 */
export function getRunNote(
  run: Pick<TaskRun, 'status' | 'message_code' | 'params'> | null | undefined,
): RunMessage | null {
  if (!run?.message_code) return null
  if (run.status === 'failed' && !RUN_NOTE_CODES.has(run.message_code)) return null
  return getRunMessage(run)
}

/**
 * Failure of a run or schedule from its message code and stored error. The
 * code (no note, see RUN_NOTE_CODES) gives the text; the stored English
 * error is never parsed and only shown as technical detail. Without a code
 * the error is localized when it is an engine code (`interrupted`), else a
 * general text stands with the error as detail.
 */
function failureOf(
  code: string | null | undefined,
  params: Record<string, unknown> | null | undefined,
  error: string | null | undefined,
): RunMessage | null {
  if (code && !RUN_NOTE_CODES.has(code)) {
    const text = messageFromCode(code, params)
    if (text) {
      const detail = prepareMessageParams(params).detail ?? (error && error !== code ? error : null)
      return { text, detail }
    }
  }
  if (!error) return null
  const engine = messageFromCode(error)
  if (engine) return { text: engine, detail: null }
  return { text: i18n.t('tasks.messages.failedWithoutReason'), detail: error }
}

/** Failure of a run: see failureOf. */
export function getFailure(
  run: Pick<TaskRun, 'message_code' | 'params' | 'error'> | null | undefined,
  fallbackError?: string | null,
): RunMessage | null {
  return failureOf(run?.message_code, run?.params, run?.error ?? fallbackError)
}

/**
 * Failure of a schedule's last run: the schedule's own message code first
 * (always present, unlike the run in the loaded history pages), then the
 * run, then the stored error.
 */
export function getScheduleFailure(
  schedule: Pick<TaskSchedule, 'last_message_code' | 'last_params' | 'last_error'>,
  lastRun?: Pick<TaskRun, 'message_code' | 'params' | 'error'> | null,
): RunMessage | null {
  const code = schedule.last_message_code
  if (code && !RUN_NOTE_CODES.has(code) && messageFromCode(code, schedule.last_params)) {
    return failureOf(code, schedule.last_params, schedule.last_error ?? lastRun?.error)
  }
  return getFailure(lastRun, schedule.last_error)
}

function locale(): string {
  return i18n.language || 'de'
}

export interface FormatRunTimeOptions {
  /** Append the viewer's zone, for times shown next to a schedule's own zone. */
  withZone?: boolean
  now?: Date
}

/** Date and time in the viewer's zone; the year only when it is not the current one. */
export function formatRunTime(iso: string | null | undefined, options: FormatRunTimeOptions = {}): string {
  if (!iso) return i18n.t('tasks.empty')
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return i18n.t('tasks.empty')
  const now = options.now ?? new Date()
  return new Intl.DateTimeFormat(locale(), {
    weekday: 'short',
    day: '2-digit',
    month: '2-digit',
    year: d.getFullYear() !== now.getFullYear() ? 'numeric' : undefined,
    hour: '2-digit',
    minute: '2-digit',
    timeZoneName: options.withZone ? 'short' : undefined,
  }).format(d)
}

/**
 * A due time for "at {{time}}" / "on {{time}}" texts in the viewer's zone:
 * the time alone for today, else weekday, date and time. Null for no valid instant.
 */
export function formatDueTime(
  iso: string | null | undefined,
  now: Date = new Date(),
): { time: string; sameDay: boolean } | null {
  if (!iso) return null
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return null
  const sameDay = d.toDateString() === now.toDateString()
  if (!sameDay) return { time: formatRunTime(iso, { now }), sameDay }
  return { time: new Intl.DateTimeFormat(locale(), { hour: '2-digit', minute: '2-digit' }).format(d), sameDay }
}

/** Duration between two instants, `end` defaulting to now. */
export function formatDuration(startIso: string, endIso?: string | null, now: number = Date.now()): string {
  const start = Date.parse(startIso)
  const end = endIso ? Date.parse(endIso) : now
  if (Number.isNaN(start) || Number.isNaN(end)) return i18n.t('tasks.empty')
  const total = Math.max(0, Math.round((end - start) / 1000))
  const hours = Math.floor(total / 3600)
  const minutes = Math.floor((total % 3600) / 60)
  const seconds = total % 60
  if (hours > 0) return i18n.t('tasks.duration.hours', { hours, minutes: String(minutes).padStart(2, '0') })
  if (minutes > 0) return i18n.t('tasks.duration.minutes', { minutes, seconds: String(seconds).padStart(2, '0') })
  return i18n.t('tasks.duration.seconds', { seconds })
}

/** Localized short weekday name for an ISO weekday (1 = Monday). */
export function weekdayName(isoWeekday: number, style: 'short' | 'long' = 'short'): string {
  // 2024-01-01 was a Monday.
  const d = new Date(Date.UTC(2024, 0, isoWeekday))
  return new Intl.DateTimeFormat(locale(), { weekday: style, timeZone: 'UTC' }).format(d)
}

/**
 * Human description of a timing, in the schedule's own zone. `fallbackZone`
 * (the `tasks.timezone` setting) stands in for a timing without a zone, as
 * in the editor.
 */
export function describeTiming(timing: ScheduleTiming, fallbackZone = 'UTC'): string {
  const zone = timing.timezone || fallbackZone
  switch (timing.kind) {
    case 'interval': {
      const secs = timing.interval_seconds ?? 0
      if (secs > 0 && secs % 86400 === 0) return i18n.t('tasks.timing.days', { count: secs / 86400 })
      if (secs > 0 && secs % 3600 === 0) return i18n.t('tasks.timing.hours', { count: secs / 3600 })
      return i18n.t('tasks.timing.minutes', { count: Math.max(1, Math.round(secs / 60)) })
    }
    case 'calendar': {
      const count = timing.every ?? 1
      const time = timing.time ?? ''
      const base =
        timing.frequency === 'weekly'
          ? i18n.t('tasks.timing.weekly', { count, weekday: weekdayName(timing.weekday ?? 1), time, zone })
          : timing.frequency === 'monthly'
            ? i18n.t('tasks.timing.monthly', { count, day: timing.day ?? 1, time, zone })
            : i18n.t('tasks.timing.daily', { count, time, zone })
      if (count > 1 && timing.anchor) {
        return i18n.t('tasks.timing.since', { schedule: base, date: formatDateOnly(timing.anchor) })
      }
      return base
    }
    case 'once': {
      if (!timing.run_at) return i18n.t('tasks.empty')
      const at = new Date(timing.run_at)
      const datetime = new Intl.DateTimeFormat(locale(), {
        day: '2-digit',
        month: '2-digit',
        year: 'numeric',
        hour: '2-digit',
        minute: '2-digit',
        timeZone: zone,
      }).format(at)
      return i18n.t('tasks.timing.once', { datetime, zone })
    }
    case 'event': {
      // A known event has its own text (dots become underscores in the key).
      const key = timing.event_key ? `tasks.timing.events.${timing.event_key.replace(/\./g, '_')}` : ''
      return key && i18n.exists(key) ? i18n.t(key) : i18n.t('tasks.timing.event')
    }
    case 'manual':
      return i18n.t('tasks.timing.manual')
    default:
      return i18n.t('tasks.empty')
  }
}

/** `YYYY-MM-DD` as a localized date (no zone shift). */
export function formatDateOnly(date: string): string {
  const [y, m, d] = date.split('-').map(Number)
  if (!y || !m || !d) return date
  return new Intl.DateTimeFormat(locale(), {
    day: '2-digit',
    month: '2-digit',
    year: 'numeric',
    timeZone: 'UTC',
  }).format(new Date(Date.UTC(y, m - 1, d)))
}

/**
 * Localized text for an error of the admin task API. The server's own
 * message is English and never shown; codes without a text get a generic one.
 */
export function getTaskApiErrorText(err: unknown): string {
  const code = taskApiErrorCode(err)
  if (code && i18n.exists(`tasks.errors.${code}`)) return i18n.t(`tasks.errors.${code}`)
  return i18n.t('tasks.errors.unexpected')
}

/**
 * Localized text for an error of the user schedule API: the text of its own
 * codes (with their count), else the generic task API text.
 */
export function getUserTaskApiErrorText(err: unknown): string {
  const text = userTaskErrorText(err)
  return text ? i18n.t(text.key, text.params) : getTaskApiErrorText(err)
}

/**
 * Localized text for a refused start of a recompute that has a reason of its
 * own: a feature the server lacks (`feature_unavailable`), an invalid or too
 * large selection (400 without a code), or any code with a `tasks.errors`
 * text. Null for an error without one (network failure, server error).
 */
export function getRecomputeStartErrorText(err: unknown): string | null {
  const code = taskApiErrorCode(err)
  if (code && i18n.exists(`tasks.errors.${code}`)) return i18n.t(`tasks.errors.${code}`)
  if (!code && err instanceof ApiError && err.status === 400) return i18n.t('tasks.errors.invalid_selection')
  return null
}

export interface CancelErrorToast {
  type: 'info' | 'error'
  title: string
  message?: string
  /** 0 keeps an error until the admin dismisses it. */
  duration?: number
}

/**
 * Toast for a failed cancel request: a run that already ended is only
 * information; every other failure is an error that stays until dismissed.
 */
export function getCancelErrorToast(err: unknown): CancelErrorToast {
  const code = taskApiErrorCode(err)
  if (code === 'not_running') return { type: 'info', title: i18n.t('tasks.cancel.notRunning') }
  return {
    type: 'error',
    title: code === 'not_cancellable' ? i18n.t('tasks.cancel.notCancellable') : i18n.t('tasks.cancel.failed'),
    message: code === 'not_cancellable' ? undefined : getTaskApiErrorText(err),
    duration: 0,
  }
}
