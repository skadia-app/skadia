// Werkstatt page "Geplante Aufgaben": the user's own schedules (one-off and
// recurring recomputes) with their next and last run, the switch that
// recomputes affected activities after map data updates (an event schedule),
// and the history of the user's runs.
import { useId, useMemo, useState } from 'react'
import { useInfiniteQuery, useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { Link } from 'react-router-dom'
import { Ban, Check, CircleMinus, RefreshCw, X } from 'lucide-react'
import ConfirmModal from '@/components/ConfirmModal'
import Toggle from '@/components/Toggle'
import { Spinner } from '@/components/ui/Spinner'
import { analysisModuleLabelKeyForScope } from '@/components/ScopeCheckboxList'
import TaskScheduleEditor from '@/pages/settings/TaskScheduleEditor'
import { isSupportedLanguage, FALLBACK_LANGUAGE } from '@/i18n/languages'
import { sportLabel } from '@/lib/sportTaxonomy'
import { useToast } from '@/lib/toast'
import { useCurrentUserId } from '@/providers/UserProvider'
import {
  RECOMPUTE_TASK_KEY,
  TASK_RUNS_PAGE_SIZE,
  USER_TASK_SCHEDULES_QUERY_KEY,
  cancelUserTaskRun,
  createUserTaskSchedule,
  deleteUserTaskSchedule,
  fetchUserTaskRuns,
  fetchUserTaskSchedules,
  fetchUserTasks,
  runUserTaskScheduleNow,
  taskApiErrorCode,
  taskRunCursor,
  updateUserTaskSchedule,
  userTaskErrorText,
  type TaskRun,
  type UserScheduleParams,
  type UserTaskInfo,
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
  getTaskLabel,
  getTriggeredByLabel,
  runDisplayStatus,
  scheduleDisplayStatus,
  type RunMessage,
} from '@/lib/taskLabels'
import { browserTimeZone, pendingRunNowStatus, type RunNowSnapshot, type ScheduleFrequency } from '@/lib/taskSchedule'

/** Query key prefix of the user's own runs. */
export const USER_TASK_RUNS_QUERY_KEY = ['user-task-runs'] as const

/** Event of the switch: the server loaded new map data for some areas. */
export const GEODATA_CHANGED_EVENT = 'geodata.changed'

/**
 * Refresh while a run of the user is active. Without an active run nothing
 * polls: the start and end of a run refresh the lists (see useActiveJobs),
 * and so does returning to the tab.
 */
export const ACTIVE_POLL_MS = 5_000
/** Retry rhythm after a failed refresh of an active run's state. */
export const ERROR_POLL_MS = 30_000

/**
 * Interval of the next refresh: while a run is active, scaled by the pages
 * the query loads so that the request rate stays the same however far the
 * history was loaded; after a failed refresh of an active view, slow; else none.
 */
export function pollInterval(active: boolean, failed: boolean, pages = 1): number | false {
  if (!active) return false
  if (failed) return ERROR_POLL_MS
  return ACTIVE_POLL_MS * Math.max(1, pages)
}

/** Users edit recurring recomputes weekly or monthly. */
const USER_FREQUENCIES: readonly ScheduleFrequency[] = ['weekly', 'monthly']

const secondaryButtonClass =
  'px-2.5 py-1 rounded-lg text-xs font-medium border border-neutral-300 dark:border-neutral-600 text-neutral-700 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800 disabled:opacity-50 disabled:cursor-not-allowed transition-colors cursor-pointer whitespace-nowrap'
const thClass =
  'px-3 py-2 text-left text-xs font-medium uppercase tracking-wide text-neutral-500 dark:text-neutral-400 whitespace-nowrap'
const tdClass = 'px-3 py-2 align-top text-sm text-neutral-800 dark:text-neutral-200'
const errorNoteClass =
  'flex flex-wrap items-center gap-2 rounded-lg border px-3 py-2 text-sm bg-red-50 dark:bg-red-950/30 border-red-200 dark:border-red-800 text-red-800 dark:text-red-200'

/** The schedule behind the switch: the recompute that follows map data updates. */
export function isAfterMapUpdatesSchedule(schedule: Pick<UserTaskSchedule, 'task_key' | 'timing'>): boolean {
  return (
    schedule.task_key === RECOMPUTE_TASK_KEY &&
    schedule.timing.kind === 'event' &&
    schedule.timing.event_key === GEODATA_CHANGED_EVENT
  )
}

/**
 * Whether a schedule can be run now: event schedules run only when their
 * event arrives (the server refuses run-now with `run_now_not_offered`).
 */
export function offersRunNow(schedule: Pick<UserTaskSchedule, 'timing'>): boolean {
  return schedule.timing.kind !== 'event'
}

/** Whether the task offers the switch: it can follow map data updates. */
function offersAfterMapUpdates(task: UserTaskInfo | undefined): boolean {
  return Boolean(task?.event_keys?.includes(GEODATA_CHANGED_EVENT))
}

/** Listed schedules: enabled ones by their next run, then disabled ones. */
function compareSchedules(a: UserTaskSchedule, b: UserTaskSchedule): number {
  if (a.enabled !== b.enabled) return a.enabled ? -1 : 1
  const an = a.next_run_at ? Date.parse(a.next_run_at) : Number.POSITIVE_INFINITY
  const bn = b.next_run_at ? Date.parse(b.next_run_at) : Number.POSITIVE_INFINITY
  if (an !== bn) return an - bn
  return a.id.localeCompare(b.id)
}

// ── Status display ───────────────────────────────────────────────────────────

function StatusBadge({ status }: { status: string | null | undefined }) {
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
      {getRunStatusLabel(status)}
    </span>
  )
}

function MessageLine({ message, tone }: { message: RunMessage; tone: 'error' | 'note' }) {
  return (
    <div
      className={`mt-0.5 text-xs ${tone === 'error' ? 'text-red-700 dark:text-red-400' : 'text-neutral-600 dark:text-neutral-400'}`}
    >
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

/** What a recompute schedule covers: activities, sports, file format, period and scopes. */
function useCoverage() {
  const { t, i18n } = useTranslation()
  const language = isSupportedLanguage(i18n.language) ? i18n.language : FALLBACK_LANGUAGE
  return (params: UserScheduleParams | null): string[] => {
    const p = params ?? {}
    const parts: string[] = []
    if (p.ids && p.ids.length > 0) parts.push(t('workshopTasks.covers.selection', { count: p.ids.length }))
    else if (p.sport_types && p.sport_types.length > 0)
      parts.push(p.sport_types.map(sport => sportLabel(sport, null, { language })).join(', '))
    else parts.push(t('workshopTasks.covers.all'))
    if (p.format) parts.push(p.format.toUpperCase())
    const date = (iso: string) => {
      const d = new Date(iso)
      return Number.isNaN(d.getTime()) ? iso : new Intl.DateTimeFormat(i18n.language, { dateStyle: 'medium' }).format(d)
    }
    if (p.after) parts.push(t('workshopTasks.covers.after', { date: date(p.after) }))
    if (p.before) parts.push(t('workshopTasks.covers.before', { date: date(p.before) }))
    const scopes =
      p.scope && p.scope.length > 0
        ? p.scope
            .map(key => {
              const scopeKey = `reprocessScopes.items.${key}.label`
              return t(i18n.exists(scopeKey) ? scopeKey : analysisModuleLabelKeyForScope(key))
            })
            .join(', ')
        : t('workshopTasks.covers.allScopes')
    parts.push(t('workshopTasks.covers.scope', { scopes }))
    return parts
  }
}

// ── Schedules ────────────────────────────────────────────────────────────────

interface ScheduleItemProps {
  schedule: UserTaskSchedule
  task: UserTaskInfo | undefined
  coverage: string[]
  lastRun: TaskRun | undefined
  runNowState: 'requested' | 'queued_after_current' | undefined
  runNowPending: boolean
  onRunNow: (schedule: UserTaskSchedule) => void
  onEdit: (schedule: UserTaskSchedule) => void
  onDelete: (schedule: UserTaskSchedule) => void
}

function ScheduleItem({
  schedule,
  task,
  coverage,
  lastRun,
  runNowState,
  runNowPending,
  onRunNow,
  onEdit,
  onDelete,
}: ScheduleItemProps) {
  const { t } = useTranslation()
  const name = schedule.label || getTaskLabel(schedule.task_key)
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
  const zone = browserTimeZone()

  return (
    <li className="space-y-3 p-4">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div className="min-w-0 space-y-0.5">
          <h3 className="text-sm font-medium text-neutral-900 dark:text-neutral-100">{name}</h3>
          <p className="text-sm text-neutral-700 dark:text-neutral-300">{describeTiming(schedule.timing, zone)}</p>
          <p className="text-xs text-neutral-500 dark:text-neutral-400">{coverage.join(' · ')}</p>
          {task && taskOff && (
            <p className="text-xs text-amber-700 dark:text-amber-400">{getDisabledReason(task).text}</p>
          )}
        </div>
        <div className="flex flex-wrap gap-1.5">
          {offersRunNow(schedule) && (
            <button
              type="button"
              className={secondaryButtonClass}
              onClick={() => onRunNow(schedule)}
              disabled={!schedule.enabled || taskOff || runNowPending}
              aria-label={t('tasks.actions.runNowFor', { name })}
            >
              {runNowPending && <Spinner className="mr-1 inline h-3 w-3" />}
              {t('workshopTasks.runNow')}
            </button>
          )}
          <button
            type="button"
            className={secondaryButtonClass}
            onClick={() => onEdit(schedule)}
            disabled={!task}
            aria-label={t('tasks.actions.editFor', { name })}
          >
            {t('workshopTasks.edit')}
          </button>
          <button
            type="button"
            className={secondaryButtonClass}
            onClick={() => onDelete(schedule)}
            aria-label={t('workshopTasks.deleteFor', { name })}
          >
            {t('workshopTasks.delete')}
          </button>
        </div>
      </div>
      <dl className="grid grid-cols-1 gap-x-6 gap-y-1 text-sm sm:grid-cols-3">
        <div>
          <dt className="text-xs text-neutral-500 dark:text-neutral-400">{t('workshopTasks.nextRun')}</dt>
          <dd className="text-neutral-800 dark:text-neutral-200">
            {!schedule.enabled
              ? t('tasks.scheduled.disabled')
              : running
                ? t('tasks.scheduled.running')
                : formatRunTime(schedule.next_run_at)}
            {offReason && <div className="mt-0.5 text-xs text-neutral-500 dark:text-neutral-400">{offReason}</div>}
          </dd>
        </div>
        <div>
          <dt className="text-xs text-neutral-500 dark:text-neutral-400">{t('workshopTasks.lastRun')}</dt>
          <dd className="text-neutral-800 dark:text-neutral-200">
            {schedule.last_run_at ? formatRunTime(schedule.last_run_at) : t('tasks.scheduled.never')}
          </dd>
        </div>
        <div>
          <dt className="text-xs text-neutral-500 dark:text-neutral-400">{t('tasks.scheduled.columns.result')}</dt>
          <dd className="text-neutral-800 dark:text-neutral-200">
            {running ? (
              <StatusBadge status="running" />
            ) : lastStatus ? (
              <StatusBadge status={lastStatus} />
            ) : (
              t('tasks.empty')
            )}
            {failure && <MessageLine message={failure} tone="error" />}
            {skipNote && <div className="mt-0.5 text-xs text-neutral-500 dark:text-neutral-400">{skipNote}</div>}
            {note && <MessageLine message={note} tone="note" />}
            {runNowState && (
              <div className="mt-0.5 text-xs text-neutral-500 dark:text-neutral-400">
                {runNowState === 'queued_after_current' ? t('tasks.runNow.queued') : t('tasks.runNow.requested')}
              </div>
            )}
          </dd>
        </div>
      </dl>
    </li>
  )
}

// ── Switch: after map data updates ───────────────────────────────────────────

interface AfterMapUpdatesProps {
  task: UserTaskInfo
  schedule: UserTaskSchedule | undefined
  /** The schedules are loaded, so the switch shows the real state. */
  ready: boolean
  pending: boolean
  onChange: (on: boolean) => void
}

function AfterMapUpdatesSwitch({ task, schedule, ready, pending, onChange }: AfterMapUpdatesProps) {
  const { t } = useTranslation()
  const idBase = useId()
  const hintId = `${idBase}-hint`
  const reasonId = `${idBase}-reason`
  const on = Boolean(schedule?.enabled)
  const taskOff = !task.enabled
  const running = Boolean(schedule?.running_job_id)
  // Why the last run ended as it did: its failure, or the reason it skipped.
  const lastStatus = schedule ? scheduleDisplayStatus(schedule) : null
  const offReason = schedule ? getScheduleOffReason(schedule) : null
  const lastFailure = schedule && lastStatus === 'failed' && !offReason ? getScheduleFailure(schedule) : null
  const lastSkipNote =
    schedule && lastStatus === 'skipped' && !offReason ? getSkipReasonText(schedule.last_error) : null
  const lastTime = running ? t('tasks.scheduled.running') : formatRunTime(schedule?.last_run_at)
  return (
    <section className="rounded-xl border border-neutral-200 dark:border-neutral-800 p-5">
      <div className="flex items-start gap-4">
        <div className="min-w-0 flex-1 space-y-1">
          <h2 className="text-base font-medium text-neutral-900 dark:text-neutral-100">
            {t('workshopTasks.afterMapUpdates.label')}
          </h2>
          <p id={hintId} className="text-sm text-neutral-500 dark:text-neutral-400">
            {t('workshopTasks.afterMapUpdates.hint')}
          </p>
          {taskOff && (
            <p id={reasonId} className="text-sm text-amber-700 dark:text-amber-400">
              {getDisabledReason(task).text}
            </p>
          )}
          {offReason && <p className="text-sm text-neutral-500 dark:text-neutral-400">{offReason}</p>}
          {schedule && (running || schedule.last_run_at) && (
            <div className="text-xs text-neutral-500 dark:text-neutral-400">
              <p>
                {!running && lastStatus
                  ? t('workshopTasks.afterMapUpdates.lastRunStatus', {
                      time: lastTime,
                      status: getRunStatusLabel(lastStatus),
                    })
                  : t('workshopTasks.afterMapUpdates.lastRunTime', { time: lastTime })}
              </p>
              {!running && lastFailure && <MessageLine message={lastFailure} tone="error" />}
              {!running && lastSkipNote && <p>{lastSkipNote}</p>}
            </div>
          )}
        </div>
        <div className="flex items-center gap-2 pt-0.5">
          {pending && <Spinner className="h-4 w-4" />}
          <Toggle
            checked={on}
            onChange={onChange}
            disabled={!ready || pending || (taskOff && !on)}
            aria-label={t('workshopTasks.afterMapUpdates.label')}
            aria-describedby={taskOff ? `${hintId} ${reasonId}` : hintId}
          />
        </div>
      </div>
    </section>
  )
}

// ── Run history ──────────────────────────────────────────────────────────────

interface RunHistoryProps {
  runs: TaskRun[]
  cancelPending: string | null
  cancelRequested: ReadonlySet<string>
  onCancel: (run: TaskRun) => void
}

function RunHistory({ runs, cancelPending, cancelRequested, onCancel }: RunHistoryProps) {
  const { t } = useTranslation()
  return (
    <div className="overflow-x-auto rounded-lg border border-neutral-200 dark:border-neutral-800">
      <table className="min-w-full">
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
            const status = runDisplayStatus(run)
            const failure = status === 'failed' ? getFailure(run) : null
            const skipNote = status === 'skipped' ? getSkipReasonText(run.skip_reason) : null
            const note =
              status === 'completed' || status === 'failed' || status === 'cancelled' ? getRunNote(run) : null
            const cancelling = run.status === 'running' && (run.cancel_requested || cancelRequested.has(run.id))
            return (
              <tr key={run.id} className="border-t border-neutral-100 dark:border-neutral-800">
                <th scope="row" className={`${tdClass} text-left font-medium`}>
                  {name}
                </th>
                <td className={`${tdClass} whitespace-nowrap`}>{formatRunTime(run.started_at)}</td>
                <td className={`${tdClass} whitespace-nowrap`}>{formatDuration(run.started_at, run.finished_at)}</td>
                <td className={tdClass}>
                  <StatusBadge status={status} />
                  {run.status === 'running' && run.progress_total > 0 && (
                    <div className="mt-0.5 text-xs text-neutral-500 dark:text-neutral-400">
                      {t('workshopTasks.progress', { current: run.progress_current, total: run.progress_total })}
                    </div>
                  )}
                  {failure && <MessageLine message={failure} tone="error" />}
                  {skipNote && <div className="mt-0.5 text-xs text-neutral-500 dark:text-neutral-400">{skipNote}</div>}
                  {note && <MessageLine message={note} tone="note" />}
                  {cancelling && (
                    <div className="mt-0.5 text-xs text-neutral-500 dark:text-neutral-400">
                      {t('tasks.cancel.requested')}
                    </div>
                  )}
                </td>
                <td className={tdClass}>
                  {run.triggered_by === 'event'
                    ? t('workshopTasks.triggerMapUpdate')
                    : getTriggeredByLabel(run.triggered_by)}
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
                      className={secondaryButtonClass}
                      onClick={() => onCancel(run)}
                      disabled={cancelPending === run.id || cancelling}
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
      </table>
    </div>
  )
}

// ── Page ─────────────────────────────────────────────────────────────────────

function LoadingNote() {
  const { t } = useTranslation()
  return (
    <div role="status" className="flex items-center gap-2 text-sm text-neutral-500 dark:text-neutral-400">
      <Spinner className="h-4 w-4" />
      {t('common.loading')}
    </div>
  )
}

function LoadError({ onRetry }: { onRetry: () => void }) {
  const { t } = useTranslation()
  return (
    <div role="alert" className={errorNoteClass}>
      <span>{t('tasks.loadError')}</span>
      <button type="button" onClick={onRetry} className="font-medium underline cursor-pointer">
        {t('common.retry')}
      </button>
    </div>
  )
}

export default function WorkshopTasksPage() {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const queryClient = useQueryClient()
  const userId = useCurrentUserId()
  const coverageOf = useCoverage()

  function errorText(err: unknown): string {
    const text = userTaskErrorText(err)
    return text ? t(text.key, text.params) : getTaskApiErrorText(err)
  }

  const schedulesKey = useMemo(() => [...USER_TASK_SCHEDULES_QUERY_KEY, userId], [userId])
  const runsKey = useMemo(() => [...USER_TASK_RUNS_QUERY_KEY, userId], [userId])

  const [editing, setEditing] = useState<UserTaskSchedule | null>(null)
  const [deleting, setDeleting] = useState<UserTaskSchedule | null>(null)
  const [deletePending, setDeletePending] = useState(false)
  const [runNowStates, setRunNowStates] = useState<Record<string, RunNowSnapshot>>({})
  const [runNowPending, setRunNowPending] = useState<string | null>(null)
  const [switchPending, setSwitchPending] = useState(false)
  const [cancelPending, setCancelPending] = useState<string | null>(null)
  const [cancelRequested, setCancelRequested] = useState<ReadonlySet<string>>(() => new Set())

  const tasksQuery = useQuery({ queryKey: ['user-tasks', userId], queryFn: fetchUserTasks })
  const schedulesQuery = useQuery({
    queryKey: schedulesKey,
    queryFn: fetchUserTaskSchedules,
    staleTime: 0,
    refetchInterval: query =>
      pollInterval(
        (query.state.data ?? []).some(s => s.running_job_id),
        query.state.status === 'error',
      ),
  })
  const runsQuery = useInfiniteQuery({
    queryKey: runsKey,
    queryFn: ({ pageParam }) => fetchUserTaskRuns({ limit: TASK_RUNS_PAGE_SIZE, before: pageParam || undefined }),
    initialPageParam: '',
    getNextPageParam: lastPage =>
      lastPage.length >= TASK_RUNS_PAGE_SIZE ? taskRunCursor(lastPage[lastPage.length - 1]) : undefined,
    staleTime: 0,
    refetchInterval: query => {
      const pages = query.state.data?.pages ?? []
      return pollInterval(
        pages.some(page => page.some(run => run.status === 'running')),
        query.state.status === 'error',
        pages.length,
      )
    },
  })

  const tasksByKey = useMemo(() => new Map((tasksQuery.data ?? []).map(task => [task.key, task])), [tasksQuery.data])
  const recomputeTask = tasksByKey.get(RECOMPUTE_TASK_KEY)
  const runs = useMemo(() => (runsQuery.data?.pages ?? []).flat(), [runsQuery.data])
  const runsById = useMemo(() => new Map(runs.map(run => [run.id, run])), [runs])

  const allSchedules = schedulesQuery.data ?? []
  const switchSchedule = allSchedules.find(isAfterMapUpdatesSchedule)
  const schedules = useMemo(
    () =>
      (schedulesQuery.data ?? []).filter(s => !isAfterMapUpdatesSchedule(s) && !s.interactive).sort(compareSchedules),
    [schedulesQuery.data],
  )

  function refreshAll() {
    void queryClient.invalidateQueries({ queryKey: schedulesKey })
    void queryClient.invalidateQueries({ queryKey: runsKey })
  }

  function storeSchedule(saved: UserTaskSchedule) {
    queryClient.setQueryData<UserTaskSchedule[]>(schedulesKey, prev => {
      const list = prev ?? []
      return list.some(s => s.id === saved.id) ? list.map(s => (s.id === saved.id ? saved : s)) : [...list, saved]
    })
  }

  async function handleRunNow(schedule: UserTaskSchedule) {
    setRunNowPending(schedule.id)
    try {
      const res = await runUserTaskScheduleNow(schedule.id)
      const status = res?.status ?? 'requested'
      setRunNowStates(prev => ({
        ...prev,
        [schedule.id]: { status, runningJobId: schedule.running_job_id, lastRunAt: schedule.last_run_at },
      }))
      addToast({
        type: 'info',
        title: status === 'queued_after_current' ? t('tasks.runNow.queued') : t('tasks.runNow.requested'),
      })
      refreshAll()
    } catch (err) {
      addToast({ type: 'error', title: t('tasks.runNow.failed'), message: errorText(err), duration: 0 })
      void queryClient.invalidateQueries({ queryKey: schedulesKey })
    } finally {
      setRunNowPending(null)
    }
  }

  async function handleDelete(schedule: UserTaskSchedule) {
    setDeletePending(true)
    try {
      await deleteUserTaskSchedule(schedule.id)
      queryClient.setQueryData<UserTaskSchedule[]>(schedulesKey, prev => prev?.filter(s => s.id !== schedule.id))
      addToast({ type: 'success', title: t('workshopTasks.deleted') })
      setDeleting(null)
    } catch (err) {
      addToast({ type: 'error', title: t('workshopTasks.deleteFailed'), message: errorText(err), duration: 0 })
    } finally {
      setDeletePending(false)
      void queryClient.invalidateQueries({ queryKey: schedulesKey })
    }
  }

  /**
   * The server already holds the event schedule that this page did not know
   * (changed in another tab): load the list and switch that one on. False
   * when it cannot be found or switched on.
   */
  async function adoptExistingSwitchSchedule(): Promise<boolean> {
    try {
      const fresh = await queryClient.fetchQuery({
        queryKey: schedulesKey,
        queryFn: fetchUserTaskSchedules,
        staleTime: 0,
      })
      const existing = fresh.find(isAfterMapUpdatesSchedule)
      if (!existing) return false
      if (!existing.enabled) storeSchedule(await updateUserTaskSchedule(existing.id, { enabled: true }))
      return true
    } catch {
      return false
    }
  }

  async function handleSwitch(on: boolean) {
    setSwitchPending(true)
    try {
      // Switching off keeps the schedule (disabled; a pending map update is
      // dropped), so switching on again re-enables the same schedule.
      const saved = switchSchedule
        ? await updateUserTaskSchedule(switchSchedule.id, { enabled: on })
        : on
          ? await createUserTaskSchedule({
              task_key: RECOMPUTE_TASK_KEY,
              params: {},
              timing: { kind: 'event', event_key: GEODATA_CHANGED_EVENT },
            })
          : null
      if (saved) storeSchedule(saved)
    } catch (err) {
      if (on && taskApiErrorCode(err) === 'event_schedule_exists' && (await adoptExistingSwitchSchedule())) return
      addToast({
        type: 'error',
        title: t('workshopTasks.afterMapUpdates.saveFailed'),
        message: errorText(err),
        duration: 0,
      })
    } finally {
      setSwitchPending(false)
      void queryClient.invalidateQueries({ queryKey: schedulesKey })
    }
  }

  async function handleCancel(run: TaskRun) {
    setCancelPending(run.id)
    try {
      await cancelUserTaskRun(run.id)
      setCancelRequested(prev => new Set(prev).add(run.id))
      addToast({ type: 'info', title: t('tasks.cancel.requested') })
    } catch (err) {
      addToast(getCancelErrorToast(err))
    } finally {
      setCancelPending(null)
      refreshAll()
    }
  }

  const emptyNote = (
    <div className="space-y-2 text-sm text-neutral-500 dark:text-neutral-400">
      <p>{t('workshopTasks.empty')}</p>
      <Link to="/workshop/reprocess" className="inline-block font-medium text-accent-DEFAULT hover:underline">
        {t('workshopTasks.openReprocess')}
      </Link>
    </div>
  )

  return (
    <div className="space-y-6">
      <div className="space-y-1">
        <div className="flex items-center gap-3">
          <Link
            to="/workshop"
            className="text-sm text-neutral-500 dark:text-neutral-400 hover:text-neutral-900 dark:hover:text-neutral-200 transition-colors"
          >
            &#8592; {t('workshopOperations.workshop.title')}
          </Link>
          <h1 className="text-2xl font-semibold text-neutral-900 dark:text-neutral-100">{t('workshopTasks.title')}</h1>
        </div>
        <p className="text-sm text-neutral-500 dark:text-neutral-400">{t('workshopTasks.description')}</p>
      </div>

      {tasksQuery.isError && <LoadError onRetry={() => void tasksQuery.refetch()} />}
      {recomputeTask && offersAfterMapUpdates(recomputeTask) && (
        <AfterMapUpdatesSwitch
          task={recomputeTask}
          schedule={switchSchedule}
          ready={schedulesQuery.isSuccess}
          pending={switchPending}
          onChange={on => void handleSwitch(on)}
        />
      )}

      <section className="space-y-3" aria-labelledby="workshop-tasks-schedules">
        <h2 id="workshop-tasks-schedules" className="text-lg font-medium text-neutral-900 dark:text-neutral-100">
          {t('workshopTasks.schedules')}
        </h2>
        {schedulesQuery.isPending && <LoadingNote />}
        {schedulesQuery.isError && <LoadError onRetry={() => void schedulesQuery.refetch()} />}
        {schedulesQuery.isSuccess && schedules.length === 0 && emptyNote}
        {schedules.length > 0 && (
          <>
            <ul className="divide-y divide-neutral-200 dark:divide-neutral-800 rounded-xl border border-neutral-200 dark:border-neutral-800">
              {schedules.map(schedule => (
                <ScheduleItem
                  key={schedule.id}
                  schedule={schedule}
                  task={tasksByKey.get(schedule.task_key)}
                  coverage={coverageOf(schedule.params)}
                  lastRun={schedule.last_job_id ? runsById.get(schedule.last_job_id) : undefined}
                  runNowState={pendingRunNowStatus(runNowStates[schedule.id], schedule)}
                  runNowPending={runNowPending === schedule.id}
                  onRunNow={s => void handleRunNow(s)}
                  onEdit={setEditing}
                  onDelete={setDeleting}
                />
              ))}
            </ul>
            <Link to="/workshop/reprocess" className="inline-block text-sm text-accent-DEFAULT hover:underline">
              {t('workshopTasks.openReprocess')}
            </Link>
          </>
        )}
      </section>

      <section className="space-y-3" aria-labelledby="workshop-tasks-history">
        <h2 id="workshop-tasks-history" className="text-lg font-medium text-neutral-900 dark:text-neutral-100">
          {t('workshopTasks.history')}
        </h2>
        {runsQuery.isPending && <LoadingNote />}
        {runsQuery.isError && <LoadError onRetry={() => void runsQuery.refetch()} />}
        {runsQuery.isSuccess && runs.length === 0 && (
          <p className="text-sm text-neutral-500 dark:text-neutral-400">{t('tasks.history.emptyList')}</p>
        )}
        {runs.length > 0 && (
          <RunHistory
            runs={runs}
            cancelPending={cancelPending}
            cancelRequested={cancelRequested}
            onCancel={run => void handleCancel(run)}
          />
        )}
        {runsQuery.hasNextPage && (
          <button
            type="button"
            className={secondaryButtonClass}
            onClick={() => void runsQuery.fetchNextPage()}
            disabled={runsQuery.isFetchingNextPage}
          >
            {t('tasks.actions.loadMore')}
          </button>
        )}
      </section>

      {editing && (
        <TaskScheduleEditor
          client="user"
          schedule={editing}
          task={tasksByKey.get(editing.task_key)}
          frequencies={USER_FREQUENCIES}
          defaultZone={browserTimeZone()}
          description={coverageOf(editing.params).join(' · ')}
          onClose={() => setEditing(null)}
          onSaved={saved => {
            storeSchedule(saved)
            setEditing(null)
            void queryClient.invalidateQueries({ queryKey: schedulesKey })
          }}
        />
      )}

      {deleting && (
        <ConfirmModal
          title={t('workshopTasks.deleteTitle')}
          message={t('workshopTasks.deleteConfirm')}
          confirmLabel={t('workshopTasks.delete')}
          isPending={deletePending}
          onConfirm={() => void handleDelete(deleting)}
          onClose={() => setDeleting(null)}
        />
      )}
    </div>
  )
}
