// Dialog for editing one task schedule: timing, enabled switch and the
// parameters the task declares. Shows the next three runs from the server.
import { useEffect, useId, useMemo, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { ModalShell } from '@/components/ui/ModalShell'
import Toggle from '@/components/Toggle'
import { useToast } from '@/lib/toast'
import {
  previewTaskSchedule,
  updateTaskSchedule,
  type MaintenanceWindow,
  type ScheduleParams,
  type TaskDefinition,
  type TaskSchedule,
} from '@/api/tasks'
import {
  buildSchedulePatch,
  buildTiming,
  formFromTiming,
  initialParams,
  nextMatchingDay,
  startsOutsideWindow,
  supportedTimeZones,
  timingEditable,
  type ScheduleForm,
  type ScheduleFormError,
  type ScheduleFrequency,
} from '@/lib/taskSchedule'
import {
  formatRunTime,
  getTaskLabel,
  getTaskParamLabel,
  getTaskParamOptionLabel,
  getTaskApiErrorText,
  getTaskTimingSource,
  weekdayName,
} from '@/lib/taskLabels'

const PREVIEW_DEBOUNCE_MS = 400
const FREQUENCIES: ScheduleFrequency[] = ['once', 'interval', 'daily', 'weekly', 'monthly']

const inputClass =
  'rounded-md border border-neutral-300 dark:border-neutral-700 bg-white dark:bg-neutral-900 px-2 py-1 text-sm text-neutral-900 dark:text-neutral-100 disabled:opacity-50'
const labelClass = 'block text-xs font-medium text-neutral-600 dark:text-neutral-400 mb-1'

export interface TaskScheduleEditorProps {
  schedule: TaskSchedule
  task: TaskDefinition | undefined
  /** Default zone for a schedule without one (`tasks.timezone`). */
  defaultZone: string
  /** Maintenance window and its zone; the note shows only when it applies to the task. */
  maintenanceWindow: MaintenanceWindow | null
  windowZone: string
  windowApplies: boolean
  onClose: () => void
  onSaved: (schedule: TaskSchedule) => void
}

type PreviewState = { status: 'idle' | 'loading' | 'error' } | { status: 'ok'; runs: string[] }

export default function TaskScheduleEditor({
  schedule,
  task,
  defaultZone,
  maintenanceWindow,
  windowZone,
  windowApplies,
  onClose,
  onSaved,
}: TaskScheduleEditorProps) {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const idBase = useId()
  const editable = timingEditable(schedule)
  const name = getTaskLabel(schedule.task_key)

  const [form, setForm] = useState<ScheduleForm>(() => formFromTiming(schedule.timing, defaultZone))
  const [anchorTouched, setAnchorTouched] = useState(Boolean(schedule.timing.anchor))
  const [enabled, setEnabled] = useState(schedule.enabled)
  const [params, setParams] = useState<ScheduleParams>(() => initialParams(schedule, task))
  const [showErrors, setShowErrors] = useState(false)
  const [saving, setSaving] = useState(false)
  const [preview, setPreview] = useState<PreviewState>({ status: 'idle' })

  const zones = useMemo(() => {
    const all = supportedTimeZones()
    return all.includes(form.timezone) ? all : [form.timezone, ...all]
  }, [form.timezone])

  const built = useMemo(() => buildTiming(form), [form])
  const errors: ScheduleFormError[] = built.ok ? [] : built.errors
  const timingKey = built.ok ? JSON.stringify(built.timing) : null

  // Debounced preview of the next runs.
  useEffect(() => {
    if (!editable || !timingKey) {
      setPreview({ status: 'idle' })
      return
    }
    let cancelled = false
    setPreview({ status: 'loading' })
    const handle = setTimeout(() => {
      previewTaskSchedule(JSON.parse(timingKey))
        .then(res => {
          if (!cancelled) setPreview({ status: 'ok', runs: (res?.next_runs ?? []).slice(0, 3) })
        })
        .catch(() => {
          if (!cancelled) setPreview({ status: 'error' })
        })
    }, PREVIEW_DEBOUNCE_MS)
    return () => {
      cancelled = true
      clearTimeout(handle)
    }
  }, [editable, timingKey])

  function update(patch: Partial<ScheduleForm>) {
    setForm(prev => {
      const next = { ...prev, ...patch }
      const calendar = next.frequency === 'daily' || next.frequency === 'weekly' || next.frequency === 'monthly'
      // Prefill the start date with the next matching day while the admin has not set one.
      if (calendar && next.every > 1 && (!anchorTouched || !next.anchor)) {
        next.anchor = nextMatchingDay(
          next.frequency as 'daily' | 'weekly' | 'monthly',
          next.weekday,
          next.day,
          next.timezone,
          new Date(),
          next.time,
        )
      }
      return next
    })
  }

  const windowNoteRun =
    windowApplies && maintenanceWindow?.enabled && preview.status === 'ok' && preview.runs.length > 0
      ? preview.runs[0]
      : null
  const showWindowNote =
    windowNoteRun !== null &&
    maintenanceWindow !== null &&
    startsOutsideWindow(new Date(windowNoteRun), maintenanceWindow, windowZone)

  async function handleSave() {
    const result = buildSchedulePatch(schedule, task, { form, enabled, params }, defaultZone)
    if (!result.ok) {
      setShowErrors(true)
      return
    }
    if (Object.keys(result.patch).length === 0) {
      onClose()
      return
    }
    setSaving(true)
    try {
      const saved = await updateTaskSchedule(schedule.id, result.patch)
      addToast({ type: 'success', title: t('tasks.editor.saved') })
      onSaved(saved)
    } catch (err) {
      addToast({
        type: 'error',
        title: t('tasks.editor.saveFailed'),
        message: getTaskApiErrorText(err),
        duration: 0,
      })
    } finally {
      setSaving(false)
    }
  }

  const errorText = (field: ScheduleFormError) =>
    showErrors && errors.includes(field) ? (
      <p role="alert" className="mt-1 text-xs text-red-600 dark:text-red-400">
        {t(`tasks.editor.errors.${field}`)}
      </p>
    ) : null

  const isCalendar = form.frequency === 'daily' || form.frequency === 'weekly' || form.frequency === 'monthly'
  const timingSource = getTaskTimingSource(schedule.task_key)

  return (
    <ModalShell
      onClose={onClose}
      maxWidth="max-w-xl"
      className="w-[92vw] max-h-[90vh] overflow-y-auto"
      ariaLabelledBy={`${idBase}-title`}
    >
      <div className="space-y-5">
        <div id={`${idBase}-title`}>
          <h2 className="text-lg font-medium text-neutral-900 dark:text-neutral-100">{t('tasks.editor.title')}</h2>
          <p className="text-sm text-neutral-500 dark:text-neutral-400">{name}</p>
        </div>

        {editable ? (
          <fieldset className="space-y-4">
            <legend className="sr-only">{t('tasks.editor.frequency')}</legend>
            <div>
              <label htmlFor={`${idBase}-freq`} className={labelClass}>
                {t('tasks.editor.frequency')}
              </label>
              <select
                id={`${idBase}-freq`}
                className={inputClass}
                value={form.frequency}
                onChange={e => update({ frequency: e.target.value as ScheduleFrequency })}
              >
                {FREQUENCIES.map(f => (
                  <option key={f} value={f}>
                    {t(`tasks.editor.frequencies.${f}`)}
                  </option>
                ))}
              </select>
            </div>

            {form.frequency === 'interval' && (
              <div className="flex flex-wrap items-end gap-3">
                <div>
                  <label htmlFor={`${idBase}-ival`} className={labelClass}>
                    {t('tasks.editor.intervalValue')}
                  </label>
                  <input
                    id={`${idBase}-ival`}
                    type="number"
                    min={1}
                    className={`${inputClass} w-24`}
                    value={Number.isNaN(form.intervalValue) ? '' : form.intervalValue}
                    onChange={e => update({ intervalValue: e.target.valueAsNumber })}
                  />
                </div>
                <div>
                  <label htmlFor={`${idBase}-iunit`} className={labelClass}>
                    {t('tasks.editor.intervalUnit')}
                  </label>
                  <select
                    id={`${idBase}-iunit`}
                    className={inputClass}
                    value={form.intervalUnit}
                    onChange={e => update({ intervalUnit: e.target.value as ScheduleForm['intervalUnit'] })}
                  >
                    {(['minutes', 'hours', 'days'] as const).map(u => (
                      <option key={u} value={u}>
                        {t(`tasks.editor.intervalUnits.${u}`)}
                      </option>
                    ))}
                  </select>
                </div>
                <div className="w-full">
                  {errorText('interval')}
                  {errorText('intervalMin')}
                </div>
              </div>
            )}

            {isCalendar && (
              <div className="flex flex-wrap items-end gap-3">
                <div>
                  <label htmlFor={`${idBase}-every`} className={labelClass}>
                    {t('tasks.editor.every')}
                  </label>
                  <div className="flex items-center gap-2">
                    <input
                      id={`${idBase}-every`}
                      type="number"
                      min={1}
                      max={99}
                      className={`${inputClass} w-20`}
                      value={Number.isNaN(form.every) ? '' : form.every}
                      onChange={e => update({ every: e.target.valueAsNumber })}
                    />
                    <span className="text-sm text-neutral-700 dark:text-neutral-300">
                      {t(`tasks.editor.everyUnit.${form.frequency}`, {
                        count: Number.isNaN(form.every) ? 1 : form.every,
                      })}
                    </span>
                  </div>
                  {errorText('every')}
                </div>
                {form.every > 1 && (
                  <div>
                    <label htmlFor={`${idBase}-anchor`} className={labelClass}>
                      {t('tasks.editor.anchor')}
                    </label>
                    <input
                      id={`${idBase}-anchor`}
                      type="date"
                      className={inputClass}
                      value={form.anchor}
                      aria-describedby={`${idBase}-anchor-hint`}
                      onChange={e => {
                        setAnchorTouched(true)
                        setForm(prev => ({ ...prev, anchor: e.target.value }))
                      }}
                    />
                    <p id={`${idBase}-anchor-hint`} className="mt-1 text-xs text-neutral-500 dark:text-neutral-400">
                      {t('tasks.editor.anchorHint')}
                    </p>
                    {errorText('anchor')}
                  </div>
                )}
              </div>
            )}

            {isCalendar && (
              <div className="flex flex-wrap items-end gap-3">
                {form.frequency === 'weekly' && (
                  <div>
                    <label htmlFor={`${idBase}-wd`} className={labelClass}>
                      {t('tasks.editor.weekday')}
                    </label>
                    <select
                      id={`${idBase}-wd`}
                      className={inputClass}
                      value={form.weekday}
                      onChange={e => update({ weekday: Number(e.target.value) })}
                    >
                      {[1, 2, 3, 4, 5, 6, 7].map(d => (
                        <option key={d} value={d}>
                          {weekdayName(d, 'long')}
                        </option>
                      ))}
                    </select>
                    {errorText('weekday')}
                  </div>
                )}
                {form.frequency === 'monthly' && (
                  <div>
                    <label htmlFor={`${idBase}-day`} className={labelClass}>
                      {t('tasks.editor.day')}
                    </label>
                    <input
                      id={`${idBase}-day`}
                      type="number"
                      min={1}
                      max={31}
                      className={`${inputClass} w-20`}
                      value={Number.isNaN(form.day) ? '' : form.day}
                      aria-describedby={`${idBase}-day-hint`}
                      onChange={e => update({ day: e.target.valueAsNumber })}
                    />
                    <p id={`${idBase}-day-hint`} className="mt-1 text-xs text-neutral-500 dark:text-neutral-400">
                      {t('tasks.editor.dayHint')}
                    </p>
                    {errorText('day')}
                  </div>
                )}
                <div>
                  <label htmlFor={`${idBase}-time`} className={labelClass}>
                    {t('tasks.editor.time')}
                  </label>
                  <input
                    id={`${idBase}-time`}
                    type="time"
                    className={inputClass}
                    value={form.time}
                    onChange={e => update({ time: e.target.value })}
                  />
                  {errorText('time')}
                </div>
              </div>
            )}

            {form.frequency === 'once' && (
              <div className="flex flex-wrap items-end gap-3">
                <div>
                  <label htmlFor={`${idBase}-odate`} className={labelClass}>
                    {t('tasks.editor.onceDate')}
                  </label>
                  <input
                    id={`${idBase}-odate`}
                    type="date"
                    className={inputClass}
                    value={form.onceDate}
                    onChange={e => update({ onceDate: e.target.value })}
                  />
                  {errorText('onceDate')}
                </div>
                <div>
                  <label htmlFor={`${idBase}-otime`} className={labelClass}>
                    {t('tasks.editor.time')}
                  </label>
                  <input
                    id={`${idBase}-otime`}
                    type="time"
                    className={inputClass}
                    value={form.onceTime}
                    onChange={e => update({ onceTime: e.target.value })}
                  />
                  {errorText('time')}
                </div>
              </div>
            )}

            {form.frequency !== 'interval' && (
              <div>
                <label htmlFor={`${idBase}-tz`} className={labelClass}>
                  {t('tasks.editor.timezone')}
                </label>
                <select
                  id={`${idBase}-tz`}
                  className={inputClass}
                  value={form.timezone}
                  onChange={e => update({ timezone: e.target.value })}
                >
                  {zones.map(z => (
                    <option key={z} value={z}>
                      {z}
                    </option>
                  ))}
                </select>
                {errorText('timezone')}
              </div>
            )}

            <div aria-live="polite">
              <p className={labelClass}>{t('tasks.editor.preview')}</p>
              {preview.status === 'loading' && (
                <p className="text-sm text-neutral-500 dark:text-neutral-400">{t('tasks.editor.previewLoading')}</p>
              )}
              {preview.status === 'error' && (
                <p className="text-sm text-amber-700 dark:text-amber-400">{t('tasks.editor.previewError')}</p>
              )}
              {preview.status === 'ok' &&
                (preview.runs.length > 0 ? (
                  <ul className="text-sm text-neutral-800 dark:text-neutral-200 space-y-0.5">
                    {preview.runs.map(run => (
                      <li key={run}>{formatRunTime(run, { withZone: true })}</li>
                    ))}
                  </ul>
                ) : (
                  <p className="text-sm text-neutral-500 dark:text-neutral-400">{t('tasks.editor.previewEmpty')}</p>
                ))}
              {showWindowNote && maintenanceWindow && (
                <p className="mt-2 text-sm text-amber-700 dark:text-amber-400">
                  {t('tasks.window.note', { time: maintenanceWindow.start, zone: windowZone })}
                </p>
              )}
            </div>
          </fieldset>
        ) : (
          <p className="rounded-lg bg-neutral-50 dark:bg-neutral-800/50 p-3 text-sm text-neutral-700 dark:text-neutral-300">
            {schedule.timing.kind === 'event'
              ? t('tasks.editor.eventTiming')
              : (timingSource ?? t('tasks.editor.lockedTiming'))}
          </p>
        )}

        {(task?.param_fields ?? []).length > 0 && (
          <fieldset className="space-y-3">
            <legend className="text-sm font-medium text-neutral-900 dark:text-neutral-100">
              {t('tasks.editor.params')}
            </legend>
            {(task?.param_fields ?? []).map(field => {
              const id = `${idBase}-p-${field.key}`
              const label = getTaskParamLabel(schedule.task_key, field.key)
              if (field.kind === 'bool') {
                return (
                  <div key={field.key} className="flex items-center justify-between gap-3">
                    <span id={`${id}-label`} className="text-sm text-neutral-700 dark:text-neutral-300">
                      {label}
                    </span>
                    <Toggle
                      size="sm"
                      checked={params[field.key] === true}
                      onChange={v => setParams(prev => ({ ...prev, [field.key]: v }))}
                      aria-label={label}
                    />
                  </div>
                )
              }
              return (
                <div key={field.key}>
                  <label htmlFor={id} className={labelClass}>
                    {label}
                  </label>
                  <select
                    id={id}
                    className={inputClass}
                    value={String(params[field.key] ?? '')}
                    onChange={e => setParams(prev => ({ ...prev, [field.key]: e.target.value }))}
                  >
                    {(field.options ?? []).map(option => (
                      <option key={option} value={option}>
                        {getTaskParamOptionLabel(schedule.task_key, field.key, option)}
                      </option>
                    ))}
                  </select>
                </div>
              )
            })}
          </fieldset>
        )}

        <div className="space-y-1">
          <div className="flex items-center justify-between gap-3">
            <span className="text-sm text-neutral-700 dark:text-neutral-300">{t('tasks.editor.enabled')}</span>
            <Toggle
              size="sm"
              checked={schedule.required ? true : enabled}
              onChange={setEnabled}
              disabled={schedule.required}
              aria-label={t('tasks.editor.enabled')}
            />
          </div>
          {schedule.required && (
            <p className="text-xs text-neutral-500 dark:text-neutral-400">{t('tasks.editor.requiredHint')}</p>
          )}
        </div>

        <div className="flex justify-end gap-2 pt-2">
          <button
            type="button"
            onClick={onClose}
            className="px-3 py-1.5 rounded-md text-sm font-medium bg-neutral-100 hover:bg-neutral-200 dark:bg-neutral-800 dark:hover:bg-neutral-700 text-neutral-900 dark:text-neutral-100 cursor-pointer"
          >
            {t('tasks.editor.cancel')}
          </button>
          <button
            type="button"
            onClick={handleSave}
            disabled={saving}
            className="px-3 py-1.5 rounded-md text-sm font-medium bg-accent-DEFAULT text-white hover:opacity-90 disabled:opacity-50 cursor-pointer disabled:cursor-not-allowed"
          >
            {t('tasks.editor.save')}
          </button>
        </div>
      </div>
    </ModalShell>
  )
}
