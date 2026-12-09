// Admin API of the task engine: catalogue, schedules, runs, workers and settings.
// All routes live under /api/v1/admin and require an admin session.
import { ApiError, apiClient } from './client'

export type TaskScope = 'system' | 'user'
export type TaskLocality = 'cluster' | 'instance'
export type TaskResource = '' | 'geodata' | 'user_bulk'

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
   * Timing kinds admins may give schedules of the task; another kind is
   * refused with 422 `schedule_kind_not_offered`. Absent from older servers
   * (every kind but `event`).
   */
  schedule_kinds?: ScheduleKind[] | null
}

export type ScheduleKind = 'interval' | 'calendar' | 'once' | 'event'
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

export interface TaskSchedule {
  id: string
  task_key: string
  builtin: boolean
  timing_locked: boolean
  required: boolean
  retired: boolean
  label: string | null
  params: ScheduleParams | null
  timing: ScheduleTiming
  enabled: boolean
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
}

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

export interface CreateTaskScheduleRequest {
  task_key: string
  label?: string
  params: ScheduleParams
  timing: ScheduleTiming
}

export interface UpdateTaskScheduleRequest {
  label?: string
  params?: ScheduleParams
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
  include_hidden?: boolean
  limit?: number
  /** Keyset cursor from {@link taskRunCursor}. */
  before?: string
}

export const TASK_RUNS_PAGE_SIZE = 50

export async function fetchTasks(): Promise<TaskDefinition[]> {
  return (await apiClient<TaskDefinition[] | null>('/admin/tasks')) ?? []
}

export async function fetchTaskSchedules(scope?: TaskScope): Promise<TaskSchedule[]> {
  const qs = scope ? `?scope=${encodeURIComponent(scope)}` : ''
  return (await apiClient<TaskSchedule[] | null>(`/admin/task-schedules${qs}`)) ?? []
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

/** Error code of a failed admin call (`error` or `code` of the JSON body), e.g. `not_running`. */
export function taskApiErrorCode(err: unknown): string | null {
  if (!(err instanceof ApiError)) return null
  const code = err.json?.error ?? err.json?.code
  return typeof code === 'string' ? code : null
}
