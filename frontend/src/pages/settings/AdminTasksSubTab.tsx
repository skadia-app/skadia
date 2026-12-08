// Admin sub-tab "Aufgaben": scheduled tasks, run history, engine settings and
// the instances that execute tasks.
import { useEffect, useId, useMemo, useState, type ReactNode } from 'react'
import { useInfiniteQuery, useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { AlertTriangle, Check, ChevronDown, ChevronRight, RefreshCw, X } from 'lucide-react'
import { SettingsSection } from '@/components/ui/SettingsSection'
import Toggle from '@/components/Toggle'
import { useToast } from '@/lib/toast'
import { ApiError } from '@/api/client'
import {
  TASK_RUNS_PAGE_SIZE,
  cancelTaskRun,
  fetchTaskRuns,
  fetchTaskSchedules,
  fetchTaskSettings,
  fetchTasks,
  fetchTaskWorkers,
  putTaskSettings,
  runTaskScheduleNow,
  taskApiErrorCode,
  taskRunCursor,
  type MaintenanceWindow,
  type RunNowResponse,
  type TaskDefinition,
  type TaskRun,
  type TaskSchedule,
  type TaskSettings,
  type TaskWorker,
} from '@/api/tasks'
import {
  describeTiming,
  formatDuration,
  formatRunTime,
  getFailureText,
  getRunStatusLabel,
  getTaskDescription,
  getTaskLabel,
  getTriggeredByLabel,
} from '@/lib/taskLabels'
import { isValidWindow, startsOutsideWindow, supportedTimeZones, windowAppliesToTask } from '@/lib/taskSchedule'
import TaskScheduleEditor from './TaskScheduleEditor'

const SCHEDULES_KEY = ['admin-task-schedules'] as const
const RUNS_KEY = ['admin-task-runs'] as const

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

// ── Scheduled list ───────────────────────────────────────────────────────────

interface ScheduleRowProps {
  schedule: TaskSchedule
  task: TaskDefinition | undefined
  lastRun: TaskRun | undefined
  windowNote: string | null
  runNowState: RunNowResponse['status'] | undefined
  runNowPending: boolean
  onRunNow: (schedule: TaskSchedule) => void
  onEdit: (schedule: TaskSchedule) => void
}

function ScheduleRow({
  schedule,
  task,
  lastRun,
  windowNote,
  runNowState,
  runNowPending,
  onRunNow,
  onEdit,
}: ScheduleRowProps) {
  const { t } = useTranslation()
  const name = getTaskLabel(schedule.task_key)
  const description = getTaskDescription(schedule.task_key)
  const running = Boolean(schedule.running_job_id)
  const failure = schedule.last_status === 'failed' ? getFailureText(lastRun, schedule.last_error) : null

  return (
    <tr className="border-t border-neutral-100 dark:border-neutral-800">
      <th scope="row" className={`${tdClass} text-left font-medium`}>
        <div>{name}</div>
        {schedule.label && (
          <div className="text-xs font-normal text-neutral-500 dark:text-neutral-400">{schedule.label}</div>
        )}
        {description && <div className="text-xs font-normal text-neutral-500 dark:text-neutral-400">{description}</div>}
        {task && !task.enabled && task.disabled_reason && (
          <div className="text-xs font-normal text-amber-700 dark:text-amber-400">{task.disabled_reason}</div>
        )}
      </th>
      <td className={tdClass}>
        <div>{describeTiming(schedule.timing)}</div>
        {windowNote && <div className="mt-0.5 text-xs text-amber-700 dark:text-amber-400">{windowNote}</div>}
      </td>
      <td className={`${tdClass} whitespace-nowrap`}>
        {!schedule.enabled
          ? t('tasks.scheduled.disabled')
          : running
            ? t('tasks.scheduled.running')
            : formatRunTime(schedule.next_run_at)}
      </td>
      <td className={`${tdClass} whitespace-nowrap`}>
        {schedule.last_run_at ? formatRunTime(schedule.last_run_at) : t('tasks.scheduled.never')}
      </td>
      <td className={tdClass}>
        {running ? (
          <StatusBadge status="running" />
        ) : schedule.last_status ? (
          <StatusBadge status={schedule.last_status} />
        ) : (
          t('tasks.empty')
        )}
        {failure && <div className="mt-0.5 text-xs text-red-700 dark:text-red-400">{failure}</div>}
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
            disabled={!schedule.enabled || runNowPending}
            aria-label={t('tasks.actions.runNowFor', { name })}
          >
            {t('tasks.actions.runNow')}
          </button>
          <button
            type="button"
            className={buttonClass}
            onClick={() => onEdit(schedule)}
            aria-label={t('tasks.actions.editFor', { name })}
          >
            {t('tasks.actions.edit')}
          </button>
        </div>
      </td>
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

// ── Settings ─────────────────────────────────────────────────────────────────

interface SettingsFormProps {
  settings: TaskSettings
  affectedFor: (window: MaintenanceWindow, zone: string) => TaskSchedule[]
  onSaved: (settings: TaskSettings) => void
}

function TaskSettingsForm({ settings, affectedFor, onSaved }: SettingsFormProps) {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const idBase = useId()
  const [draft, setDraft] = useState<TaskSettings>(settings)
  const [saving, setSaving] = useState(false)
  const zones = useMemo(() => {
    const all = supportedTimeZones()
    return all.includes(draft['tasks.timezone']) ? all : [draft['tasks.timezone'], ...all]
  }, [draft['tasks.timezone']])

  useEffect(() => setDraft(settings), [settings])

  const win = draft['tasks.maintenance_window']
  const windowInvalid = win.enabled && !isValidWindow(win)
  const disk = draft['tasks.min_free_disk_gb']
  const diskInvalid = !Number.isFinite(disk) || disk < 0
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
      const saved = await putTaskSettings(draft)
      addToast({ type: 'success', title: t('tasks.settings.saved') })
      onSaved(saved ?? draft)
    } catch (err) {
      addToast({
        type: 'error',
        title: t('tasks.settings.saveFailed'),
        message: err instanceof Error ? err.message : undefined,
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
        {win.enabled && (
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
                  {getTaskLabel(s.task_key)} – {describeTiming(s.timing)}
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

// ── Main component ───────────────────────────────────────────────────────────

export default function AdminTasksSubTab() {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const queryClient = useQueryClient()
  const idBase = useId()

  const tasksQuery = useQuery({ queryKey: ['admin-tasks'], queryFn: fetchTasks })
  const schedulesQuery = useQuery({
    queryKey: SCHEDULES_KEY,
    queryFn: () => fetchTaskSchedules('system'),
    refetchInterval: 15_000,
  })
  const workersQuery = useQuery({
    queryKey: ['admin-task-workers'],
    queryFn: fetchTaskWorkers,
    refetchInterval: 30_000,
  })
  const settingsQuery = useQuery({ queryKey: ['admin-task-settings'], queryFn: fetchTaskSettings })

  const [includeHidden, setIncludeHidden] = useState(false)
  const runsQuery = useInfiniteQuery({
    queryKey: [...RUNS_KEY, includeHidden],
    queryFn: ({ pageParam }) =>
      fetchTaskRuns({ include_hidden: includeHidden, limit: TASK_RUNS_PAGE_SIZE, before: pageParam || undefined }),
    initialPageParam: '',
    getNextPageParam: lastPage =>
      lastPage.length >= TASK_RUNS_PAGE_SIZE ? taskRunCursor(lastPage[lastPage.length - 1]) : undefined,
    refetchInterval: 15_000,
  })

  const [maintenanceOpen, setMaintenanceOpen] = useState<boolean | null>(null)
  const [editing, setEditing] = useState<TaskSchedule | null>(null)
  const [runNowStates, setRunNowStates] = useState<Record<string, RunNowResponse['status']>>({})
  const [runNowPending, setRunNowPending] = useState<string | null>(null)
  const [cancelPending, setCancelPending] = useState<string | null>(null)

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
  const visibleSchedules = schedules.filter(s => !tasksByKey.get(s.task_key)?.hidden)
  const hiddenSchedules = schedules.filter(s => tasksByKey.get(s.task_key)?.hidden)
  const hiddenFailed = hiddenSchedules.filter(s => s.last_status === 'failed')
  const showMaintenance = maintenanceOpen ?? hiddenFailed.length > 0

  function windowNoteFor(schedule: TaskSchedule, win: MaintenanceWindow | null, zone: string): string | null {
    if (!win?.enabled || !schedule.enabled || !schedule.next_run_at) return null
    if (!windowAppliesToTask(tasksByKey.get(schedule.task_key), tasksByKey)) return null
    if (!startsOutsideWindow(new Date(schedule.next_run_at), win, zone)) return null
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
      setRunNowStates(prev => ({ ...prev, [schedule.id]: status }))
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
        message: err instanceof ApiError && err.status === 409 ? t('tasks.runNow.disabled') : undefined,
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
      addToast({ type: 'info', title: t('tasks.cancel.requested') })
      void queryClient.invalidateQueries({ queryKey: RUNS_KEY })
    } catch (err) {
      const code = taskApiErrorCode(err)
      addToast({
        type: code === 'not_running' ? 'info' : 'error',
        title:
          code === 'not_running'
            ? t('tasks.cancel.notRunning')
            : code === 'not_cancellable'
              ? t('tasks.cancel.notCancellable')
              : t('tasks.cancel.failed'),
        duration: code === 'not_running' ? undefined : 0,
      })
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
      lastRun={schedule.last_job_id ? runsById.get(schedule.last_job_id) : undefined}
      windowNote={windowNoteFor(schedule, maintenanceWindow, windowZone)}
      runNowState={runNowStates[schedule.id]}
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
        {hiddenSchedules.length > 0 && (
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
                {t('tasks.scheduled.maintenanceGroup', { count: hiddenSchedules.length })}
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
                  <tbody>{hiddenSchedules.map(renderRow)}</tbody>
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
          <TableFrame>
            <thead className="bg-neutral-50 dark:bg-neutral-800/50">
              <tr>
                <th scope="col" className={thClass}>
                  {t('tasks.history.columns.task')}
                </th>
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
                const failure = run.status === 'failed' ? getFailureText(run) : null
                return (
                  <tr key={run.id} className="border-t border-neutral-100 dark:border-neutral-800">
                    <th scope="row" className={`${tdClass} text-left font-medium`}>
                      {name}
                    </th>
                    <td className={`${tdClass} whitespace-nowrap`}>{formatRunTime(run.started_at)}</td>
                    <td className={`${tdClass} whitespace-nowrap`}>
                      {formatDuration(run.started_at, run.finished_at)}
                    </td>
                    <td className={tdClass}>
                      <StatusBadge status={run.status} />
                      {failure && <div className="mt-0.5 text-xs text-red-700 dark:text-red-400">{failure}</div>}
                    </td>
                    <td className={tdClass}>
                      {getTriggeredByLabel(run.triggered_by)}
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
                          onClick={() => handleCancel(run)}
                          disabled={cancelPending === run.id}
                          aria-label={t('tasks.actions.cancelRunFor', { name })}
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

      <SettingsSection title={t('tasks.settings.title')}>
        {settingsQuery.isError && <p className="text-sm text-red-600 dark:text-red-400">{t('tasks.loadError')}</p>}
        {settings && (
          <TaskSettingsForm
            settings={settings}
            affectedFor={affectedFor}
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
