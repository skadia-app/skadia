// Dialog that plans one recompute of the user's activities at a chosen date
// and time (a `once` schedule of the recompute job), with the filter the
// reprocess page has selected.
import { type FormEvent, type ReactNode, useId, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { ModalShell } from '@/components/ui/ModalShell'
import { Spinner } from '@/components/ui/Spinner'
import { useToast } from '@/lib/toast'
import { createUserTaskSchedule, userTaskErrorText, type UserScheduleParams, type UserTaskSchedule } from '@/api/tasks'
import {
  buildTiming,
  defaultScheduleForm,
  isValidTimeZone,
  zonedDate,
  type ScheduleFormError,
} from '@/lib/taskSchedule'
import { formatRunTime, getTaskApiErrorText } from '@/lib/taskLabels'

/** Key of the recompute job users schedule. */
export const RECOMPUTE_TASK_KEY = 'activities.recompute'

/** Query key of the user's own schedules; refreshed after a schedule was planned. */
export const USER_TASK_SCHEDULES_QUERY_KEY = ['user-task-schedules'] as const

const DEFAULT_TIME = '03:00'
const DAY_MS = 86_400_000

const inputClass =
  'rounded-md border border-neutral-300 dark:border-neutral-700 bg-white dark:bg-neutral-900 px-2 py-1 text-sm text-neutral-900 dark:text-neutral-100'
const labelClass = 'block text-xs font-medium text-neutral-600 dark:text-neutral-400 mb-1'

/** The browser's time zone, UTC when it has none the scheduler knows. */
export function browserTimeZone(): string {
  try {
    const zone = Intl.DateTimeFormat().resolvedOptions().timeZone
    return zone && isValidTimeZone(zone) ? zone : 'UTC'
  } catch {
    return 'UTC'
  }
}

export interface PlanRecomputeDialogProps {
  /** Filter and scope the planned run uses (the page's current selection). */
  params: UserScheduleParams
  /** What the run will cover, shown under the description. */
  summary?: ReactNode
  /** Zone the date and time are read in; the browser's by default. */
  timeZone?: string
  onClose: () => void
  onPlanned?: (schedule: UserTaskSchedule) => void
}

type FieldError = Extract<ScheduleFormError, 'onceDate' | 'time'> | 'inPast'

export default function PlanRecomputeDialog({
  params,
  summary,
  timeZone,
  onClose,
  onPlanned,
}: PlanRecomputeDialogProps) {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const queryClient = useQueryClient()
  const idBase = useId()
  const [zone] = useState(() => (timeZone && isValidTimeZone(timeZone) ? timeZone : browserTimeZone()))
  // Tomorrow at night by default: a quiet time that is surely ahead.
  const [date, setDate] = useState(() => zonedDate(new Date(Date.now() + DAY_MS), zone))
  const [time, setTime] = useState(DEFAULT_TIME)
  const [fieldErrors, setFieldErrors] = useState<FieldError[]>([])
  const [serverError, setServerError] = useState<string | null>(null)
  const [saving, setSaving] = useState(false)

  function errorFor(err: unknown): string {
    const text = userTaskErrorText(err)
    return text ? t(text.key, text.params) : getTaskApiErrorText(err)
  }

  async function handleSubmit(e: FormEvent) {
    e.preventDefault()
    setServerError(null)
    const built = buildTiming({ ...defaultScheduleForm(zone), frequency: 'once', onceDate: date, onceTime: time })
    if (!built.ok) {
      setFieldErrors(
        built.errors.filter((x): x is Extract<ScheduleFormError, FieldError> => x === 'onceDate' || x === 'time'),
      )
      return
    }
    const runAt = built.timing.run_at ?? ''
    if (Date.parse(runAt) <= Date.now()) {
      setFieldErrors(['inPast'])
      return
    }
    setFieldErrors([])
    setSaving(true)
    try {
      const schedule = await createUserTaskSchedule({ task_key: RECOMPUTE_TASK_KEY, params, timing: built.timing })
      void queryClient.invalidateQueries({ queryKey: USER_TASK_SCHEDULES_QUERY_KEY })
      addToast({
        type: 'success',
        title: t('workshopOperations.reprocess.planned.title'),
        message: t('workshopOperations.reprocess.planned.onceMessage', {
          time: formatRunTime(runAt),
          page: t('workshopTasks.title'),
        }),
      })
      onPlanned?.(schedule)
      onClose()
    } catch (err) {
      setServerError(errorFor(err))
    } finally {
      setSaving(false)
    }
  }

  const fieldError = (field: FieldError, text: string) =>
    fieldErrors.includes(field) ? (
      <p id={`${idBase}-${field}-error`} role="alert" className="mt-1 text-xs text-red-600 dark:text-red-400">
        {text}
      </p>
    ) : null

  const dateInvalid = fieldErrors.includes('onceDate') || fieldErrors.includes('inPast')
  const timeInvalid = fieldErrors.includes('time')

  return (
    <ModalShell onClose={onClose} maxWidth="max-w-md" className="w-[92vw]" ariaLabelledBy={`${idBase}-title`}>
      <form onSubmit={handleSubmit} noValidate className="space-y-4">
        <div className="space-y-1">
          <h2 id={`${idBase}-title`} className="text-lg font-medium text-neutral-900 dark:text-neutral-100">
            {t('workshopOperations.reprocess.planOnceTitle')}
          </h2>
          <p className="text-sm text-neutral-500 dark:text-neutral-400">
            {t('workshopOperations.reprocess.planDialog.onceDescription')}
          </p>
        </div>
        {summary && <div className="text-sm text-neutral-600 dark:text-neutral-300">{summary}</div>}

        <div className="flex flex-wrap items-start gap-3">
          <div>
            <label htmlFor={`${idBase}-date`} className={labelClass}>
              {t('tasks.editor.onceDate')}
            </label>
            <input
              id={`${idBase}-date`}
              type="date"
              required
              className={inputClass}
              value={date}
              aria-invalid={dateInvalid || undefined}
              aria-describedby={dateInvalid ? `${idBase}-date-error` : undefined}
              onChange={e => setDate(e.target.value)}
            />
            <div id={`${idBase}-date-error`}>
              {fieldError('onceDate', t('tasks.editor.errors.onceDate'))}
              {fieldError('inPast', t('tasks.errors.run_at_in_past'))}
            </div>
          </div>
          <div>
            <label htmlFor={`${idBase}-time`} className={labelClass}>
              {t('tasks.editor.time')}
            </label>
            <input
              id={`${idBase}-time`}
              type="time"
              required
              className={inputClass}
              value={time}
              aria-invalid={timeInvalid || undefined}
              aria-describedby={timeInvalid ? `${idBase}-time-error` : undefined}
              onChange={e => setTime(e.target.value)}
            />
            {fieldError('time', t('tasks.editor.errors.time'))}
          </div>
        </div>
        <p className="text-xs text-neutral-500 dark:text-neutral-400">
          {t('workshopOperations.reprocess.planDialog.zone', { zone })}
        </p>

        {serverError && (
          <p
            role="alert"
            className="rounded-lg border px-3 py-2 text-sm bg-red-50 dark:bg-red-950/30 border-red-200 dark:border-red-800 text-red-800 dark:text-red-200"
          >
            {serverError}
          </p>
        )}

        <div className="flex justify-end gap-2 pt-1">
          <button
            type="button"
            onClick={onClose}
            className="px-3 py-1.5 rounded-lg text-sm border border-neutral-300 dark:border-neutral-600 text-neutral-700 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800 transition-colors cursor-pointer"
          >
            {t('common.cancel')}
          </button>
          <button
            type="submit"
            disabled={saving}
            className="inline-flex items-center gap-2 px-3 py-1.5 rounded-lg text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 disabled:opacity-50 disabled:cursor-not-allowed transition-colors cursor-pointer"
          >
            {saving && <Spinner className="h-3.5 w-3.5" />}
            {t('workshopOperations.reprocess.planDialog.submit')}
          </button>
        </div>
      </form>
    </ModalShell>
  )
}
