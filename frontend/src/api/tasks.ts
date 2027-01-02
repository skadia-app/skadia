// API of the task engine. The admin API (catalogue, schedules, runs, workers,
// settings, database jobs) lives under /api/v1/admin and requires an admin
// session; the user API (own schedules and runs of user-schedulable tasks)
// lives under /api/v1 and requires a session (no API keys).
import { ApiError, apiClient } from './client'
import type { ReprocessFilter } from './activities'

export type TaskScope = 'system' | 'user'
export type TaskLocality = 'cluster' | 'instance'
export type TaskResource = '' | 'geodata' | 'offline_map' | 'user_bulk' | 'user_fetch'

export interface TaskParamField {
  key: string
  kind: 'enum' | 'bool'
  options?: string[]
  default: string | boolean | null
}

export interface TaskDefinition {
  key: string
  job_type: string
  scope: TaskScope
  locality: TaskLocality | string
  resource: TaskResource | string
  requests: string[] | null
  hidden: boolean
  user_schedulable: boolean
  min_interval_s: number
  /** False when the server configuration switches the task off. */
  enabled: boolean
  /** Raw configuration that switches the task off, e.g. an environment setting. */
  disabled_reason?: string
  /** Stable code of `disabled_reason`, localized under `tasks.disabledReasons`. */
  disabled_reason_code?: string
  /** Instance tasks run on every instance at this period and have no schedule row. */
  instance_every_s?: number
  param_fields: TaskParamField[] | null
  /**
   * Timing kinds admins may give schedules of the task, never empty; another
   * kind is refused with 422 `schedule_kind_not_offered`.
   */
  schedule_kinds: ScheduleKind[]
}

/** `manual` has no timing: the schedule runs only when a rule or its owner requests a run. */
export type ScheduleKind = 'interval' | 'calendar' | 'once' | 'event' | 'manual'
export type CalendarFrequency = 'daily' | 'weekly' | 'monthly'

export interface ScheduleTiming {
  kind: ScheduleKind
  interval_seconds?: number
  frequency?: CalendarFrequency
  /** Every N days, weeks or months (default 1). */
  every?: number
  /** First day of the rhythm, `YYYY-MM-DD`; required when `every > 1`. */
  anchor?: string
  /** ISO weekday, 1 = Monday. */
  weekday?: number
  day?: number
  /** Local time `HH:MM` in `timezone`. */
  time?: string
  timezone?: string
  /** RFC 3339 instant for `once`. */
  run_at?: string
  event_key?: string
}

export type ScheduleParams = Record<string, string | boolean>

/**
 * Params of a user schedule. `activities.recompute` is the only task users
 * can schedule; its params are the reprocess filter.
 */
export type UserScheduleParams = ReprocessFilter

/** Owner of a user-scope schedule or run, as the admin views show it. */
export interface TaskOwner {
  id: string
  username: string
  display_name: string | null
}

export interface TaskSchedule<P extends object = ScheduleParams> {
  id: string
  task_key: string
  builtin: boolean
  timing_locked: boolean
  required: boolean
  retired: boolean
  label: string | null
  params: P | null
  timing: ScheduleTiming
  enabled: boolean
  /** Schedule policy and persisted manual request state. Absent on older servers. */
  run_now_allowed?: boolean
  run_now_pending?: boolean
  next_run_at: string | null
  last_run_at: string | null
  /** `completed`, `failed`, `skipped`, … of the last finished run. */
  last_status: string | null
  last_error: string | null
  /** Message code and params of the last run's failure, localized like a run's. */
  last_message_code?: string | null
  last_params?: Record<string, unknown> | null
  last_job_id: string | null
  consecutive_failures: number
  running_job_id: string | null
  rerun_requested: boolean
  owner_user_id?: string | null
  /** Owner of a user-scope schedule (admin views only). */
  owner?: TaskOwner | null
  /**
   * The schedule of a user's direct start ("Starten"), which only carries
   * that one run; the user's own list leaves it out, the admin list shows it.
   */
  interactive?: boolean
}

/** A schedule of the signed-in user. */
export type UserTaskSchedule = TaskSchedule<UserScheduleParams>

export type TriggeredBy = 'schedule' | 'manual' | 'retry' | 'event' | 'start' | 'task'

export interface TaskRun {
  id: string
  task_key: string
  schedule_id: string | null
  triggered_by: TriggeredBy | string | null
  attempt: number
  status: string
  phase: string | null
  progress_current: number
  progress_total: number
  started_at: string
  finished_at: string | null
  error: string | null
  message_code: string | null
  params: Record<string, unknown> | null
  worker_id: string | null
  cancellable: boolean
  /** The run completed without doing its work; `skip_reason` says why. */
  skipped?: boolean
  skip_reason?: string | null
  /** An admin asked to cancel; the run stops at its owner's next heartbeat. */
  cancel_requested?: boolean
  /** Owner of a user-scope run (admin views only). */
  owner?: TaskOwner | null
}

export interface TaskWorker {
  worker_id: string
  hostname: string
  started_at: string
  heartbeat_at: string
  alive: boolean
  runs_tasks: boolean
  volumes: string[] | null
}

export interface MaintenanceWindow {
  enabled: boolean
  /** `HH:MM` in the zone of `tasks.timezone`. */
  start: string
  end: string
}

export interface TaskSettings {
  'tasks.timezone': string
  'tasks.maintenance_window': MaintenanceWindow
  'tasks.min_free_disk_gb': number
  'tasks.database_on_data_volume': boolean
  'tasks.geodata_max_runtime_hours': number
}

export interface CreateTaskScheduleRequest<P extends object = ScheduleParams> {
  task_key: string
  label?: string
  params: P
  timing: ScheduleTiming
}

export interface UpdateTaskScheduleRequest<P extends object = ScheduleParams> {
  label?: string
  params?: P
  timing?: ScheduleTiming
  enabled?: boolean
}

export interface RunNowResponse {
  status: 'requested' | 'queued_after_current'
}

export interface SchedulePreviewResponse {
  next_runs: string[]
}

export interface ListTaskRunsQuery {
  task_key?: string
  schedule_id?: string
  status?: string
  /** `system` for the history, `user` for runs of users' tasks; both without. */
  scope?: TaskScope
  include_hidden?: boolean
  limit?: number
  /** Keyset cursor from {@link taskRunCursor}. */
  before?: string
}

export const TASK_RUNS_PAGE_SIZE = 50

export async function fetchTasks(): Promise<TaskDefinition[]> {
  return (await apiClient<TaskDefinition[] | null>('/admin/tasks')) ?? []
}

export async function fetchTaskSchedules(scope: 'system'): Promise<TaskSchedule[]>
export async function fetchTaskSchedules(scope: 'user'): Promise<UserTaskSchedule[]>
export async function fetchTaskSchedules(scope?: TaskScope): Promise<(TaskSchedule | UserTaskSchedule)[]>
export async function fetchTaskSchedules(scope?: TaskScope): Promise<(TaskSchedule | UserTaskSchedule)[]> {
  const qs = scope ? `?scope=${encodeURIComponent(scope)}` : ''
  return (await apiClient<(TaskSchedule | UserTaskSchedule)[] | null>(`/admin/task-schedules${qs}`)) ?? []
}

export async function createTaskSchedule(req: CreateTaskScheduleRequest): Promise<TaskSchedule> {
  return apiClient<TaskSchedule>('/admin/task-schedules', { method: 'POST', body: req })
}

export async function updateTaskSchedule(id: string, req: UpdateTaskScheduleRequest): Promise<TaskSchedule> {
  return apiClient<TaskSchedule>(`/admin/task-schedules/${encodeURIComponent(id)}`, { method: 'PATCH', body: req })
}

export async function deleteTaskSchedule(id: string): Promise<void> {
  await apiClient(`/admin/task-schedules/${encodeURIComponent(id)}`, { method: 'DELETE' })
}

export async function runTaskScheduleNow(id: string): Promise<RunNowResponse> {
  return apiClient<RunNowResponse>(`/admin/task-schedules/${encodeURIComponent(id)}/run-now`, { method: 'POST' })
}

export async function previewTaskSchedule(timing: ScheduleTiming): Promise<SchedulePreviewResponse> {
  return apiClient<SchedulePreviewResponse>('/admin/task-schedules/preview', { method: 'POST', body: { timing } })
}

/** Keyset cursor of a run: `<started_at RFC 3339>,<id>`. */
export function taskRunCursor(run: Pick<TaskRun, 'started_at' | 'id'>): string {
  return `${run.started_at},${run.id}`
}

export async function fetchTaskRuns(query: ListTaskRunsQuery = {}): Promise<TaskRun[]> {
  const params = new URLSearchParams()
  if (query.task_key) params.set('task_key', query.task_key)
  if (query.schedule_id) params.set('schedule_id', query.schedule_id)
  if (query.status) params.set('status', query.status)
  if (query.scope) params.set('scope', query.scope)
  if (query.include_hidden !== undefined) params.set('include_hidden', String(query.include_hidden))
  params.set('limit', String(query.limit ?? TASK_RUNS_PAGE_SIZE))
  if (query.before) params.set('before', query.before)
  return (await apiClient<TaskRun[] | null>(`/admin/task-runs?${params.toString()}`)) ?? []
}

export async function cancelTaskRun(id: string): Promise<void> {
  await apiClient(`/admin/task-runs/${encodeURIComponent(id)}/cancel`, { method: 'POST' })
}

export async function fetchTaskWorkers(): Promise<TaskWorker[]> {
  return (await apiClient<TaskWorker[] | null>('/admin/task-workers')) ?? []
}

export async function fetchTaskSettings(): Promise<TaskSettings> {
  return apiClient<TaskSettings>('/admin/task-settings')
}

export async function putTaskSettings(settings: TaskSettings): Promise<TaskSettings> {
  return apiClient<TaskSettings>('/admin/task-settings', { method: 'PUT', body: settings })
}

/** A TimescaleDB background job (compression, retention, refresh policies); read-only. */
export interface TaskDbJob {
  job_id: number
  /** The job's application name. */
  name: string
  proc_name: string
  hypertable_name: string | null
  schedule_interval_s: number
  next_start: string | null
  last_run_started_at: string | null
  last_run_status: string | null
  total_failures: number
}

/** Database background jobs; empty when the database has none or no job views. */
export async function fetchTaskDbJobs(): Promise<TaskDbJob[]> {
  return (await apiClient<TaskDbJob[] | null>('/admin/task-db-jobs')) ?? []
}

// ── User API ────────────────────────────────────────────────────────────

/** A task the signed-in user can schedule (`GET /tasks`). */
export interface UserTaskInfo {
  key: string
  /** Timing kinds the user may give schedules of the task. */
  schedule_kinds: ScheduleKind[]
  /** Shortest rhythm of a calendar schedule, and spacing basis of `once` and run-now. */
  min_interval_s: number
  /** Shortest gap between two event-triggered runs; 0 without events. */
  event_min_interval_s: number
  /** Events a schedule of the task can follow (timing kind `event`). */
  event_keys: string[] | null
  enabled: boolean
  /** Why the server configuration switches the task off, localized under `tasks.disabledReasons`. */
  disabled_reason_code?: string
}

export interface ListUserTaskRunsQuery {
  schedule_id?: string
  status?: string
  limit?: number
  /** Keyset cursor from {@link taskRunCursor}. */
  before?: string
}

export interface CancelRunResponse {
  status: 'cancel_requested'
}

export async function fetchUserTasks(): Promise<UserTaskInfo[]> {
  return (await apiClient<UserTaskInfo[] | null>('/tasks')) ?? []
}

/** The user's own schedules; one-off schedules that are done and direct starts are left out. */
export async function fetchUserTaskSchedules(): Promise<UserTaskSchedule[]> {
  return (await apiClient<UserTaskSchedule[] | null>('/task-schedules')) ?? []
}

export async function createUserTaskSchedule(
  req: CreateTaskScheduleRequest<UserScheduleParams>,
): Promise<UserTaskSchedule> {
  return apiClient<UserTaskSchedule>('/task-schedules', { method: 'POST', body: req })
}

export async function updateUserTaskSchedule(
  id: string,
  req: UpdateTaskScheduleRequest<UserScheduleParams>,
): Promise<UserTaskSchedule> {
  return apiClient<UserTaskSchedule>(`/task-schedules/${encodeURIComponent(id)}`, { method: 'PATCH', body: req })
}

export async function deleteUserTaskSchedule(id: string): Promise<void> {
  await apiClient(`/task-schedules/${encodeURIComponent(id)}`, { method: 'DELETE' })
}

export async function runUserTaskScheduleNow(id: string): Promise<RunNowResponse> {
  return apiClient<RunNowResponse>(`/task-schedules/${encodeURIComponent(id)}/run-now`, { method: 'POST' })
}

/** Next three runs of a timing; a timing without zone uses the user's time zone. */
export async function previewUserTaskSchedule(timing: ScheduleTiming): Promise<SchedulePreviewResponse> {
  return apiClient<SchedulePreviewResponse>('/task-schedules/preview', { method: 'POST', body: { timing } })
}

export async function fetchUserTaskRuns(query: ListUserTaskRunsQuery = {}): Promise<TaskRun[]> {
  const params = new URLSearchParams()
  if (query.schedule_id) params.set('schedule_id', query.schedule_id)
  if (query.status) params.set('status', query.status)
  params.set('limit', String(query.limit ?? TASK_RUNS_PAGE_SIZE))
  if (query.before) params.set('before', query.before)
  return (await apiClient<TaskRun[] | null>(`/task-runs?${params.toString()}`)) ?? []
}

/** Cancels one of the user's own runs (also a cancellable job of the jobs popover). */
export async function cancelUserTaskRun(id: string): Promise<CancelRunResponse> {
  return apiClient<CancelRunResponse>(`/task-runs/${encodeURIComponent(id)}/cancel`, { method: 'POST' })
}

/** Schedule calls of the editor, for the admin or the user API. */
export interface TaskScheduleClient<P extends object = ScheduleParams> {
  create(req: CreateTaskScheduleRequest<P>): Promise<TaskSchedule<P>>
  update(id: string, req: UpdateTaskScheduleRequest<P>): Promise<TaskSchedule<P>>
  preview(timing: ScheduleTiming): Promise<SchedulePreviewResponse>
}

export const adminTaskScheduleClient: TaskScheduleClient = {
  create: createTaskSchedule,
  update: updateTaskSchedule,
  preview: previewTaskSchedule,
}

export const userTaskScheduleClient: TaskScheduleClient<UserScheduleParams> = {
  create: createUserTaskSchedule,
  update: updateUserTaskSchedule,
  preview: previewUserTaskSchedule,
}

/** Key of the recompute job users schedule. */
export const RECOMPUTE_TASK_KEY = 'activities.recompute'

/** Query key of the system task schedules (admin). */
export const TASK_SCHEDULES_KEY = ['admin-task-schedules'] as const

/** Query key of the task engine settings (admin). */
export const TASK_SETTINGS_KEY = ['admin-task-settings'] as const

/** Query key of the user's own schedules; refreshed after a schedule was planned. */
export const USER_TASK_SCHEDULES_QUERY_KEY = ['user-task-schedules'] as const

// ── Errors ──────────────────────────────────────────────────────────────

/** Error code of a failed task API call (`error` or `code` of the JSON body), e.g. `not_running`. */
export function taskApiErrorCode(err: unknown): string | null {
  if (!(err instanceof ApiError)) return null
  const code = err.json?.error ?? err.json?.code
  return typeof code === 'string' ? code : null
}

/**
 * Details of a failed task API call: the `details` object of the JSON body,
 * else the body itself (e.g. `limit` of `schedule_limit`).
 */
export function taskApiErrorDetails(err: unknown): Record<string, unknown> {
  if (!(err instanceof ApiError) || !err.json) return {}
  const details = err.json.details
  if (details && typeof details === 'object' && !Array.isArray(details)) return details as Record<string, unknown>
  return err.json
}

/** Errors of the user schedule API with their own text under `workshopTasks.errors`. */
export const USER_TASK_ERROR_CODES = [
  'schedule_limit',
  'interval_below_minimum',
  'once_too_close',
  'event_schedule_exists',
  'rate_limited',
] as const

/** i18n key and params of an error text. */
export interface TaskErrorText {
  key: string
  params: Record<string, unknown>
}

function positiveNumber(value: unknown): number | null {
  return typeof value === 'number' && Number.isFinite(value) && value > 0 ? value : null
}

/**
 * Text of a failed user schedule call: the `workshopTasks.errors` key of a
 * code from {@link USER_TASK_ERROR_CODES} with its plural count (the
 * limit, the minimum rhythm in days, the minimum gap in hours, each
 * rounded up), or null for any other error (the caller falls back to the
 * `tasks.errors` texts). Without a count the key's plain text applies.
 */
export function userTaskErrorText(err: unknown): TaskErrorText | null {
  const code = taskApiErrorCode(err)
  if (!code || !(USER_TASK_ERROR_CODES as readonly string[]).includes(code)) return null
  const key = `workshopTasks.errors.${code}`
  const details = taskApiErrorDetails(err)
  let count: number | null = null
  if (code === 'schedule_limit') count = positiveNumber(details.limit)
  if (code === 'interval_below_minimum') {
    const seconds = positiveNumber(details.min_interval_s)
    count = seconds === null ? null : Math.ceil(seconds / 86400)
  }
  if (code === 'once_too_close') {
    const seconds = positiveNumber(details.min_gap_s)
    count = seconds === null ? null : Math.ceil(seconds / 3600)
  }
  return { key, params: count === null ? {} : { count } }
}
