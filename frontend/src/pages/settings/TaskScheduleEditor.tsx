// Dialog for editing one task schedule: timing, enabled switch and the
// parameters the task declares. Shows the next three runs from the server.
// Admins edit any schedule through the admin API; users edit or create their
// own schedules through the user API (`client="user"`), with the task's
// minimum rhythm applied and without the admin-only parameter fields.
import { type ReactNode, useEffect, useId, useMemo, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { ModalShell } from '@/components/ui/ModalShell'
import Toggle from '@/components/Toggle'
import { useToast } from '@/lib/toast'
import {
  adminTaskScheduleClient,
  userTaskErrorText,
  userTaskScheduleClient,
  type MaintenanceWindow,
  type ScheduleParams,
  type TaskDefinition,
  type TaskSchedule,
  type UpdateTaskScheduleRequest,
  type UserScheduleParams,
  type UserTaskInfo,
  type UserTaskSchedule,
} from '@/api/tasks'
import {
  buildSchedulePatch,
  buildTiming,
  defaultScheduleForm,
  formFromTiming,
  frequencyKind,
  frequencyOffered,
  initialParams,
  meetsMinInterval,
  nextMatchingDay,
  offeredFrequencies,
  SCHEDULE_FREQUENCIES,
  startsOutsideWindow,
  supportedTimeZones,
  timingEditable,
  type FrequencyOptions,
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

const inputClass =
  'rounded-md border border-neutral-300 dark:border-neutral-700 bg-white dark:bg-neutral-900 px-2 py-1 text-sm text-neutral-900 dark:text-neutral-100 disabled:opacity-50'
const labelClass = 'block text-xs font-medium text-neutral-600 dark:text-neutral-400 mb-1'

/** A schedule a user is about to create: its task and the params it will run with. */
export interface NewUserSchedule {
  task_key: string
  params: UserScheduleParams
  label?: string
}

interface EditorBaseProps {
  /** Default zone for a schedule without one (`tasks.timezone`, or the user's zone). */
  defaultZone: string
  /** Maintenance window and its zone; the note shows only when it applies to the task. */
  maintenanceWindow?: MaintenanceWindow | null
  windowZone?: string
  windowApplies?: boolean
  /**
   * Frequencies the editor may offer at most, e.g. weekly and monthly for a
   * user's recompute. The schedule's own frequency always stays selectable.
   */
  frequencies?: readonly ScheduleFrequency[]
  /** Heading; defaults to "edit schedule". */
  title?: string
  /**
   * Shown under the task name, e.g. what the new schedule will cover. A
   * function gets the frequency currently chosen, for text that depends on it.
   */
  description?: ReactNode | ((frequency: ScheduleFrequency) => ReactNode)
  /** Extra text of the success toast. */
  savedMessage?: string
  onClose: () => void
}

/** Admin editor of an existing schedule (system or user scope). */
export interface AdminScheduleEditorProps extends EditorBaseProps {
  client?: 'admin'
  schedule: TaskSchedule
  task: TaskDefinition | undefined
  onSaved: (schedule: TaskSchedule) => void
}

/** User editor of one of the user's schedules, or of a new one (`draft`). */
export type UserScheduleEditorProps = EditorBaseProps & {
  client: 'user'
  task: UserTaskInfo | undefined
  onSaved: (schedule: UserTaskSchedule) => void
} & ({ schedule: UserTaskSchedule; draft?: undefined } | { schedule?: undefined; draft: NewUserSchedule })

export type TaskScheduleEditorProps = AdminScheduleEditorProps | UserScheduleEditorProps

type PreviewState = { status: 'idle' | 'loading' | 'error' } | { status: 'ok'; runs: string[] }

/**
 * Frequency a new schedule starts with: the first of `frequencies` (or of
 * all) whose timing kind the task offers and whose rhythm keeps the minimum.
 */
function draftFrequency(
  task: Pick<TaskDefinition, 'schedule_kinds'> | undefined,
  minIntervalS: number,
  frequencies: readonly ScheduleFrequency[] | undefined,
): ScheduleFrequency {
  const pool = frequencies && frequencies.length > 0 ? frequencies : SCHEDULE_FREQUENCIES
  const kinds = task?.schedule_kinds
  const offered = pool.find(f => {
    const kind = frequencyKind(f)
    if (!frequencyOffered(f, kinds)) return false
    return (
      kind !== 'calendar' ||
      meetsMinInterval({ kind, frequency: f as 'daily' | 'weekly' | 'monthly', every: 1 }, minIntervalS)
    )
  })
  return offered ?? pool[0]
}

export default function TaskScheduleEditor(props: TaskScheduleEditorProps) {
  const {
    defaultZone,
    maintenanceWindow = null,
    windowZone = defaultZone,
    windowApplies = false,
    frequencies,
    title,
    description,
    savedMessage,
    onClose,
  } = props
  const { t } = useTranslation()
  const { addToast } = useToast()
  const idBase = useId()
  const schedule = props.schedule
  const draft = props.client === 'user' ? props.draft : undefined
  const taskKey = schedule?.task_key ?? draft?.task_key ?? ''
  const editable = schedule ? timingEditable(schedule) : true
  const name = getTaskLabel(taskKey)
  // Users must keep the task's minimum rhythm; admin schedules have none.
  const minIntervalS = props.client === 'user' ? (props.task?.min_interval_s ?? 0) : 0
  const previewTiming = props.client === 'user' ? userTaskScheduleClient.preview : adminTaskScheduleClient.preview

  const [form, setForm] = useState<ScheduleForm>(() =>
    schedule
      ? formFromTiming(schedule.timing, defaultZone)
      : { ...defaultScheduleForm(defaultZone), frequency: draftFrequency(props.task, minIntervalS, frequencies) },
  )
  const [anchorTouched, setAnchorTouched] = useState(Boolean(schedule?.timing.anchor))
  const [enabled, setEnabled] = useState(schedule?.enabled ?? true)
  const [params, setParams] = useState<ScheduleParams>(() =>
    props.client === 'user' ? {} : initialParams(props.schedule, props.task),
  )
  const [showErrors, setShowErrors] = useState(false)
  const [saving, setSaving] = useState(false)
  const [preview, setPreview] = useState<PreviewState>({ status: 'idle' })

  const zones = useMemo(() => {
    const all = supportedTimeZones()
    return all.includes(form.timezone) ? all : [form.timezone, ...all]
  }, [form.timezone])

  const timingOptions = useMemo<FrequencyOptions>(() => (minIntervalS > 0 ? { minIntervalS } : {}), [minIntervalS])
  const built = useMemo(() => buildTiming(form, timingOptions), [form, timingOptions])
  const errors: ScheduleFormError[] = built.ok ? [] : built.errors
  const timingKey = built.ok ? JSON.stringify(built.timing) : null

  const isManual = form.frequency === 'manual'

  // Debounced preview of the next runs. A manual schedule has none to preview.
  useEffect(() => {
    if (!editable || !timingKey || isManual) {
      setPreview({ status: 'idle' })
      return
    }
    let cancelled = false
    setPreview({ status: 'loading' })
    const handle = setTimeout(() => {
      previewTiming(JSON.parse(timingKey))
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
  }, [editable, timingKey, isManual, previewTiming])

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

  function saveFailedText(err: unknown): string {
    if (props.client === 'user') {
      const text = userTaskErrorText(err)
      if (text) return t(text.key, text.params)
    }
    return getTaskApiErrorText(err)
  }

  /** Saves through the API of the editor's client; null when nothing was sent. */
  async function save(): Promise<'invalid' | 'unchanged' | 'saved'> {
    if (props.client === 'user') {
      if (props.draft) {
        if (!built.ok) return 'invalid'
        const { task_key, params: draftParams, label } = props.draft
        const created = await userTaskScheduleClient.create({
          task_key,
          params: draftParams,
          timing: built.timing,
          ...(label ? { label } : {}),
        })
        props.onSaved(created)
        return 'saved'
      }
      // Users change timing and the enabled switch only; their params stay as planned.
      const result = buildSchedulePatch(
        { ...props.schedule, params: null },
        undefined,
        { form, enabled, params: {} },
        defaultZone,
        timingOptions,
      )
      if (!result.ok) return 'invalid'
      const patch: UpdateTaskScheduleRequest<UserScheduleParams> = {}
      if (result.patch.timing) patch.timing = result.patch.timing
      if (result.patch.enabled !== undefined) patch.enabled = result.patch.enabled
      if (Object.keys(patch).length === 0) return 'unchanged'
      props.onSaved(await userTaskScheduleClient.update(props.schedule.id, patch))
      return 'saved'
    }
    const result = buildSchedulePatch(props.schedule, props.task, { form, enabled, params }, defaultZone)
    if (!result.ok) return 'invalid'
    if (Object.keys(result.patch).length === 0) return 'unchanged'
    props.onSaved(await adminTaskScheduleClient.update(props.schedule.id, result.patch))
    return 'saved'
  }

  async function handleSave() {
    setSaving(true)
    try {
      const outcome = await save()
      if (outcome === 'invalid') {
        setShowErrors(true)
      } else if (outcome === 'unchanged') {
        onClose()
      } else {
        addToast({ type: 'success', title: t('tasks.editor.saved'), message: savedMessage })
      }
    } catch (err) {
      addToast({
        type: 'error',
        title: t('tasks.editor.saveFailed'),
        message: saveFailedText(err),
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

  // Parameter fields are an admin tool; users plan with the params they chose on their page.
  const paramFields = props.client === 'user' ? [] : (props.task?.param_fields ?? [])
  const isCalendar = form.frequency === 'daily' || form.frequency === 'weekly' || form.frequency === 'monthly'
  const timingSource = getTaskTimingSource(taskKey)
  const descriptionNode = typeof description === 'function' ? description(form.frequency) : description

  return (
    <ModalShell
      onClose={onClose}
      maxWidth="max-w-xl"
      className="w-[92vw] max-h-[90vh] overflow-y-auto"
      ariaLabelledBy={`${idBase}-title`}
    >
      <div className="space-y-5">
        <div id={`${idBase}-title`}>
          <h2 className="text-lg font-medium text-neutral-900 dark:text-neutral-100">
            {title ?? t('tasks.editor.title')}
          </h2>
          <p className="text-sm text-neutral-500 dark:text-neutral-400">{name}</p>
        </div>
        {descriptionNode && <div className="text-sm text-neutral-600 dark:text-neutral-300">{descriptionNode}</div>}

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
                {offeredFrequencies(props.task, form.frequency, timingOptions)
                  .filter(f => f === form.frequency || !frequencies || frequencies.includes(f))
                  .map(f => (
                    <option key={f} value={f}>
                      {t(`tasks.editor.frequencies.${f}`)}
                    </option>
                  ))}
              </select>
              {errorText('belowMinInterval')}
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

            {form.frequency !== 'interval' && !isManual && (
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

            {isManual && (
              <p className="text-sm text-neutral-500 dark:text-neutral-400">{t('tasks.editor.manualHint')}</p>
            )}

            {!isManual && (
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
            )}
          </fieldset>
        ) : (
          <p className="rounded-lg bg-neutral-50 dark:bg-neutral-800/50 p-3 text-sm text-neutral-700 dark:text-neutral-300">
            {schedule?.timing.kind === 'event'
              ? t('tasks.editor.eventTiming')
              : (timingSource ?? t('tasks.editor.lockedTiming'))}
          </p>
        )}

        {paramFields.length > 0 && (
          <fieldset className="space-y-3">
            <legend className="text-sm font-medium text-neutral-900 dark:text-neutral-100">
              {t('tasks.editor.params')}
            </legend>
            {paramFields.map(field => {
              const id = `${idBase}-p-${field.key}`
              const label = getTaskParamLabel(taskKey, field.key)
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
                        {getTaskParamOptionLabel(taskKey, field.key, option)}
                      </option>
                    ))}
                  </select>
                </div>
              )
            })}
          </fieldset>
        )}

        {schedule && (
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
        )}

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
