// Admin sub-tab "Aufgaben": system tasks (scheduled tasks, run history,
// database jobs, engine settings and the instances that execute tasks) and
// users' tasks (all users' schedules with their owner, and their runs).
import { useId, useMemo, useState, type ReactNode } from 'react'
import { useInfiniteQuery, useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { AlertTriangle, Ban, Check, ChevronDown, ChevronRight, CircleMinus, RefreshCw, X } from 'lucide-react'
import ConfirmModal from '@/components/ConfirmModal'
import { SettingsSection } from '@/components/ui/SettingsSection'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import Toggle from '@/components/Toggle'
import { useToast } from '@/lib/toast'
import {
  TASK_RUNS_PAGE_SIZE,
  cancelTaskRun,
  fetchTaskDbJobs,
  fetchTaskRuns,
  fetchTaskSchedules,
  fetchTaskSettings,
  fetchTasks,
  fetchTaskWorkers,
  putTaskSettings,
  runTaskScheduleNow,
  taskRunCursor,
  updateTaskSchedule,
  type MaintenanceWindow,
  type RunNowResponse,
  type TaskDefinition,
  type TaskOwner,
  type TaskRun,
  type TaskSchedule,
  type TaskSettings,
  type TaskWorker,
  type UserTaskSchedule,
} from '@/api/tasks'
import {
  describeTiming,
  formatDuration,
  formatRunTime,
  getCancelErrorToast,
  getDisabledReason,
  getFailure,
  getRunNote,
  getRunStatusLabel,
  getScheduleFailure,
  getScheduleOffReason,
  getSkipReasonText,
  getTaskApiErrorText,
  getTaskDescription,
  getTaskLabel,
  getTriggeredByLabel,
  runDisplayStatus,
  scheduleDisplayStatus,
  type RunMessage,
} from '@/lib/taskLabels'
import {
  isValidWindow,
  pendingRunNowStatus,
  scheduleStartInstant,
  type RunNowSnapshot,
  startsOutsideWindow,
  supportedTimeZones,
  windowAppliesToTask,
} from '@/lib/taskSchedule'
import TaskScheduleEditor from './TaskScheduleEditor'

const SCHEDULES_KEY = ['admin-task-schedules'] as const
const RUNS_KEY = ['admin-task-runs'] as const
const USER_SCHEDULES_KEY = ['admin-user-task-schedules'] as const
const DB_JOBS_KEY = ['admin-task-db-jobs'] as const

type TasksView = 'system' | 'user'

const thClass =
  'px-3 py-2 text-left text-xs font-medium uppercase tracking-wide text-neutral-500 dark:text-neutral-400 whitespace-nowrap'
const tdClass = 'px-3 py-2 align-top text-sm text-neutral-800 dark:text-neutral-200'
const buttonClass =
  'px-2.5 py-1 rounded-md text-xs font-medium border border-neutral-300 dark:border-neutral-700 text-neutral-700 dark:text-neutral-200 hover:bg-neutral-100 dark:hover:bg-neutral-800 cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed whitespace-nowrap'
const inputClass =
  'rounded-md border border-neutral-300 dark:border-neutral-700 bg-white dark:bg-neutral-900 px-2 py-1 text-sm text-neutral-900 dark:text-neutral-100'

// ── Status display ───────────────────────────────────────────────────────────

function StatusBadge({ status }: { status: string | null | undefined }) {
  const label = getRunStatusLabel(status)
  const icon =
    status === 'completed' ? (
      <Check size={13} className="text-emerald-600 dark:text-emerald-400" aria-hidden="true" />
    ) : status === 'failed' ? (
      <X size={13} className="text-red-600 dark:text-red-400" aria-hidden="true" />
    ) : status === 'cancelled' ? (
      <Ban size={13} className="text-neutral-500 dark:text-neutral-400" aria-hidden="true" />
    ) : status === 'skipped' ? (
      <CircleMinus size={13} className="text-neutral-500 dark:text-neutral-400" aria-hidden="true" />
    ) : status === 'running' ? (
      <RefreshCw size={13} className="animate-spin text-accent-DEFAULT" aria-hidden="true" />
    ) : null
  return (
    <span className="inline-flex items-center gap-1 font-medium">
      {icon}
      {label}
    </span>
  )
}

/** Note for a task the server configuration switches off, with the raw setting as detail. */
function DisabledByConfigNote({ task }: { task: TaskDefinition }) {
  const { text, detail } = getDisabledReason(task)
  return (
    <div className="text-xs font-normal text-amber-700 dark:text-amber-400">
      {text}
      {detail && (
        <>
          {' '}
          <code className="break-all font-mono">{detail}</code>
        </>
      )}
    </div>
  )
}

/** Failure of a run in its localized text, with the untranslated technical detail as code. */
function FailureNote({ failure }: { failure: RunMessage }) {
  return (
    <div className="mt-0.5 text-xs text-red-700 dark:text-red-400">
      {failure.text}
      {failure.detail && (
        <div>
          <code className="break-all font-mono text-neutral-500 dark:text-neutral-500">{failure.detail}</code>
        </div>
      )}
    </div>
  )
}

/** Note a run left (e.g. files a cleanup kept), with its technical detail as code. */
function RunMessageNote({ message }: { message: RunMessage }) {
  return (
    <div className="mt-0.5 text-xs text-neutral-600 dark:text-neutral-400">
      {message.text}
      {message.detail && (
        <>
          {' '}
          <code className="break-all font-mono text-neutral-500 dark:text-neutral-500">{message.detail}</code>
        </>
      )}
    </div>
  )
}

/** Name an owner goes by: the display name, else the username; `fallback` without an owner. */
function ownerLabel(owner: TaskOwner | null | undefined, fallback: string): string {
  return owner?.display_name?.trim() || owner?.username || fallback
}

/** Owner of a user's schedule or run, with the username below a differing display name. */
function OwnerName({ owner }: { owner: TaskOwner | null | undefined }) {
  const { t } = useTranslation()
  const label = ownerLabel(owner, t('tasks.empty'))
  return (
    <>
      <div>{label}</div>
      {owner && label !== owner.username && (
        <div className="text-xs text-neutral-500 dark:text-neutral-400">{owner.username}</div>
      )}
    </>
  )
}

// ── Scheduled list ───────────────────────────────────────────────────────────

interface ScheduleRowProps {
  schedule: TaskSchedule
  task: TaskDefinition | undefined
  /** The catalogue is loaded and does not know the task (unregistered on this server). */
  unavailable: boolean
  lastRun: TaskRun | undefined
  windowNote: string | null
  fallbackZone: string
  runNowState: RunNowResponse['status'] | undefined
  runNowPending: boolean
  onRunNow: (schedule: TaskSchedule) => void
  onEdit: (schedule: TaskSchedule) => void
}

function ScheduleRow({
  schedule,
  task,
  unavailable,
  lastRun,
  windowNote,
  fallbackZone,
  runNowState,
  runNowPending,
  onRunNow,
  onEdit,
}: ScheduleRowProps) {
  const { t } = useTranslation()
  const name = getTaskLabel(schedule.task_key)
  const description = getTaskDescription(schedule.task_key)
  const running = Boolean(schedule.running_job_id)
  const taskOff = task?.enabled === false
  const lastStatus = scheduleDisplayStatus(schedule)
  // The engine's reason for switching the schedule off is its stored error, not a failure of the last run.
  const offReason = getScheduleOffReason(schedule)
  const failure = lastStatus === 'failed' && !offReason ? getScheduleFailure(schedule, lastRun) : null
  const skipNote = lastStatus === 'skipped' && !offReason ? getSkipReasonText(schedule.last_error) : null
  const note =
    schedule.last_status && (lastStatus === 'completed' || lastStatus === 'failed' || lastStatus === 'cancelled')
      ? getRunNote({
          status: schedule.last_status,
          message_code: schedule.last_message_code ?? null,
          params: schedule.last_params ?? null,
        })
      : null
  const runNowBlocked = !schedule.enabled || taskOff || unavailable

  return (
    <tr className="border-t border-neutral-100 dark:border-neutral-800">
      <th scope="row" className={`${tdClass} text-left font-medium`}>
        <div>{name}</div>
        {schedule.label && (
          <div className="text-xs font-normal text-neutral-500 dark:text-neutral-400">{schedule.label}</div>
        )}
        {description && <div className="text-xs font-normal text-neutral-500 dark:text-neutral-400">{description}</div>}
        {task && taskOff && <DisabledByConfigNote task={task} />}
        {unavailable && (
          <div className="text-xs font-normal text-amber-700 dark:text-amber-400">
            {t('tasks.scheduled.unavailable')}
          </div>
        )}
      </th>
      <td className={tdClass}>
        <div>{describeTiming(schedule.timing, fallbackZone)}</div>
        {windowNote && <div className="mt-0.5 text-xs text-amber-700 dark:text-amber-400">{windowNote}</div>}
      </td>
      <td className={`${tdClass} whitespace-nowrap`}>
        {!schedule.enabled
          ? t('tasks.scheduled.disabled')
          : running
            ? t('tasks.scheduled.running')
            : formatRunTime(schedule.next_run_at)}
        {offReason && (
          <div className="mt-0.5 whitespace-normal text-xs text-neutral-500 dark:text-neutral-400">{offReason}</div>
        )}
      </td>
      <td className={`${tdClass} whitespace-nowrap`}>
        {schedule.last_run_at ? formatRunTime(schedule.last_run_at) : t('tasks.scheduled.never')}
      </td>
      <td className={tdClass}>
        {running ? (
          <StatusBadge status="running" />
        ) : lastStatus ? (
          <StatusBadge status={lastStatus} />
        ) : (
          t('tasks.empty')
        )}
        {failure && <FailureNote failure={failure} />}
        {skipNote && <div className="mt-0.5 text-xs text-neutral-500 dark:text-neutral-400">{skipNote}</div>}
        {note && <RunMessageNote message={note} />}
        {(runNowState || schedule.rerun_requested) && (
          <div className="mt-0.5 text-xs text-neutral-500 dark:text-neutral-400" aria-live="polite">
            {runNowState === 'requested'
              ? t('tasks.runNow.requested')
              : runNowState === 'queued_after_current'
                ? t('tasks.runNow.queued')
                : t('tasks.scheduled.rerunPending')}
          </div>
        )}
      </td>
      <td className={tdClass}>
        <div className="flex flex-wrap gap-1.5">
          <button
            type="button"
            className={buttonClass}
            onClick={() => onRunNow(schedule)}
            disabled={runNowBlocked || runNowPending}
            aria-label={t('tasks.actions.runNowFor', { name })}
          >
            {t('tasks.actions.runNow')}
          </button>
          <button
            type="button"
            className={buttonClass}
            onClick={() => onEdit(schedule)}
            disabled={unavailable}
            aria-label={t('tasks.actions.editFor', { name })}
          >
            {t('tasks.actions.edit')}
          </button>
        </div>
      </td>
    </tr>
  )
}

/** Read-only row of a task that runs locally on every instance and has no schedule. */
function InstanceTaskRow({ task }: { task: TaskDefinition }) {
  const { t } = useTranslation()
  const description = getTaskDescription(task.key)
  const interval = describeTiming({ kind: 'interval', interval_seconds: task.instance_every_s ?? 0 })
  return (
    <tr className="border-t border-neutral-100 dark:border-neutral-800">
      <th scope="row" className={`${tdClass} text-left font-medium`}>
        <div>{getTaskLabel(task.key)}</div>
        {description && <div className="text-xs font-normal text-neutral-500 dark:text-neutral-400">{description}</div>}
        {!task.enabled && <DisabledByConfigNote task={task} />}
      </th>
      <td className={tdClass}>{t('tasks.timing.perInstance', { interval })}</td>
      <td className={`${tdClass} whitespace-nowrap`}>{t('tasks.empty')}</td>
      <td className={`${tdClass} whitespace-nowrap`}>{t('tasks.empty')}</td>
      <td className={`${tdClass} text-xs text-neutral-500 dark:text-neutral-400`}>
        {t('tasks.scheduled.instanceNoHistory')}
      </td>
      <td className={tdClass} />
    </tr>
  )
}

function ScheduleTableHead() {
  const { t } = useTranslation()
  return (
    <thead className="bg-neutral-50 dark:bg-neutral-800/50">
      <tr>
        <th scope="col" className={thClass}>
          {t('tasks.scheduled.columns.name')}
        </th>
        <th scope="col" className={thClass}>
          {t('tasks.scheduled.columns.schedule')}
        </th>
        <th scope="col" className={thClass}>
          {t('tasks.scheduled.columns.nextRun')}
        </th>
        <th scope="col" className={thClass}>
          {t('tasks.scheduled.columns.lastRun')}
        </th>
        <th scope="col" className={thClass}>
          {t('tasks.scheduled.columns.result')}
        </th>
        <th scope="col" className={thClass}>
          {t('tasks.scheduled.columns.actions')}
        </th>
      </tr>
    </thead>
  )
}

function TableFrame({ children }: { children: ReactNode }) {
  return (
    <div className="overflow-x-auto rounded-lg border border-neutral-200 dark:border-neutral-800">
      <table className="min-w-full">{children}</table>
    </div>
  )
}

// ── Run history ──────────────────────────────────────────────────────────────

interface RunCancelProps {
  /** Id of the run whose cancel request is in flight. */
  cancelPending: string | null
  /** Runs whose cancel this view requested, until the server reports it too. */
  cancelRequested: ReadonlySet<string>
  onCancel: (run: TaskRun) => void
}

interface RunHistoryTableProps extends RunCancelProps {
  runs: TaskRun[]
  /** The schedules of the runs, to name the event that started a run. */
  schedules?: readonly Pick<TaskSchedule, 'id' | 'timing'>[]
  /** Adds the owner column for runs of users' tasks. */
  showOwner?: boolean
}

function RunHistoryTable({
  runs,
  schedules = [],
  showOwner = false,
  cancelPending,
  cancelRequested,
  onCancel,
}: RunHistoryTableProps) {
  const { t } = useTranslation()
  const eventKeyBySchedule = useMemo(
    () => new Map(schedules.map(s => [s.id, s.timing.event_key] as const)),
    [schedules],
  )
  return (
    <TableFrame>
      <thead className="bg-neutral-50 dark:bg-neutral-800/50">
        <tr>
          <th scope="col" className={thClass}>
            {t('tasks.history.columns.task')}
          </th>
          {showOwner && (
            <th scope="col" className={thClass}>
              {t('tasks.userTasks.owner')}
            </th>
          )}
          <th scope="col" className={thClass}>
            {t('tasks.history.columns.start')}
          </th>
          <th scope="col" className={thClass}>
            {t('tasks.history.columns.duration')}
          </th>
          <th scope="col" className={thClass}>
            {t('tasks.history.columns.result')}
          </th>
          <th scope="col" className={thClass}>
            {t('tasks.history.columns.trigger')}
          </th>
          <th scope="col" className={thClass}>
            {t('tasks.history.columns.actions')}
          </th>
        </tr>
      </thead>
      <tbody>
        {runs.map(run => {
          const name = getTaskLabel(run.task_key)
          const status = runDisplayStatus(run)
          const failure = status === 'failed' ? getFailure(run) : null
          const skipNote = status === 'skipped' ? getSkipReasonText(run.skip_reason) : null
          const note = status === 'completed' || status === 'failed' || status === 'cancelled' ? getRunNote(run) : null
          const cancelling = run.status === 'running' && (run.cancel_requested || cancelRequested.has(run.id))
          return (
            <tr key={run.id} className="border-t border-neutral-100 dark:border-neutral-800">
              <th scope="row" className={`${tdClass} text-left font-medium`}>
                {name}
              </th>
              {showOwner && (
                <td className={tdClass}>
                  <OwnerName owner={run.owner} />
                </td>
              )}
              <td className={`${tdClass} whitespace-nowrap`}>{formatRunTime(run.started_at)}</td>
              <td className={`${tdClass} whitespace-nowrap`}>{formatDuration(run.started_at, run.finished_at)}</td>
              <td className={tdClass}>
                <StatusBadge status={status} />
                {failure && <FailureNote failure={failure} />}
                {skipNote && <div className="mt-0.5 text-xs text-neutral-500 dark:text-neutral-400">{skipNote}</div>}
                {note && <RunMessageNote message={note} />}
                {cancelling && (
                  <div className="mt-0.5 text-xs text-neutral-500 dark:text-neutral-400">
                    {t('tasks.cancel.requested')}
                  </div>
                )}
              </td>
              <td className={tdClass}>
                {getTriggeredByLabel(
                  run.triggered_by,
                  run.schedule_id ? eventKeyBySchedule.get(run.schedule_id) : null,
                )}
                {run.attempt > 1 && (
                  <div className="text-xs text-neutral-500 dark:text-neutral-400">
                    {t('tasks.history.attempt', { attempt: run.attempt })}
                  </div>
                )}
              </td>
              <td className={tdClass}>
                {run.status === 'running' && run.cancellable && (
                  <button
                    type="button"
                    className={buttonClass}
                    onClick={() => onCancel(run)}
                    disabled={cancelPending === run.id || cancelling}
                    aria-label={
                      showOwner
                        ? t('tasks.userTasks.cancelRunFor', { name, owner: ownerLabel(run.owner, t('tasks.empty')) })
                        : t('tasks.actions.cancelRunFor', { name })
                    }
                  >
                    {t('tasks.actions.cancelRun')}
                  </button>
                )}
              </td>
            </tr>
          )
        })}
      </tbody>
    </TableFrame>
  )
}

// ── Settings ─────────────────────────────────────────────────────────────────

interface SettingsFormProps {
  settings: TaskSettings
  affectedFor: (window: MaintenanceWindow, zone: string) => TaskSchedule[]
  /** Zone a timing without its own is shown in. */
  fallbackZone: string
  onSaved: (settings: TaskSettings) => void
}

function sameSettings(a: TaskSettings, b: TaskSettings): boolean {
  return JSON.stringify(a) === JSON.stringify(b)
}

function TaskSettingsForm({ settings, affectedFor, fallbackZone, onSaved }: SettingsFormProps) {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const idBase = useId()
  const [draft, setDraft] = useState<TaskSettings>(settings)
  // The server state the draft was started from: a refetch with other data
  // (another admin saved) replaces the draft only while it has no edits.
  const [base, setBase] = useState<TaskSettings>(settings)
  const [saving, setSaving] = useState(false)
  const zones = useMemo(() => {
    const all = supportedTimeZones()
    return all.includes(draft['tasks.timezone']) ? all : [draft['tasks.timezone'], ...all]
  }, [draft['tasks.timezone']])

  if (!sameSettings(settings, base)) {
    setBase(settings)
    if (sameSettings(draft, base)) setDraft(settings)
  }

  const win = draft['tasks.maintenance_window']
  // The server rejects equal times also for a window that is switched off.
  const windowInvalid = !isValidWindow(win)
  const disk = draft['tasks.min_free_disk_gb']
  const diskInvalid = !Number.isInteger(disk) || disk < 0
  const limit = draft['tasks.geodata_max_runtime_hours']
  const limitInvalid = !Number.isInteger(limit) || limit < 0 || limit > 720
  const invalid = windowInvalid || diskInvalid || limitInvalid
  const affected = win.enabled && !windowInvalid ? affectedFor(win, draft['tasks.timezone']) : []

  function setWindow(patch: Partial<MaintenanceWindow>) {
    setDraft(prev => ({ ...prev, 'tasks.maintenance_window': { ...prev['tasks.maintenance_window'], ...patch } }))
  }

  async function save() {
    if (invalid) return
    setSaving(true)
    try {
      const saved = (await putTaskSettings(draft)) ?? draft
      addToast({ type: 'success', title: t('tasks.settings.saved') })
      setBase(saved)
      setDraft(saved)
      onSaved(saved)
    } catch (err) {
      addToast({
        type: 'error',
        title: t('tasks.settings.saveFailed'),
        message: getTaskApiErrorText(err),
        duration: 0,
      })
    } finally {
      setSaving(false)
    }
  }

  const hintClass = 'mt-1 text-xs text-neutral-500 dark:text-neutral-400'
  const labelClass = 'block text-sm font-medium text-neutral-800 dark:text-neutral-200'
  const errorClass = 'mt-1 text-xs text-red-600 dark:text-red-400'

  return (
    <div className="space-y-5">
      <div>
        <label htmlFor={`${idBase}-tz`} className={labelClass}>
          {t('tasks.settings.timezone')}
        </label>
        <select
          id={`${idBase}-tz`}
          className={`${inputClass} mt-1`}
          value={draft['tasks.timezone']}
          onChange={e => setDraft(prev => ({ ...prev, 'tasks.timezone': e.target.value }))}
        >
          {zones.map(z => (
            <option key={z} value={z}>
              {z}
            </option>
          ))}
        </select>
        <p className={hintClass}>{t('tasks.settings.timezoneHint')}</p>
      </div>

      <div>
        <div className="flex items-center justify-between gap-3">
          <span id={`${idBase}-win`} className={labelClass}>
            {t('tasks.settings.window')}
          </span>
          <Toggle
            size="sm"
            checked={win.enabled}
            onChange={v => setWindow({ enabled: v })}
            aria-label={t('tasks.settings.window')}
          />
        </div>
        <p className={hintClass}>{t('tasks.settings.windowHint')}</p>
        {(win.enabled || windowInvalid) && (
          <div className="mt-2 flex flex-wrap items-end gap-3">
            <div>
              <label htmlFor={`${idBase}-ws`} className="block text-xs text-neutral-600 dark:text-neutral-400">
                {t('tasks.settings.windowStart')}
              </label>
              <input
                id={`${idBase}-ws`}
                type="time"
                className={inputClass}
                value={win.start}
                onChange={e => setWindow({ start: e.target.value })}
              />
            </div>
            <div>
              <label htmlFor={`${idBase}-we`} className="block text-xs text-neutral-600 dark:text-neutral-400">
                {t('tasks.settings.windowEnd')}
              </label>
              <input
                id={`${idBase}-we`}
                type="time"
                className={inputClass}
                value={win.end}
                onChange={e => setWindow({ end: e.target.value })}
              />
            </div>
          </div>
        )}
        {windowInvalid && (
          <p role="alert" className={errorClass}>
            {t('tasks.settings.windowInvalid')}
          </p>
        )}
        {affected.length > 0 && (
          <div className="mt-2 rounded-md bg-amber-50 dark:bg-amber-900/20 p-3 text-sm text-amber-800 dark:text-amber-300">
            <p>{t('tasks.window.affectedTitle')}</p>
            <ul className="mt-1 list-disc pl-5">
              {affected.map(s => (
                <li key={s.id}>
                  {getTaskLabel(s.task_key)} – {describeTiming(s.timing, fallbackZone)}
                </li>
              ))}
            </ul>
          </div>
        )}
      </div>

      <div>
        <label htmlFor={`${idBase}-disk`} className={labelClass}>
          {t('tasks.settings.minFreeDisk')}
        </label>
        <input
          id={`${idBase}-disk`}
          type="number"
          min={0}
          step={1}
          className={`${inputClass} mt-1 w-28`}
          value={Number.isNaN(disk) ? '' : disk}
          onChange={e => setDraft(prev => ({ ...prev, 'tasks.min_free_disk_gb': e.target.valueAsNumber }))}
        />
        <p className={hintClass}>{t('tasks.settings.minFreeDiskHint')}</p>
        {diskInvalid && (
          <p role="alert" className={errorClass}>
            {t('tasks.settings.minFreeDiskInvalid')}
          </p>
        )}
      </div>

      <div>
        <div className="flex items-center justify-between gap-3">
          <span className={labelClass}>{t('tasks.settings.dbOnDataVolume')}</span>
          <Toggle
            size="sm"
            checked={draft['tasks.database_on_data_volume']}
            onChange={v => setDraft(prev => ({ ...prev, 'tasks.database_on_data_volume': v }))}
            aria-label={t('tasks.settings.dbOnDataVolume')}
          />
        </div>
        <p className={hintClass}>{t('tasks.settings.dbOnDataVolumeHint')}</p>
      </div>

      <div>
        <label htmlFor={`${idBase}-limit`} className={labelClass}>
          {t('tasks.settings.geodataLimit')}
        </label>
        <input
          id={`${idBase}-limit`}
          type="number"
          min={0}
          max={720}
          step={1}
          className={`${inputClass} mt-1 w-28`}
          value={Number.isNaN(limit) ? '' : limit}
          onChange={e => setDraft(prev => ({ ...prev, 'tasks.geodata_max_runtime_hours': e.target.valueAsNumber }))}
        />
        <p className={hintClass}>{t('tasks.settings.geodataLimitHint')}</p>
        {limitInvalid && (
          <p role="alert" className={errorClass}>
            {t('tasks.settings.geodataLimitInvalid')}
          </p>
        )}
      </div>

      <div className="flex justify-end">
        <button
          type="button"
          onClick={save}
          disabled={invalid || saving}
          className="px-3 py-1.5 rounded-md text-sm font-medium bg-accent-DEFAULT text-white hover:opacity-90 disabled:opacity-50 cursor-pointer disabled:cursor-not-allowed"
        >
          {t('tasks.settings.save')}
        </button>
      </div>
    </div>
  )
}

// ── Workers ──────────────────────────────────────────────────────────────────

function WorkersTable({ workers }: { workers: TaskWorker[] }) {
  const { t } = useTranslation()
  if (workers.length === 0) {
    return <p className="text-sm text-neutral-500 dark:text-neutral-400">{t('tasks.workers.emptyList')}</p>
  }
  return (
    <TableFrame>
      <thead className="bg-neutral-50 dark:bg-neutral-800/50">
        <tr>
          <th scope="col" className={thClass}>
            {t('tasks.workers.columns.host')}
          </th>
          <th scope="col" className={thClass}>
            {t('tasks.workers.columns.state')}
          </th>
          <th scope="col" className={thClass}>
            {t('tasks.workers.columns.runsTasks')}
          </th>
          <th scope="col" className={thClass}>
            {t('tasks.workers.columns.started')}
          </th>
          <th scope="col" className={thClass}>
            {t('tasks.workers.columns.heartbeat')}
          </th>
          <th scope="col" className={thClass}>
            {t('tasks.workers.columns.volumes')}
          </th>
        </tr>
      </thead>
      <tbody>
        {workers.map(w => (
          <tr key={w.worker_id} className="border-t border-neutral-100 dark:border-neutral-800">
            <th scope="row" className={`${tdClass} text-left font-medium`}>
              <div>{w.hostname}</div>
              <div className="font-mono text-xs font-normal text-neutral-500 dark:text-neutral-400">
                {w.worker_id.slice(0, 8)}
              </div>
            </th>
            <td className={tdClass}>
              <span className="inline-flex items-center gap-1">
                {w.alive ? (
                  <Check size={13} className="text-emerald-600 dark:text-emerald-400" aria-hidden="true" />
                ) : (
                  <X size={13} className="text-red-600 dark:text-red-400" aria-hidden="true" />
                )}
                {w.alive ? t('tasks.workers.alive') : t('tasks.workers.dead')}
              </span>
            </td>
            <td className={tdClass}>{w.runs_tasks ? t('tasks.workers.yes') : t('tasks.workers.no')}</td>
            <td className={`${tdClass} whitespace-nowrap`}>{formatRunTime(w.started_at)}</td>
            <td className={`${tdClass} whitespace-nowrap`}>{formatRunTime(w.heartbeat_at)}</td>
            <td className={tdClass}>
              {(w.volumes ?? []).length > 0 ? (w.volumes ?? []).join(', ') : t('tasks.workers.noVolumes')}
            </td>
          </tr>
        ))}
      </tbody>
    </TableFrame>
  )
}

// ── Users' tasks ─────────────────────────────────────────────────────────────

/**
 * Whether the users' list shows the schedule: as in a user's own list, direct
 * starts and one-off schedules that already ran are left out; their runs are
 * in the history below.
 */
export function isListedUserSchedule(schedule: UserTaskSchedule): boolean {
  if (schedule.interactive) return false
  return !(schedule.timing.kind === 'once' && !schedule.enabled && schedule.last_run_at !== null)
}

interface UserScheduleRowProps {
  schedule: UserTaskSchedule
  task: TaskDefinition | undefined
  lastRun: TaskRun | undefined
  fallbackZone: string
  onDisable: (schedule: UserTaskSchedule) => void
}

function UserScheduleRow({ schedule, task, lastRun, fallbackZone, onDisable }: UserScheduleRowProps) {
  const { t } = useTranslation()
  const name = getTaskLabel(schedule.task_key)
  const running = Boolean(schedule.running_job_id)
  const lastStatus = scheduleDisplayStatus(schedule)
  // The engine's reason for switching the schedule off is its stored error, not a failure of the last run.
  const offReason = getScheduleOffReason(schedule)
  const failure = lastStatus === 'failed' && !offReason ? getScheduleFailure(schedule, lastRun) : null
  const skipNote = lastStatus === 'skipped' && !offReason ? getSkipReasonText(schedule.last_error) : null
  const note =
    schedule.last_status && (lastStatus === 'completed' || lastStatus === 'failed' || lastStatus === 'cancelled')
      ? getRunNote({
          status: schedule.last_status,
          message_code: schedule.last_message_code ?? null,
          params: schedule.last_params ?? null,
        })
      : null

  return (
    <tr className="border-t border-neutral-100 dark:border-neutral-800">
      <th scope="row" className={`${tdClass} text-left font-medium`}>
        <div>{name}</div>
        {schedule.label && (
          <div className="text-xs font-normal text-neutral-500 dark:text-neutral-400">{schedule.label}</div>
        )}
        {task && !task.enabled && <DisabledByConfigNote task={task} />}
      </th>
      <td className={tdClass}>
        <OwnerName owner={schedule.owner} />
      </td>
      <td className={tdClass}>{describeTiming(schedule.timing, fallbackZone)}</td>
      <td className={`${tdClass} whitespace-nowrap`}>
        {!schedule.enabled
          ? t('tasks.scheduled.disabled')
          : running
            ? t('tasks.scheduled.running')
            : formatRunTime(schedule.next_run_at)}
        {offReason && (
          <div className="mt-0.5 whitespace-normal text-xs text-neutral-500 dark:text-neutral-400">{offReason}</div>
        )}
      </td>
      <td className={`${tdClass} whitespace-nowrap`}>
        {schedule.last_run_at ? formatRunTime(schedule.last_run_at) : t('tasks.scheduled.never')}
      </td>
      <td className={tdClass}>
        {running ? (
          <StatusBadge status="running" />
        ) : lastStatus ? (
          <StatusBadge status={lastStatus} />
        ) : (
          t('tasks.empty')
        )}
        {failure && <FailureNote failure={failure} />}
        {skipNote && <div className="mt-0.5 text-xs text-neutral-500 dark:text-neutral-400">{skipNote}</div>}
        {note && <RunMessageNote message={note} />}
      </td>
      <td className={tdClass}>
        {schedule.enabled && (
          <button
            type="button"
            className={buttonClass}
            onClick={() => onDisable(schedule)}
            aria-label={t('tasks.userTasks.disableFor', {
              name,
              owner: ownerLabel(schedule.owner, t('tasks.empty')),
            })}
          >
            {t('tasks.userTasks.disable')}
          </button>
        )}
      </td>
    </tr>
  )
}

interface UserTasksPanelProps extends RunCancelProps {
  tasksByKey: ReadonlyMap<string, TaskDefinition>
  fallbackZone: string
}

/**
 * Schedules all users made for their own data, with their owner, and the
 * runs of users' tasks. Admins can only switch such a schedule off; switching
 * it on again, editing and deleting stay with its owner.
 */
function UserTasksPanel({ tasksByKey, fallbackZone, ...cancel }: UserTasksPanelProps) {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const queryClient = useQueryClient()
  const [confirming, setConfirming] = useState<UserTaskSchedule | null>(null)
  const [disabling, setDisabling] = useState(false)

  const schedulesQuery = useQuery({
    queryKey: USER_SCHEDULES_KEY,
    queryFn: () => fetchTaskSchedules('user'),
    refetchInterval: 15_000,
  })
  const runsQuery = useInfiniteQuery({
    queryKey: [...RUNS_KEY, 'user'],
    queryFn: ({ pageParam }) =>
      fetchTaskRuns({ scope: 'user', limit: TASK_RUNS_PAGE_SIZE, before: pageParam || undefined }),
    initialPageParam: '',
    getNextPageParam: lastPage =>
      lastPage.length >= TASK_RUNS_PAGE_SIZE ? taskRunCursor(lastPage[lastPage.length - 1]) : undefined,
    refetchInterval: 15_000,
  })

  const runs = useMemo(() => (runsQuery.data?.pages ?? []).flat(), [runsQuery.data])
  const runsById = useMemo(() => new Map(runs.map(run => [run.id, run])), [runs])
  const schedules = useMemo(() => {
    const listed: UserTaskSchedule[] = (schedulesQuery.data ?? []).filter(isListedUserSchedule)
    const empty = t('tasks.empty')
    return listed.sort(
      (a, b) =>
        ownerLabel(a.owner, empty).localeCompare(ownerLabel(b.owner, empty)) ||
        getTaskLabel(a.task_key).localeCompare(getTaskLabel(b.task_key)),
    )
  }, [schedulesQuery.data, t])

  async function disable(schedule: UserTaskSchedule) {
    const owner = ownerLabel(schedule.owner, t('tasks.empty'))
    setDisabling(true)
    try {
      await updateTaskSchedule(schedule.id, { enabled: false })
      queryClient.setQueryData<UserTaskSchedule[]>(USER_SCHEDULES_KEY, prev =>
        prev?.map(s => (s.id === schedule.id ? { ...s, enabled: false } : s)),
      )
      addToast({ type: 'success', title: t('tasks.userTasks.disabled', { owner }) })
      setConfirming(null)
    } catch (err) {
      addToast({
        type: 'error',
        title: t('tasks.userTasks.disableFailed'),
        message: getTaskApiErrorText(err),
        duration: 0,
      })
    } finally {
      setDisabling(false)
      void queryClient.invalidateQueries({ queryKey: USER_SCHEDULES_KEY })
    }
  }

  const confirmingName = confirming ? getTaskLabel(confirming.task_key) : ''
  const confirmingOwner = confirming ? ownerLabel(confirming.owner, t('tasks.empty')) : ''

  return (
    <div className="space-y-6">
      <SettingsSection title={t('tasks.scheduled.title')} description={t('tasks.userTasks.description')}>
        {schedulesQuery.isError && <p className="text-sm text-red-600 dark:text-red-400">{t('tasks.loadError')}</p>}
        {schedulesQuery.isSuccess && schedules.length === 0 && (
          <p className="text-sm text-neutral-500 dark:text-neutral-400">{t('tasks.userTasks.empty')}</p>
        )}
        {schedules.length > 0 && (
          <TableFrame>
            <thead className="bg-neutral-50 dark:bg-neutral-800/50">
              <tr>
                <th scope="col" className={thClass}>
                  {t('tasks.scheduled.columns.name')}
                </th>
                <th scope="col" className={thClass}>
                  {t('tasks.userTasks.owner')}
                </th>
                <th scope="col" className={thClass}>
                  {t('tasks.scheduled.columns.schedule')}
                </th>
                <th scope="col" className={thClass}>
                  {t('tasks.scheduled.columns.nextRun')}
                </th>
                <th scope="col" className={thClass}>
                  {t('tasks.scheduled.columns.lastRun')}
                </th>
                <th scope="col" className={thClass}>
                  {t('tasks.scheduled.columns.result')}
                </th>
                <th scope="col" className={thClass}>
                  {t('tasks.scheduled.columns.actions')}
                </th>
              </tr>
            </thead>
            <tbody>
              {schedules.map(schedule => (
                <UserScheduleRow
                  key={schedule.id}
                  schedule={schedule}
                  task={tasksByKey.get(schedule.task_key)}
                  lastRun={schedule.last_job_id ? runsById.get(schedule.last_job_id) : undefined}
                  fallbackZone={fallbackZone}
                  onDisable={setConfirming}
                />
              ))}
            </tbody>
          </TableFrame>
        )}
      </SettingsSection>

      <SettingsSection
        title={t('tasks.history.title')}
        description={t('tasks.history.description', { count: TASK_RUNS_PAGE_SIZE })}
      >
        {runsQuery.isError && <p className="text-sm text-red-600 dark:text-red-400">{t('tasks.loadError')}</p>}
        {runsQuery.isSuccess && runs.length === 0 && (
          <p className="text-sm text-neutral-500 dark:text-neutral-400">{t('tasks.history.emptyList')}</p>
        )}
        {runs.length > 0 && <RunHistoryTable runs={runs} schedules={schedules} showOwner {...cancel} />}
        {runsQuery.hasNextPage && (
          <button
            type="button"
            className={buttonClass}
            onClick={() => void runsQuery.fetchNextPage()}
            disabled={runsQuery.isFetchingNextPage}
          >
            {t('tasks.actions.loadMore')}
          </button>
        )}
      </SettingsSection>

      {confirming && (
        <ConfirmModal
          title={t('tasks.userTasks.disableTitle')}
          message={[
            t('tasks.userTasks.disableMessage', { name: confirmingName, owner: confirmingOwner }),
            t('tasks.userTasks.disableHint', { owner: confirmingOwner }),
          ]}
          confirmLabel={t('tasks.userTasks.disable')}
          confirmClass="bg-accent-DEFAULT hover:bg-accent-600"
          isPending={disabling}
          onConfirm={() => void disable(confirming)}
          onClose={() => setConfirming(null)}
        />
      )}
    </div>
  )
}

// ── Database jobs ────────────────────────────────────────────────────────────

/** Run status of a database job in the run status vocabulary (`Success` → `completed`). */
export function dbJobRunStatus(status: string | null): string | null {
  if (!status) return null
  const lower = status.toLowerCase()
  return lower === 'success' ? 'completed' : lower
}

/** Read-only list of the jobs the database schedules and runs itself. */
function DbJobsSection() {
  const { t } = useTranslation()
  const query = useQuery({ queryKey: DB_JOBS_KEY, queryFn: fetchTaskDbJobs, refetchInterval: 60_000 })
  const jobs = useMemo(
    () => [...(query.data ?? [])].sort((a, b) => a.name.localeCompare(b.name) || a.job_id - b.job_id),
    [query.data],
  )

  return (
    <SettingsSection title={t('tasks.dbJobs.title')} description={t('tasks.dbJobs.description')}>
      {query.isError && <p className="text-sm text-red-600 dark:text-red-400">{t('tasks.loadError')}</p>}
      {query.isSuccess && jobs.length === 0 && (
        <p className="text-sm text-neutral-500 dark:text-neutral-400">{t('tasks.dbJobs.empty')}</p>
      )}
      {jobs.length > 0 && (
        <TableFrame>
          <thead className="bg-neutral-50 dark:bg-neutral-800/50">
            <tr>
              <th scope="col" className={thClass}>
                {t('tasks.dbJobs.name')}
              </th>
              <th scope="col" className={thClass}>
                {t('tasks.dbJobs.interval')}
              </th>
              <th scope="col" className={thClass}>
                {t('tasks.dbJobs.nextStart')}
              </th>
              <th scope="col" className={thClass}>
                {t('tasks.dbJobs.lastRun')}
              </th>
              <th scope="col" className={thClass}>
                {t('tasks.dbJobs.failures')}
              </th>
            </tr>
          </thead>
          <tbody>
            {jobs.map(job => {
              const status = dbJobRunStatus(job.last_run_status)
              return (
                <tr key={job.job_id} className="border-t border-neutral-100 dark:border-neutral-800">
                  <th scope="row" className={`${tdClass} text-left font-medium`}>
                    <div>{job.name || job.proc_name}</div>
                    <div className="text-xs font-normal text-neutral-500 dark:text-neutral-400">
                      <code className="break-all font-mono">{job.proc_name}</code>
                      {job.hypertable_name && (
                        <>
                          {' · '}
                          <code className="break-all font-mono">{job.hypertable_name}</code>
                        </>
                      )}
                    </div>
                  </th>
                  <td className={`${tdClass} whitespace-nowrap`}>
                    {job.schedule_interval_s > 0
                      ? describeTiming({ kind: 'interval', interval_seconds: job.schedule_interval_s })
                      : t('tasks.empty')}
                  </td>
                  <td className={`${tdClass} whitespace-nowrap`}>{formatRunTime(job.next_start)}</td>
                  <td className={tdClass}>
                    <div className="whitespace-nowrap">
                      {job.last_run_started_at ? formatRunTime(job.last_run_started_at) : t('tasks.scheduled.never')}
                    </div>
                    {status && <StatusBadge status={status} />}
                  </td>
                  <td
                    className={`${tdClass} tabular-nums ${job.total_failures > 0 ? 'text-red-700 dark:text-red-400' : ''}`}
                  >
                    {job.total_failures}
                  </td>
                </tr>
              )
            })}
          </tbody>
        </TableFrame>
      )}
    </SettingsSection>
  )
}

// ── Main component ───────────────────────────────────────────────────────────

export default function AdminTasksSubTab() {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const queryClient = useQueryClient()
  const idBase = useId()
  const [view, setView] = useState<TasksView>('system')
  // The system lists poll only while their tab is shown.
  const systemPoll = view === 'system' ? 15_000 : false

  const tasksQuery = useQuery({ queryKey: ['admin-tasks'], queryFn: fetchTasks })
  const schedulesQuery = useQuery({
    queryKey: SCHEDULES_KEY,
    queryFn: () => fetchTaskSchedules('system'),
    refetchInterval: systemPoll,
  })
  const workersQuery = useQuery({
    queryKey: ['admin-task-workers'],
    queryFn: fetchTaskWorkers,
    refetchInterval: 30_000,
  })
  const settingsQuery = useQuery({ queryKey: ['admin-task-settings'], queryFn: fetchTaskSettings })

  const [includeHidden, setIncludeHidden] = useState(false)
  const runsQuery = useInfiniteQuery({
    queryKey: [...RUNS_KEY, 'system', includeHidden],
    queryFn: ({ pageParam }) =>
      fetchTaskRuns({
        scope: 'system',
        include_hidden: includeHidden,
        limit: TASK_RUNS_PAGE_SIZE,
        before: pageParam || undefined,
      }),
    initialPageParam: '',
    getNextPageParam: lastPage =>
      lastPage.length >= TASK_RUNS_PAGE_SIZE ? taskRunCursor(lastPage[lastPage.length - 1]) : undefined,
    refetchInterval: systemPoll,
  })

  const [maintenanceOpen, setMaintenanceOpen] = useState<boolean | null>(null)
  const [editing, setEditing] = useState<TaskSchedule | null>(null)
  const [runNowStates, setRunNowStates] = useState<Record<string, RunNowSnapshot>>({})
  const [runNowPending, setRunNowPending] = useState<string | null>(null)
  const [cancelPending, setCancelPending] = useState<string | null>(null)
  // Runs whose cancel this view requested, until the server reports it too.
  const [cancelRequested, setCancelRequested] = useState<ReadonlySet<string>>(() => new Set())

  const tasksByKey = useMemo(() => new Map((tasksQuery.data ?? []).map(task => [task.key, task])), [tasksQuery.data])
  const runs = useMemo(() => (runsQuery.data?.pages ?? []).flat(), [runsQuery.data])
  const runsById = useMemo(() => new Map(runs.map(run => [run.id, run])), [runs])

  const settings = settingsQuery.data ?? null
  const windowZone = settings?.['tasks.timezone'] ?? 'UTC'
  const maintenanceWindow = settings?.['tasks.maintenance_window'] ?? null

  const schedules = useMemo(
    () =>
      (schedulesQuery.data ?? [])
        .filter(s => !s.retired)
        .sort((a, b) => getTaskLabel(a.task_key).localeCompare(getTaskLabel(b.task_key))),
    [schedulesQuery.data],
  )
  // A schedule whose task the loaded catalogue does not know (not registered
  // on this server) belongs to the maintenance group, as does every hidden task.
  const catalogLoaded = tasksQuery.isSuccess
  const isUnavailable = (s: TaskSchedule) => catalogLoaded && !tasksByKey.has(s.task_key)
  const inMaintenance = (s: TaskSchedule) => Boolean(tasksByKey.get(s.task_key)?.hidden) || isUnavailable(s)
  const visibleSchedules = schedules.filter(s => !inMaintenance(s))
  const hiddenSchedules = schedules.filter(inMaintenance)
  // Instance tasks run on every instance without a schedule row.
  const instanceTasks = useMemo(
    () =>
      (tasksQuery.data ?? [])
        .filter(task => task.locality === 'instance' && (task.instance_every_s ?? 0) > 0)
        .sort((a, b) => getTaskLabel(a.key).localeCompare(getTaskLabel(b.key))),
    [tasksQuery.data],
  )
  const maintenanceCount = hiddenSchedules.length + instanceTasks.length
  const hiddenFailed = hiddenSchedules.filter(s => scheduleDisplayStatus(s) === 'failed')
  const showMaintenance = maintenanceOpen ?? hiddenFailed.length > 0

  function windowNoteFor(schedule: TaskSchedule, win: MaintenanceWindow | null, zone: string): string | null {
    if (!win?.enabled || !schedule.enabled) return null
    if (!windowAppliesToTask(tasksByKey.get(schedule.task_key), tasksByKey)) return null
    const start = scheduleStartInstant(schedule, zone)
    if (!start || !startsOutsideWindow(start, win, zone)) return null
    return t('tasks.window.note', { time: win.start, zone })
  }

  function affectedFor(win: MaintenanceWindow, zone: string): TaskSchedule[] {
    return schedules.filter(s => windowNoteFor(s, win, zone) !== null)
  }

  const aliveRunners = (workersQuery.data ?? []).filter(w => w.alive && w.runs_tasks).length

  async function handleRunNow(schedule: TaskSchedule) {
    setRunNowPending(schedule.id)
    try {
      const res = await runTaskScheduleNow(schedule.id)
      const status = res?.status ?? 'requested'
      setRunNowStates(prev => ({
        ...prev,
        [schedule.id]: { status, runningJobId: schedule.running_job_id, lastRunAt: schedule.last_run_at },
      }))
      addToast({
        type: 'info',
        title: status === 'queued_after_current' ? t('tasks.runNow.queued') : t('tasks.runNow.requested'),
      })
      void queryClient.invalidateQueries({ queryKey: SCHEDULES_KEY })
      void queryClient.invalidateQueries({ queryKey: RUNS_KEY })
    } catch (err) {
      addToast({
        type: 'error',
        title: t('tasks.runNow.failed'),
        message: getTaskApiErrorText(err),
        duration: 0,
      })
    } finally {
      setRunNowPending(null)
    }
  }

  async function handleCancel(run: TaskRun) {
    setCancelPending(run.id)
    try {
      await cancelTaskRun(run.id)
      setCancelRequested(prev => new Set(prev).add(run.id))
      addToast({ type: 'info', title: t('tasks.cancel.requested') })
      void queryClient.invalidateQueries({ queryKey: RUNS_KEY })
    } catch (err) {
      addToast(getCancelErrorToast(err))
      void queryClient.invalidateQueries({ queryKey: RUNS_KEY })
    } finally {
      setCancelPending(null)
    }
  }

  const loadFailed = tasksQuery.isError || schedulesQuery.isError

  const renderRow = (schedule: TaskSchedule) => (
    <ScheduleRow
      key={schedule.id}
      schedule={schedule}
      task={tasksByKey.get(schedule.task_key)}
      unavailable={isUnavailable(schedule)}
      lastRun={schedule.last_job_id ? runsById.get(schedule.last_job_id) : undefined}
      windowNote={windowNoteFor(schedule, maintenanceWindow, windowZone)}
      fallbackZone={windowZone}
      runNowState={pendingRunNowStatus(runNowStates[schedule.id], schedule)}
      runNowPending={runNowPending === schedule.id}
      onRunNow={handleRunNow}
      onEdit={setEditing}
    />
  )

  return (
    <div className="space-y-6">
      {workersQuery.isSuccess && aliveRunners === 0 && (
        <div
          role="alert"
          className="flex items-start gap-2 rounded-lg border border-amber-300 dark:border-amber-700 bg-amber-50 dark:bg-amber-900/20 p-3 text-sm text-amber-800 dark:text-amber-300"
        >
          <AlertTriangle size={16} className="mt-0.5 shrink-0" aria-hidden="true" />
          <div>
            <p className="font-medium">{t('tasks.noWorkerBanner')}</p>
            <p>{t('tasks.noWorkerBannerHint')}</p>
          </div>
        </div>
      )}

      <Tabs value={view} onValueChange={value => setView(value as TasksView)}>
        <TabsList aria-label={t('settings.adminTabs.tasks')}>
          <TabsTrigger value="system">{t('tasks.systemTasks.tab')}</TabsTrigger>
          <TabsTrigger value="user">{t('tasks.userTasks.tab')}</TabsTrigger>
        </TabsList>

        <TabsContent value="system" className="mt-4 space-y-6">
          <SettingsSection title={t('tasks.scheduled.title')}>
            {loadFailed && <p className="text-sm text-red-600 dark:text-red-400">{t('tasks.loadError')}</p>}
            {!loadFailed && schedules.length === 0 && !schedulesQuery.isLoading && (
              <p className="text-sm text-neutral-500 dark:text-neutral-400">{t('tasks.scheduled.emptyList')}</p>
            )}
            {visibleSchedules.length > 0 && (
              <TableFrame>
                <ScheduleTableHead />
                <tbody>{visibleSchedules.map(renderRow)}</tbody>
              </TableFrame>
            )}
            {maintenanceCount > 0 && (
              <div className="space-y-2">
                <button
                  type="button"
                  aria-expanded={showMaintenance}
                  aria-controls={`${idBase}-maintenance`}
                  onClick={() => setMaintenanceOpen(!showMaintenance)}
                  className="flex w-full items-center gap-2 rounded-md px-1 py-1 text-left text-sm cursor-pointer hover:bg-neutral-50 dark:hover:bg-neutral-800/50"
                >
                  {showMaintenance ? (
                    <ChevronDown size={14} aria-hidden="true" />
                  ) : (
                    <ChevronRight size={14} aria-hidden="true" />
                  )}
                  <span className="font-medium text-neutral-800 dark:text-neutral-200">
                    {t('tasks.scheduled.maintenanceGroup', { count: maintenanceCount })}
                  </span>
                  {hiddenFailed.length > 0 ? (
                    <span className="inline-flex items-center gap-1 text-red-700 dark:text-red-400">
                      <X size={13} aria-hidden="true" />
                      {t('tasks.scheduled.maintenanceFailed', { count: hiddenFailed.length })}
                    </span>
                  ) : (
                    <span className="inline-flex items-center gap-1 text-neutral-500 dark:text-neutral-400">
                      <Check size={13} aria-hidden="true" />
                      {t('tasks.scheduled.maintenanceAllOk')}
                    </span>
                  )}
                </button>
                {showMaintenance && (
                  <div id={`${idBase}-maintenance`}>
                    <TableFrame>
                      <ScheduleTableHead />
                      <tbody>
                        {hiddenSchedules.map(renderRow)}
                        {instanceTasks.map(task => (
                          <InstanceTaskRow key={task.key} task={task} />
                        ))}
                      </tbody>
                    </TableFrame>
                  </div>
                )}
              </div>
            )}
          </SettingsSection>

          <SettingsSection
            title={t('tasks.history.title')}
            description={t('tasks.history.description', { count: TASK_RUNS_PAGE_SIZE })}
          >
            <label className="flex items-center gap-2 text-sm text-neutral-700 dark:text-neutral-300">
              <input type="checkbox" checked={includeHidden} onChange={e => setIncludeHidden(e.target.checked)} />
              {t('tasks.history.showMaintenance')}
            </label>
            {runsQuery.isError && <p className="text-sm text-red-600 dark:text-red-400">{t('tasks.loadError')}</p>}
            {runsQuery.isSuccess && runs.length === 0 && (
              <p className="text-sm text-neutral-500 dark:text-neutral-400">{t('tasks.history.emptyList')}</p>
            )}
            {runs.length > 0 && (
              <RunHistoryTable
                runs={runs}
                schedules={schedules}
                cancelPending={cancelPending}
                cancelRequested={cancelRequested}
                onCancel={handleCancel}
              />
            )}
            {runsQuery.hasNextPage && (
              <button
                type="button"
                className={buttonClass}
                onClick={() => void runsQuery.fetchNextPage()}
                disabled={runsQuery.isFetchingNextPage}
              >
                {t('tasks.actions.loadMore')}
              </button>
            )}
          </SettingsSection>

          <DbJobsSection />

          <SettingsSection title={t('tasks.settings.title')}>
            {settingsQuery.isError && <p className="text-sm text-red-600 dark:text-red-400">{t('tasks.loadError')}</p>}
            {settings && (
              <TaskSettingsForm
                settings={settings}
                affectedFor={affectedFor}
                fallbackZone={windowZone}
                onSaved={saved => {
                  queryClient.setQueryData(['admin-task-settings'], saved)
                }}
              />
            )}
          </SettingsSection>

          <SettingsSection
            title={t('tasks.workers.title')}
            description={workersQuery.isSuccess ? t('tasks.workers.summary', { count: aliveRunners }) : undefined}
          >
            {workersQuery.isError && <p className="text-sm text-red-600 dark:text-red-400">{t('tasks.loadError')}</p>}
            {workersQuery.data && <WorkersTable workers={workersQuery.data} />}
          </SettingsSection>
        </TabsContent>

        <TabsContent value="user" className="mt-4">
          <UserTasksPanel
            tasksByKey={tasksByKey}
            fallbackZone={windowZone}
            cancelPending={cancelPending}
            cancelRequested={cancelRequested}
            onCancel={handleCancel}
          />
        </TabsContent>
      </Tabs>

      {editing && (
        <TaskScheduleEditor
          schedule={editing}
          task={tasksByKey.get(editing.task_key)}
          defaultZone={windowZone}
          maintenanceWindow={maintenanceWindow}
          windowZone={windowZone}
          windowApplies={windowAppliesToTask(tasksByKey.get(editing.task_key), tasksByKey)}
          onClose={() => setEditing(null)}
          onSaved={saved => {
            queryClient.setQueryData<TaskSchedule[]>(SCHEDULES_KEY, prev =>
              prev ? prev.map(s => (s.id === saved.id ? saved : s)) : prev,
            )
            void queryClient.invalidateQueries({ queryKey: SCHEDULES_KEY })
            setEditing(null)
          }}
        />
      )}
    </div>
  )
}
