import '@testing-library/jest-dom/vitest'
import type { ReactNode } from 'react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '@/api/client'
import type { TaskDefinition, TaskRun, TaskSchedule, TaskSettings, TaskWorker } from '@/api/tasks'
import AdminTasksSubTab from './AdminTasksSubTab'

const mocks = vi.hoisted(() => ({
  tasks: [] as unknown[],
  schedules: [] as unknown[],
  runs: [] as unknown[],
  workers: [] as unknown[],
  settings: null as unknown,
  cancelTaskRun: vi.fn(),
  runTaskScheduleNow: vi.fn(),
  fetchTaskRuns: vi.fn(),
  addToast: vi.fn(),
}))

vi.mock('@/api/tasks', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/tasks')>()),
  fetchTasks: vi.fn(async () => mocks.tasks),
  fetchTaskSchedules: vi.fn(async () => mocks.schedules),
  fetchTaskRuns: mocks.fetchTaskRuns,
  fetchTaskWorkers: vi.fn(async () => mocks.workers),
  fetchTaskSettings: vi.fn(async () => mocks.settings),
  putTaskSettings: vi.fn(async (s: unknown) => s),
  cancelTaskRun: mocks.cancelTaskRun,
  runTaskScheduleNow: mocks.runTaskScheduleNow,
  previewTaskSchedule: vi.fn(async () => ({ next_runs: [] })),
}))

vi.mock('@/lib/toast', () => ({
  useToast: () => ({ addToast: mocks.addToast }),
}))

function def(overrides: Partial<TaskDefinition>): TaskDefinition {
  return {
    key: 'geodata.osm_update',
    job_type: 'geodata.osm_update',
    scope: 'system',
    locality: 'cluster',
    resource: 'geodata',
    requests: ['geodata.osm_update'],
    hidden: false,
    user_schedulable: false,
    min_interval_s: 0,
    enabled: true,
    param_fields: [],
    ...overrides,
  }
}

function sched(overrides: Partial<TaskSchedule>): TaskSchedule {
  return {
    id: 'osm',
    task_key: 'geodata.osm_update',
    builtin: true,
    timing_locked: false,
    required: false,
    retired: false,
    label: null,
    params: {},
    timing: { kind: 'calendar', frequency: 'weekly', every: 1, weekday: 1, time: '03:00', timezone: 'UTC' },
    enabled: true,
    next_run_at: '2026-12-14T12:00:00Z',
    last_run_at: null,
    last_status: null,
    last_error: null,
    last_job_id: null,
    consecutive_failures: 0,
    running_job_id: null,
    rerun_requested: false,
    ...overrides,
  }
}

function run(overrides: Partial<TaskRun>): TaskRun {
  return {
    id: 'run-1',
    task_key: 'geodata.osm_update',
    schedule_id: 'osm',
    triggered_by: 'manual',
    attempt: 1,
    status: 'running',
    phase: null,
    progress_current: 0,
    progress_total: 0,
    started_at: '2026-12-08T10:00:00Z',
    finished_at: null,
    error: null,
    message_code: null,
    params: null,
    worker_id: 'w1',
    cancellable: true,
    ...overrides,
  }
}

const aliveWorker: TaskWorker = {
  worker_id: 'aaaaaaaa-1111',
  hostname: 'api-host',
  started_at: '2026-12-08T09:00:00Z',
  heartbeat_at: '2026-12-08T10:00:00Z',
  alive: true,
  runs_tasks: true,
  volumes: ['osm'],
}

const baseSettings: TaskSettings = {
  'tasks.timezone': 'UTC',
  'tasks.maintenance_window': { enabled: false, start: '00:00', end: '06:00' },
  'tasks.min_free_disk_gb': 10,
  'tasks.database_on_data_volume': true,
  'tasks.geodata_max_runtime_hours': 24,
}

function wrapper({ children }: { children: ReactNode }) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false, refetchInterval: false } } })
  return <QueryClientProvider client={qc}>{children}</QueryClientProvider>
}

describe('AdminTasksSubTab', () => {
  beforeEach(() => {
    mocks.tasks = [
      def({}),
      def({ key: 'maintenance.token_cleanup', resource: '', requests: [], hidden: true }),
      def({ key: 'maintenance.job_retention', resource: '', requests: [], hidden: true }),
    ]
    mocks.schedules = [
      sched({}),
      sched({
        id: 'tok',
        task_key: 'maintenance.token_cleanup',
        timing: { kind: 'calendar', frequency: 'daily', every: 1, time: '03:30', timezone: 'UTC' },
        last_status: 'completed',
      }),
      sched({
        id: 'ret',
        task_key: 'maintenance.job_retention',
        timing: { kind: 'calendar', frequency: 'daily', every: 1, time: '04:30', timezone: 'UTC' },
        last_status: 'completed',
      }),
    ]
    mocks.runs = []
    mocks.workers = [aliveWorker]
    mocks.settings = baseSettings
    mocks.fetchTaskRuns.mockReset()
    mocks.fetchTaskRuns.mockImplementation(async () => mocks.runs)
    mocks.cancelTaskRun.mockReset()
    mocks.runTaskScheduleNow.mockReset()
    mocks.addToast.mockReset()
  })

  it('lists visible tasks and groups hidden ones with an all-fine summary', async () => {
    render(<AdminTasksSubTab />, { wrapper })
    expect(await screen.findByRole('rowheader', { name: /Kartendaten aktualisieren/ })).toBeInTheDocument()
    expect(screen.getByText('wöchentlich Mo 03:00 UTC')).toBeInTheDocument()
    const group = screen.getByRole('button', { name: /Systemwartung \(2\)/ })
    expect(group).toHaveAttribute('aria-expanded', 'false')
    expect(within(group).getByText('alle in Ordnung')).toBeInTheDocument()
    expect(screen.queryByText('Abgelaufene Tokens löschen')).not.toBeInTheDocument()
    expect(await screen.findByText('1 Instanz führt Aufgaben aus')).toBeInTheDocument()
    expect(screen.queryByText('Keine Instanz führt Aufgaben aus')).not.toBeInTheDocument()
  })

  it('shows the banner when no alive worker runs tasks', async () => {
    mocks.workers = [
      { ...aliveWorker, alive: false },
      { ...aliveWorker, worker_id: 'b', runs_tasks: false },
    ]
    render(<AdminTasksSubTab />, { wrapper })
    expect(await screen.findByText('Keine Instanz führt Aufgaben aus')).toBeInTheDocument()
  })

  it('surfaces a failed hidden task with its localized failure text', async () => {
    mocks.schedules = [
      sched({}),
      sched({
        id: 'tok',
        task_key: 'maintenance.token_cleanup',
        last_status: 'failed',
        last_error: 'interrupted',
        last_run_at: '2026-12-08T03:30:00Z',
      }),
    ]
    render(<AdminTasksSubTab />, { wrapper })
    const group = await screen.findByRole('button', { name: /Systemwartung \(1\)/ })
    expect(group).toHaveAttribute('aria-expanded', 'true')
    expect(within(group).getByText('1 fehlgeschlagen')).toBeInTheDocument()
    expect(screen.getByRole('rowheader', { name: /Abgelaufene Tokens löschen/ })).toBeInTheDocument()
    expect(screen.getByText('Unterbrochen, weil die Instanz beendet wurde')).toBeInTheDocument()
  })

  it('prefers the run message code over the stored error and falls back to the raw error', async () => {
    mocks.schedules = [
      sched({ last_status: 'failed', last_error: 'raw failure text', last_job_id: 'run-9' }),
      sched({
        id: 'tok',
        task_key: 'maintenance.token_cleanup',
        last_status: 'failed',
        last_error: 'database unreachable',
      }),
    ]
    mocks.runs = [run({ id: 'run-9', status: 'failed', message_code: 'timeout', error: 'raw failure text' })]
    render(<AdminTasksSubTab />, { wrapper })
    expect((await screen.findAllByText('Zeitlimit überschritten')).length).toBeGreaterThan(0)
    expect(screen.getByText('database unreachable')).toBeInTheDocument()
  })

  it('notes geodata schedules outside an enabled maintenance window', async () => {
    mocks.settings = {
      ...baseSettings,
      'tasks.maintenance_window': { enabled: true, start: '00:00', end: '06:00' },
    }
    render(<AdminTasksSubTab />, { wrapper })
    const notes = await screen.findAllByText('Arbeit beginnt im Wartungsfenster ab 00:00 (UTC)')
    // In the list row and in the settings list of affected schedules.
    expect(notes.length).toBeGreaterThanOrEqual(1)
    expect(
      screen.getByText(
        'Diese Zeitpläne liegen außerhalb des Wartungsfensters. Ihre Arbeit beginnt jeweils bei der nächsten Öffnung:',
      ),
    ).toBeInTheDocument()
  })

  it('lists affected schedules when the window is switched on', async () => {
    render(<AdminTasksSubTab />, { wrapper })
    await screen.findByRole('rowheader', { name: /Kartendaten aktualisieren/ })
    expect(screen.queryByText(/außerhalb des Wartungsfensters/)).not.toBeInTheDocument()
    await userEvent.click(await screen.findByRole('switch', { name: 'Wartungsfenster' }))
    expect(await screen.findByText(/außerhalb des Wartungsfensters/)).toBeInTheDocument()
  })

  it('rejects a window with equal start and end', async () => {
    mocks.settings = {
      ...baseSettings,
      'tasks.maintenance_window': { enabled: true, start: '02:00', end: '02:00' },
    }
    render(<AdminTasksSubTab />, { wrapper })
    expect(await screen.findByText('Beginn und Ende dürfen nicht gleich sein.')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Speichern' })).toBeDisabled()
  })

  it('offers cancel only for running cancellable runs and handles not_cancellable', async () => {
    mocks.runs = [
      run({ id: 'r1' }),
      run({ id: 'r2', cancellable: false }),
      run({ id: 'r3', status: 'completed', finished_at: '2026-12-08T10:05:00Z', triggered_by: 'schedule' }),
    ]
    mocks.cancelTaskRun.mockRejectedValueOnce(
      new ApiError(409, '{"error":"not_cancellable"}', { error: 'not_cancellable' }),
    )
    render(<AdminTasksSubTab />, { wrapper })
    const buttons = await screen.findAllByRole('button', { name: /Lauf abbrechen/ })
    expect(buttons).toHaveLength(1)
    expect(screen.getAllByText('Manuell').length).toBe(2)
    expect(screen.getByRole('cell', { name: 'Zeitplan' })).toBeInTheDocument()
    await userEvent.click(buttons[0])
    expect(mocks.cancelTaskRun).toHaveBeenCalledWith('r1')
    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith(
        expect.objectContaining({ type: 'error', title: 'Dieser Lauf kann nicht abgebrochen werden.' }),
      ),
    )
  })

  it('loads more runs with the keyset cursor of the last row', async () => {
    const page = Array.from({ length: 50 }, (_, i) =>
      run({ id: `r${i}`, status: 'completed', started_at: `2026-12-08T09:${String(i).padStart(2, '0')}:00Z` }),
    )
    mocks.fetchTaskRuns.mockImplementation(async (q: { before?: string }) => (q.before ? [] : page))
    render(<AdminTasksSubTab />, { wrapper })
    await userEvent.click(await screen.findByRole('button', { name: 'Mehr laden' }))
    await waitFor(() =>
      expect(mocks.fetchTaskRuns).toHaveBeenCalledWith(
        expect.objectContaining({ before: '2026-12-08T09:49:00Z,r49', include_hidden: false }),
      ),
    )
  })

  it('shows the run-now outcome', async () => {
    mocks.runTaskScheduleNow.mockResolvedValueOnce({ status: 'queued_after_current' })
    render(<AdminTasksSubTab />, { wrapper })
    await userEvent.click(await screen.findByRole('button', { name: 'Jetzt ausführen: Kartendaten aktualisieren' }))
    expect(mocks.runTaskScheduleNow).toHaveBeenCalledWith('osm')
    expect(await screen.findByText('Läuft gerade – folgt danach')).toBeInTheDocument()
  })

  it('explains a refused run-now with the localized error code', async () => {
    mocks.runTaskScheduleNow.mockRejectedValueOnce(
      new ApiError(429, '{"error":"rate_limited"}', { error: 'rate_limited' }),
    )
    render(<AdminTasksSubTab />, { wrapper })
    await userEvent.click(await screen.findByRole('button', { name: 'Jetzt ausführen: Kartendaten aktualisieren' }))
    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith(
        expect.objectContaining({
          type: 'error',
          title: 'Lauf konnte nicht angefordert werden',
          message: 'Diese Aufgabe wurde gerade erst gestartet. Bitte versuche es später erneut.',
        }),
      ),
    )
  })
})
