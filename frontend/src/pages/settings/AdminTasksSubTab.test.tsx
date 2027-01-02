import '@testing-library/jest-dom/vitest'
import type { ReactNode } from 'react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '@/api/client'
import type {
  TaskDbJob,
  TaskDefinition,
  TaskRun,
  TaskSchedule,
  TaskSettings,
  TaskWorker,
  UserTaskSchedule,
} from '@/api/tasks'
import { getTaskLabel } from '@/lib/taskLabels'
import AdminTasksSubTab from './AdminTasksSubTab'
import { dbJobRunStatus } from './adminTasks/DbJobsSection'
import { isListedUserSchedule } from './adminTasks/UserTasksPanel'

const mocks = vi.hoisted(() => ({
  tasks: [] as unknown[],
  schedules: [] as unknown[],
  userSchedules: [] as unknown[],
  runs: [] as unknown[],
  userRuns: [] as unknown[],
  dbJobs: [] as unknown[],
  workers: [] as unknown[],
  settings: null as unknown,
  cancelTaskRun: vi.fn(),
  runTaskScheduleNow: vi.fn(),
  fetchTaskRuns: vi.fn(),
  fetchTaskSchedules: vi.fn(),
  fetchTaskDbJobs: vi.fn(),
  updateTaskSchedule: vi.fn(),
  putTaskSettings: vi.fn(),
  addToast: vi.fn(),
}))

vi.mock('@/api/tasks', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/tasks')>()),
  fetchTasks: vi.fn(async () => mocks.tasks),
  fetchTaskSchedules: mocks.fetchTaskSchedules,
  fetchTaskRuns: mocks.fetchTaskRuns,
  fetchTaskDbJobs: mocks.fetchTaskDbJobs,
  updateTaskSchedule: mocks.updateTaskSchedule,
  fetchTaskWorkers: vi.fn(async () => mocks.workers),
  fetchTaskSettings: vi.fn(async () => mocks.settings),
  putTaskSettings: mocks.putTaskSettings,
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
    schedule_kinds: ['once', 'interval', 'calendar'],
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

/** A user's monthly recompute of one sport. */
function userSched(overrides: Partial<UserTaskSchedule & { interactive?: boolean }>): UserTaskSchedule {
  return {
    ...(sched({}) as unknown as UserTaskSchedule),
    id: 'us-1',
    task_key: 'activities.recompute',
    builtin: false,
    params: { sport_types: ['cycling'] },
    timing: { kind: 'calendar', frequency: 'monthly', every: 1, day: 1, time: '04:00', timezone: 'Europe/Berlin' },
    next_run_at: '2027-01-01T03:00:00Z',
    owner_user_id: 'u-anna',
    owner: { id: 'u-anna', username: 'anna', display_name: 'Anna Beispiel' },
    ...overrides,
  }
}

function dbJob(overrides: Partial<TaskDbJob>): TaskDbJob {
  return {
    job_id: 1000,
    name: 'Compression Policy [1000]',
    proc_name: 'policy_compression',
    hypertable_name: 'activity_streams',
    schedule_interval_s: 43200,
    next_start: '2026-12-09T12:00:00Z',
    last_run_started_at: '2026-12-09T00:00:00Z',
    last_run_status: 'Success',
    total_failures: 0,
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
    mocks.userSchedules = []
    mocks.userRuns = []
    mocks.dbJobs = []
    mocks.workers = [aliveWorker]
    mocks.settings = baseSettings
    mocks.fetchTaskRuns.mockReset()
    mocks.fetchTaskRuns.mockImplementation(async (q: { scope?: string }) =>
      q.scope === 'user' ? mocks.userRuns : mocks.runs,
    )
    mocks.fetchTaskSchedules.mockReset()
    mocks.fetchTaskSchedules.mockImplementation(async (scope?: string) =>
      scope === 'user' ? mocks.userSchedules : mocks.schedules,
    )
    mocks.fetchTaskDbJobs.mockReset()
    mocks.fetchTaskDbJobs.mockImplementation(async () => mocks.dbJobs)
    mocks.updateTaskSchedule.mockReset()
    mocks.cancelTaskRun.mockReset()
    mocks.runTaskScheduleNow.mockReset()
    mocks.putTaskSettings.mockReset()
    mocks.putTaskSettings.mockImplementation(async (s: unknown) => s)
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

  it('shows the note of a completed run with its technical detail apart', async () => {
    mocks.schedules = [
      sched({
        last_status: 'completed',
        last_message_code: 'geodata.cleanup.files_kept',
        last_params: { cells: 'routing_tile/47_11', count: 1, detail: 'permission denied' },
      }),
    ]
    mocks.runs = [
      run({
        id: 'run-3',
        status: 'completed',
        finished_at: '2026-12-08T10:05:00Z',
        message_code: 'geodata.cleanup.files_kept',
        params: { cells: 'routing_tile/47_11', count: 1, detail: 'permission denied' },
      }),
    ]
    render(<AdminTasksSubTab />, { wrapper })
    const notes = await screen.findAllByText(
      /Eine Zelle konnte nicht gelöscht werden; der nächste Lauf versucht es erneut: routing_tile\/47_11/,
    )
    expect(notes.length).toBe(2)
    expect(screen.getAllByText('permission denied')).toHaveLength(2)
    for (const code of screen.getAllByText('permission denied')) expect(code.tagName).toBe('CODE')
  })

  it('shows a failed geodata run from its code, with the English error only as detail', async () => {
    const error = 'geodata: 1 of 2 areas failed\nrouting_landmarks_failed: landmark preprocessing: out of memory'
    mocks.schedules = [sched({ last_status: 'completed' })]
    mocks.runs = [
      run({
        id: 'run-4',
        status: 'failed',
        finished_at: '2026-12-08T10:05:00Z',
        message_code: 'geodata.errors.areas_failed',
        params: { failed: 1, total: 2, landmarks_failed: true },
        error,
      }),
    ]
    render(<AdminTasksSubTab />, { wrapper })
    expect(
      await screen.findByText(
        '1 von 2 Gebieten ist fehlgeschlagen, dazu das Berechnen der Landmarken; die Gründe stehen unter Daten.',
      ),
    ).toBeInTheDocument()
    const detail = screen.getByText(/routing_landmarks_failed: landmark preprocessing: out of memory/)
    expect(detail.tagName).toBe('CODE')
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

  it('runs a disabled schedule but keeps a disabled task blocked', async () => {
    mocks.tasks = [
      def({}),
      def({
        key: 'maintenance.osm_required_indexes',
        resource: '',
        requests: [],
        enabled: false,
        disabled_reason: 'SKADIA_OSM_INDEX_MAINTENANCE=off',
        disabled_reason_code: 'osm_index_maintenance_off',
      }),
    ]
    mocks.schedules = [
      sched({ enabled: false, run_now_allowed: true }),
      sched({ id: 'idx', task_key: 'maintenance.osm_required_indexes' }),
    ]
    render(<AdminTasksSubTab />, { wrapper })
    mocks.runTaskScheduleNow.mockResolvedValueOnce({ status: 'requested' })
    await userEvent.click(await screen.findByRole('button', { name: 'Jetzt ausführen: Kartendaten aktualisieren' }))
    expect(mocks.runTaskScheduleNow).toHaveBeenCalledWith('osm')
    const idxName = getTaskLabel('maintenance.osm_required_indexes')
    expect(screen.getByRole('button', { name: `Jetzt ausführen: ${idxName}` })).toBeDisabled()
    expect(
      screen.getByText('Durch die Serverkonfiguration ausgeschaltet (Pflege der Kartendaten-Indizes ist aus).', {
        exact: false,
      }),
    ).toBeInTheDocument()
    expect(screen.getByText('SKADIA_OSM_INDEX_MAINTENANCE=off').tagName).toBe('CODE')
  })

  it('falls back to a generic note for an unknown disabled reason code', async () => {
    mocks.tasks = [def({ enabled: false, disabled_reason: 'SOME_SETTING=0' })]
    mocks.schedules = [sched({})]
    render(<AdminTasksSubTab />, { wrapper })
    expect(
      await screen.findByText('Durch die Serverkonfiguration ausgeschaltet.', { exact: false }),
    ).toBeInTheDocument()
    expect(screen.getByText('SOME_SETTING=0')).toBeInTheDocument()
  })

  it('drops the run-now hint once the run has started', async () => {
    mocks.runTaskScheduleNow.mockImplementationOnce(async () => {
      mocks.schedules = [sched({ running_job_id: 'run-5', next_run_at: null })]
      return { status: 'requested' }
    })
    render(<AdminTasksSubTab />, { wrapper })
    await userEvent.click(await screen.findByRole('button', { name: 'Jetzt ausführen: Kartendaten aktualisieren' }))
    expect(await screen.findByText('Läuft gerade')).toBeInTheDocument()
    expect(screen.queryByText('Lauf angefordert')).not.toBeInTheDocument()
  })

  it('keeps the run-now hint while the run has not started', async () => {
    mocks.runTaskScheduleNow.mockResolvedValueOnce({ status: 'requested' })
    render(<AdminTasksSubTab />, { wrapper })
    await userEvent.click(await screen.findByRole('button', { name: 'Jetzt ausführen: Kartendaten aktualisieren' }))
    expect(await screen.findByText('Lauf angefordert')).toBeInTheDocument()
  })

  it('shows skipped runs and schedules with their reason', async () => {
    mocks.schedules = [sched({ last_status: 'skipped', last_error: 'import_running' })]
    mocks.runs = [
      run({
        id: 'r-skip',
        status: 'completed',
        finished_at: '2026-12-08T10:01:00Z',
        skipped: true,
        skip_reason: 'lock_busy',
      }),
    ]
    render(<AdminTasksSubTab />, { wrapper })
    expect((await screen.findAllByText('Übersprungen')).length).toBe(2)
    expect(screen.getByText('Gerade läuft ein Import von Kartendaten.')).toBeInTheDocument()
    expect(screen.getByText('Eine andere Instanz räumt gerade auf.')).toBeInTheDocument()
    expect(screen.queryByText('Unbekannt')).not.toBeInTheDocument()
  })

  it('shows runs and schedules stopped on request as cancelled, not as failed', async () => {
    mocks.schedules = [
      sched({ last_status: 'failed', last_error: 'cancelled', last_message_code: 'cancelled', last_job_id: 'r-c' }),
    ]
    mocks.runs = [
      run({
        id: 'r-c',
        status: 'failed',
        finished_at: '2026-12-08T10:01:00Z',
        error: 'cancelled',
        message_code: 'cancelled',
        cancellable: false,
      }),
    ]
    const { container } = render(<AdminTasksSubTab />, { wrapper })
    expect((await screen.findAllByText('Abgebrochen')).length).toBe(2)
    expect(screen.queryByText('Fehlgeschlagen')).not.toBeInTheDocument()
    expect(container.querySelector('.text-red-600, .text-red-700, .text-red-400')).toBeNull()
  })

  it('names why the engine switched a schedule off when its owner may no longer run it', async () => {
    mocks.schedules = [
      sched({ enabled: false, next_run_at: null, last_status: 'failed', last_error: 'owner_not_permitted' }),
    ]
    render(<AdminTasksSubTab />, { wrapper })
    expect(
      await screen.findByText('Abgeschaltet, weil der Besitzer diese Aufgabe nicht mehr ausführen darf'),
    ).toBeInTheDocument()
    expect(screen.queryByText(/technische Meldung/)).not.toBeInTheDocument()
  })

  it('names the map data update that started a run, and keeps "Ereignis" for other events', async () => {
    mocks.schedules = [
      sched({ id: 'ev-geo', timing: { kind: 'event', event_key: 'geodata.changed' }, next_run_at: null }),
      sched({ id: 'ev-other', timing: { kind: 'event', event_key: 'other.event' }, next_run_at: null }),
    ]
    mocks.runs = [
      run({
        id: 'r-geo',
        schedule_id: 'ev-geo',
        triggered_by: 'event',
        status: 'completed',
        finished_at: '2026-12-08T10:01:00Z',
      }),
      run({
        id: 'r-other',
        schedule_id: 'ev-other',
        triggered_by: 'event',
        status: 'completed',
        finished_at: '2026-12-08T10:01:00Z',
      }),
    ]
    render(<AdminTasksSubTab />, { wrapper })
    expect(await screen.findByText('Kartenupdate')).toBeInTheDocument()
    expect(screen.getAllByText('Ereignis')).toHaveLength(1)
  })

  it('takes the failure text from the schedule when the run is not loaded', async () => {
    mocks.schedules = [
      sched({
        last_status: 'failed',
        last_error: 'raw failure text',
        last_job_id: 'run-old',
        last_message_code: 'disk_low',
      }),
    ]
    render(<AdminTasksSubTab />, { wrapper })
    expect(await screen.findByText('Gestoppt, weil der Speicherplatz knapp wurde')).toBeInTheDocument()
    // The stored error only as technical detail.
    expect(screen.getByText('raw failure text').tagName).toBe('CODE')
  })

  it('groups schedules of tasks this server does not know and blocks their actions', async () => {
    mocks.schedules = [sched({}), sched({ id: 'gone', task_key: 'maintenance.gone_away' })]
    render(<AdminTasksSubTab />, { wrapper })
    const group = await screen.findByRole('button', { name: /Systemwartung \(1\)/ })
    await userEvent.click(group)
    expect(screen.getByRole('rowheader', { name: /maintenance\.gone_away/ })).toBeInTheDocument()
    expect(screen.getByText(/Auf diesem Server nicht verfügbar/)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Jetzt ausführen: maintenance.gone_away' })).toBeDisabled()
    expect(screen.getByRole('button', { name: 'Bearbeiten: maintenance.gone_away' })).toBeDisabled()
  })

  it('lists instance tasks read-only in the maintenance group', async () => {
    mocks.tasks = [
      def({}),
      def({
        key: 'maintenance.local_transfer_files',
        locality: 'instance',
        resource: '',
        requests: [],
        hidden: true,
        instance_every_s: 300,
      }),
    ]
    mocks.schedules = [sched({})]
    render(<AdminTasksSubTab />, { wrapper })
    await userEvent.click(await screen.findByRole('button', { name: /Systemwartung \(1\)/ }))
    const name = getTaskLabel('maintenance.local_transfer_files')
    const row = screen.getByRole('rowheader', { name: new RegExp(name) }).closest('tr') as HTMLElement
    expect(within(row).getByText('auf jeder Instanz alle 5 Minuten')).toBeInTheDocument()
    expect(within(row).queryByRole('button')).not.toBeInTheDocument()
  })

  it('requests hidden runs when the maintenance toggle is set', async () => {
    render(<AdminTasksSubTab />, { wrapper })
    await userEvent.click(await screen.findByRole('checkbox', { name: 'Systemwartung einblenden' }))
    await waitFor(() =>
      expect(mocks.fetchTaskRuns).toHaveBeenCalledWith(expect.objectContaining({ include_hidden: true })),
    )
    expect(screen.getByText('Läufe, neueste zuerst; 50 pro Seite.')).toBeInTheDocument()
  })

  it('shows a requested cancel and does not offer it again', async () => {
    mocks.runs = [run({ id: 'r1', cancel_requested: true })]
    render(<AdminTasksSubTab />, { wrapper })
    expect(await screen.findByText('Abbruch angefordert')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /Lauf abbrechen/ })).toBeDisabled()
  })

  it('saves the settings with the full body', async () => {
    render(<AdminTasksSubTab />, { wrapper })
    const disk = await screen.findByLabelText('Mindest-Speicherreserve (GB)')
    await userEvent.clear(disk)
    await userEvent.type(disk, '20')
    await userEvent.click(screen.getByRole('button', { name: 'Speichern' }))
    await waitFor(() =>
      expect(mocks.putTaskSettings).toHaveBeenCalledWith({ ...baseSettings, 'tasks.min_free_disk_gb': 20 }),
    )
  })

  it('refuses a fractional disk reserve', async () => {
    render(<AdminTasksSubTab />, { wrapper })
    const disk = await screen.findByLabelText('Mindest-Speicherreserve (GB)')
    await userEvent.clear(disk)
    await userEvent.type(disk, '1.5')
    expect(screen.getByText('Bitte eine ganze Zahl ab 0 eingeben.')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Speichern' })).toBeDisabled()
  })

  it('shows and rejects equal window times also while the window is off', async () => {
    mocks.settings = {
      ...baseSettings,
      'tasks.maintenance_window': { enabled: false, start: '02:00', end: '02:00' },
    }
    render(<AdminTasksSubTab />, { wrapper })
    expect(await screen.findByText('Beginn und Ende dürfen nicht gleich sein.')).toBeInTheDocument()
    expect(screen.getByLabelText('Beginn')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Speichern' })).toBeDisabled()
  })

  it('keeps unsaved edits when the settings are refetched with other data', async () => {
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false, refetchInterval: false } } })
    render(
      <QueryClientProvider client={qc}>
        <AdminTasksSubTab />
      </QueryClientProvider>,
    )
    const disk = await screen.findByLabelText('Mindest-Speicherreserve (GB)')
    await userEvent.clear(disk)
    await userEvent.type(disk, '30')
    await act(async () => {
      qc.setQueryData(['admin-task-settings'], { ...baseSettings, 'tasks.geodata_max_runtime_hours': 48 })
      // Query observers notify on the next macrotask.
      await new Promise(resolve => setTimeout(resolve, 0))
    })
    expect(screen.getByLabelText('Mindest-Speicherreserve (GB)')).toHaveValue(30)
  })

  it('takes refetched settings while there are no edits', async () => {
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false, refetchInterval: false } } })
    render(
      <QueryClientProvider client={qc}>
        <AdminTasksSubTab />
      </QueryClientProvider>,
    )
    await screen.findByLabelText('Mindest-Speicherreserve (GB)')
    await act(async () => {
      qc.setQueryData(['admin-task-settings'], { ...baseSettings, 'tasks.min_free_disk_gb': 42 })
      // Query observers notify on the next macrotask.
      await new Promise(resolve => setTimeout(resolve, 0))
    })
    expect(screen.getByLabelText('Mindest-Speicherreserve (GB)')).toHaveValue(42)
  })

  it('lists a running calendar schedule as affected when the window is switched on', async () => {
    mocks.schedules = [
      sched({
        next_run_at: null,
        running_job_id: 'run-1',
        timing: { kind: 'calendar', frequency: 'weekly', every: 1, weekday: 1, time: '12:00', timezone: 'UTC' },
      }),
    ]
    render(<AdminTasksSubTab />, { wrapper })
    await userEvent.click(await screen.findByRole('switch', { name: 'Wartungsfenster' }))
    expect(await screen.findByText(/außerhalb des Wartungsfensters/)).toBeInTheDocument()
  })

  it('never shows the raw server message for an unknown error code', async () => {
    mocks.runTaskScheduleNow.mockRejectedValueOnce(new ApiError(500, 'Internal Error', undefined))
    render(<AdminTasksSubTab />, { wrapper })
    await userEvent.click(await screen.findByRole('button', { name: 'Jetzt ausführen: Kartendaten aktualisieren' }))
    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith(
        expect.objectContaining({ message: 'Unerwarteter Fehler. Bitte versuche es erneut.', duration: 0 }),
      ),
    )
  })

  it('shows only system runs in the history of the system tab', async () => {
    render(<AdminTasksSubTab />, { wrapper })
    expect(await screen.findByRole('tab', { name: 'System-Aufgaben', selected: true })).toBeInTheDocument()
    await waitFor(() => expect(mocks.fetchTaskRuns).toHaveBeenCalledWith(expect.objectContaining({ scope: 'system' })))
    expect(mocks.fetchTaskSchedules).toHaveBeenCalledWith('system')
    // Users' schedules load only when their tab is opened.
    expect(mocks.fetchTaskSchedules).not.toHaveBeenCalledWith('user')
    expect(mocks.fetchTaskRuns).not.toHaveBeenCalledWith(expect.objectContaining({ scope: 'user' }))
  })

  it("lists users' schedules with their owner and leaves out direct starts and finished one-offs", async () => {
    mocks.userSchedules = [
      userSched({}),
      userSched({
        id: 'us-2',
        owner_user_id: 'u-ben',
        owner: { id: 'u-ben', username: 'ben', display_name: null },
        timing: { kind: 'event', event_key: 'geodata.changed' },
        next_run_at: null,
      }),
      userSched({ id: 'us-start', interactive: true, label: 'direct start' }),
      userSched({
        id: 'us-done',
        label: 'finished one-off',
        timing: { kind: 'once', run_at: '2026-12-01T10:00:00Z' },
        enabled: false,
        last_run_at: '2026-12-01T10:00:00Z',
      }),
    ]
    render(<AdminTasksSubTab />, { wrapper })
    await userEvent.click(await screen.findByRole('tab', { name: 'Nutzer-Aufgaben' }))
    expect(mocks.fetchTaskSchedules).toHaveBeenCalledWith('user')
    const anna = (await screen.findByText('Anna Beispiel')).closest('tr') as HTMLElement
    expect(within(anna).getByRole('rowheader', { name: 'Aktivitäten neu verarbeiten' })).toBeInTheDocument()
    expect(within(anna).getByText('anna')).toBeInTheDocument()
    expect(within(anna).getByText('monatlich am 1. 04:00 Europe/Berlin')).toBeInTheDocument()
    const ben = screen.getByText('ben').closest('tr') as HTMLElement
    expect(within(ben).getByText('nach Kartenupdates')).toBeInTheDocument()
    expect(screen.queryByText('direct start')).not.toBeInTheDocument()
    expect(screen.queryByText('finished one-off')).not.toBeInTheDocument()
    // Admins can only disable users' schedules.
    expect(
      within(anna)
        .getAllByRole('button')
        .map(b => b.textContent),
    ).toEqual(['Deaktivieren'])
    expect(
      screen.getByText(
        'Zeitpläne, die Nutzer für ihre eigenen Daten angelegt haben. Du kannst sie hier nur deaktivieren.',
      ),
    ).toBeInTheDocument()
  })

  it("names why a user's schedule was switched off because its owner may no longer run it", async () => {
    mocks.userSchedules = [userSched({ enabled: false, next_run_at: null, last_error: 'owner_not_permitted' })]
    render(<AdminTasksSubTab />, { wrapper })
    await userEvent.click(await screen.findByRole('tab', { name: 'Nutzer-Aufgaben' }))
    const row = (await screen.findByText('Anna Beispiel')).closest('tr') as HTMLElement
    expect(
      within(row).getByText('Abgeschaltet, weil der Besitzer diese Aufgabe nicht mehr ausführen darf'),
    ).toBeInTheDocument()
  })

  it('shows a pending request on a disabled user schedule and allows stopping it', async () => {
    mocks.userSchedules = [userSched({ enabled: false, run_now_pending: true })]
    render(<AdminTasksSubTab />, { wrapper })
    await userEvent.click(await screen.findByRole('tab', { name: 'Nutzer-Aufgaben' }))
    const row = (await screen.findByText('Anna Beispiel')).closest('tr') as HTMLElement
    expect(within(row).getByText('Lauf angefordert')).toBeInTheDocument()
    expect(within(row).getByRole('button', { name: /Deaktivieren/ })).toBeEnabled()
  })

  it("disables a user's schedule after confirmation", async () => {
    mocks.userSchedules = [userSched({})]
    mocks.updateTaskSchedule.mockImplementationOnce(async () => {
      mocks.userSchedules = [userSched({ enabled: false })]
      return userSched({ enabled: false })
    })
    render(<AdminTasksSubTab />, { wrapper })
    await userEvent.click(await screen.findByRole('tab', { name: 'Nutzer-Aufgaben' }))
    await userEvent.click(
      await screen.findByRole('button', { name: 'Deaktivieren: Aktivitäten neu verarbeiten von Anna Beispiel' }),
    )
    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByText('Zeitplan deaktivieren?')).toBeInTheDocument()
    expect(
      within(dialog).getByText(
        'Der Zeitplan „Aktivitäten neu verarbeiten“ von Anna Beispiel startet dann nicht mehr von selbst.',
      ),
    ).toBeInTheDocument()
    expect(
      within(dialog).getByText('Wieder einschalten, ändern oder löschen kann ihn nur Anna Beispiel.'),
    ).toBeInTheDocument()
    await userEvent.click(within(dialog).getByRole('button', { name: 'Deaktivieren' }))
    expect(mocks.updateTaskSchedule).toHaveBeenCalledWith('us-1', { enabled: false })
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    expect(mocks.addToast).toHaveBeenCalledWith(
      expect.objectContaining({ type: 'success', title: 'Zeitplan von Anna Beispiel deaktiviert' }),
    )
    const row = screen.getByText('Anna Beispiel').closest('tr') as HTMLElement
    expect(within(row).getByText('Deaktiviert')).toBeInTheDocument()
    expect(within(row).queryByRole('button')).not.toBeInTheDocument()
  })

  it('keeps the dialog open and explains a refused disable', async () => {
    mocks.userSchedules = [userSched({})]
    mocks.updateTaskSchedule.mockRejectedValueOnce(new ApiError(409, '{"error":"user_scope"}', { error: 'user_scope' }))
    render(<AdminTasksSubTab />, { wrapper })
    await userEvent.click(await screen.findByRole('tab', { name: 'Nutzer-Aufgaben' }))
    await userEvent.click(await screen.findByRole('button', { name: /Deaktivieren: Aktivitäten neu verarbeiten/ }))
    const dialog = await screen.findByRole('dialog')
    await userEvent.click(within(dialog).getByRole('button', { name: 'Deaktivieren' }))
    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith(
        expect.objectContaining({
          type: 'error',
          title: 'Zeitplan konnte nicht deaktiviert werden',
          message: 'Zeitpläne von Nutzern lassen sich hier nur deaktivieren.',
          duration: 0,
        }),
      ),
    )
    expect(screen.getByRole('dialog')).toBeInTheDocument()
    await userEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Abbrechen' }))
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })

  it("explains an empty users' list", async () => {
    render(<AdminTasksSubTab />, { wrapper })
    await userEvent.click(await screen.findByRole('tab', { name: 'Nutzer-Aufgaben' }))
    expect(await screen.findByText('Keine Nutzer haben Aufgaben geplant.')).toBeInTheDocument()
    expect(await screen.findByText('Noch keine Läufe.')).toBeInTheDocument()
  })

  it("lists runs of users' tasks with their owner and cancels them as admin", async () => {
    mocks.userRuns = [
      run({
        id: 'ur-1',
        task_key: 'activities.recompute',
        schedule_id: 'us-1',
        triggered_by: 'schedule',
        owner: { id: 'u-anna', username: 'anna', display_name: 'Anna Beispiel' },
      }),
    ]
    mocks.cancelTaskRun.mockResolvedValueOnce(undefined)
    render(<AdminTasksSubTab />, { wrapper })
    await userEvent.click(await screen.findByRole('tab', { name: 'Nutzer-Aufgaben' }))
    await waitFor(() => expect(mocks.fetchTaskRuns).toHaveBeenCalledWith(expect.objectContaining({ scope: 'user' })))
    const row = (await screen.findByText('Anna Beispiel')).closest('tr') as HTMLElement
    expect(within(row).getByRole('rowheader', { name: 'Aktivitäten neu verarbeiten' })).toBeInTheDocument()
    await userEvent.click(
      within(row).getByRole('button', { name: 'Lauf abbrechen: Aktivitäten neu verarbeiten von Anna Beispiel' }),
    )
    expect(mocks.cancelTaskRun).toHaveBeenCalledWith('ur-1')
    expect(await within(row).findByText('Abbruch angefordert')).toBeInTheDocument()
  })

  it('lists the database jobs read-only', async () => {
    mocks.dbJobs = [
      dbJob({}),
      dbJob({
        job_id: 1001,
        name: 'Retention Policy [1001]',
        proc_name: 'policy_retention',
        hypertable_name: null,
        schedule_interval_s: 86400,
        next_start: null,
        last_run_started_at: null,
        last_run_status: null,
        total_failures: 3,
      }),
    ]
    render(<AdminTasksSubTab />, { wrapper })
    const compression = (await screen.findByRole('rowheader', { name: /Compression Policy \[1000\]/ })).closest(
      'tr',
    ) as HTMLElement
    expect(within(compression).getByText('policy_compression').tagName).toBe('CODE')
    expect(within(compression).getByText('activity_streams').tagName).toBe('CODE')
    expect(within(compression).getByText('alle 12 Stunden')).toBeInTheDocument()
    expect(within(compression).getByText('Erfolgreich')).toBeInTheDocument()
    const retention = screen.getByRole('rowheader', { name: /Retention Policy/ }).closest('tr') as HTMLElement
    expect(within(retention).getByText('alle 24 Stunden')).toBeInTheDocument()
    expect(within(retention).getByText('Noch nie')).toBeInTheDocument()
    expect(within(retention).getByText('3')).toBeInTheDocument()
    expect(within(retention).queryByRole('button')).not.toBeInTheDocument()
    expect(
      screen.getByText(/Nur zur Ansicht: Diese Aufgaben plant und startet die Datenbank selbst/),
    ).toBeInTheDocument()
  })

  it('polls only the visible task lists while keeping the worker warning current', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] })
    try {
      render(<AdminTasksSubTab />, { wrapper })
      await screen.findByText('1 Instanz führt Aufgaben aus')
      mocks.fetchTaskSchedules.mockClear()
      mocks.fetchTaskRuns.mockClear()
      await act(async () => {
        await vi.advanceTimersByTimeAsync(15_000)
      })
      expect(mocks.fetchTaskSchedules).toHaveBeenCalledWith('system')
      expect(mocks.fetchTaskRuns).toHaveBeenCalledWith(expect.objectContaining({ scope: 'system' }))

      await userEvent.click(screen.getByRole('tab', { name: 'Nutzer-Aufgaben' }))
      await screen.findByText('Keine Nutzer haben Aufgaben geplant.')
      mocks.fetchTaskSchedules.mockClear()
      mocks.fetchTaskRuns.mockClear()
      mocks.workers = []
      await act(async () => {
        await vi.advanceTimersByTimeAsync(30_000)
      })
      expect(mocks.fetchTaskSchedules).toHaveBeenCalledWith('user')
      expect(mocks.fetchTaskSchedules).not.toHaveBeenCalledWith('system')
      expect(mocks.fetchTaskRuns).toHaveBeenCalledWith(expect.objectContaining({ scope: 'user' }))
      expect(mocks.fetchTaskRuns).not.toHaveBeenCalledWith(expect.objectContaining({ scope: 'system' }))
      expect(await screen.findByText('Keine Instanz führt Aufgaben aus')).toBeInTheDocument()
    } finally {
      vi.useRealTimers()
    }
  })

  it('keeps system list controls and a requested run across tab switches', async () => {
    mocks.runTaskScheduleNow.mockResolvedValueOnce({ status: 'requested' })
    render(<AdminTasksSubTab />, { wrapper })
    await userEvent.click(await screen.findByRole('button', { name: /Systemwartung \(2\)/ }))
    await userEvent.click(screen.getByRole('checkbox', { name: 'Systemwartung einblenden' }))
    await userEvent.click(screen.getByRole('button', { name: 'Jetzt ausführen: Kartendaten aktualisieren' }))
    expect(await screen.findByText('Lauf angefordert')).toBeInTheDocument()

    await userEvent.click(screen.getByRole('tab', { name: 'Nutzer-Aufgaben' }))
    expect(await screen.findByText('Keine Nutzer haben Aufgaben geplant.')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('tab', { name: 'System-Aufgaben' }))

    expect(screen.getByRole('checkbox', { name: 'Systemwartung einblenden' })).toBeChecked()
    expect(screen.getByRole('button', { name: /Systemwartung \(2\)/ })).toHaveAttribute('aria-expanded', 'true')
    expect(screen.getByText('Lauf angefordert')).toBeInTheDocument()
  })

  it('keeps a requested user-run cancel across tab switches until the server catches up', async () => {
    mocks.userRuns = [run({ id: 'user-run', task_key: 'activities.recompute', owner: userSched({}).owner })]
    mocks.cancelTaskRun.mockResolvedValueOnce(undefined)
    render(<AdminTasksSubTab />, { wrapper })
    await userEvent.click(screen.getByRole('tab', { name: 'Nutzer-Aufgaben' }))
    await userEvent.click(await screen.findByRole('button', { name: /Lauf abbrechen: Aktivitäten/ }))
    expect(await screen.findByText('Abbruch angefordert')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('tab', { name: 'System-Aufgaben' }))
    await userEvent.click(screen.getByRole('tab', { name: 'Nutzer-Aufgaben' }))
    expect(await screen.findByText('Abbruch angefordert')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /Lauf abbrechen: Aktivitäten/ })).toBeDisabled()
  })

  it('loads the next user history page without inheriting the system maintenance filter', async () => {
    const page = Array.from({ length: 50 }, (_, i) =>
      run({ id: `user-${i}`, task_key: 'activities.recompute', status: 'completed', owner: userSched({}).owner }),
    )
    mocks.fetchTaskRuns.mockImplementation(async (q: { scope: string; before?: string }) =>
      q.scope === 'user' && !q.before ? page : [],
    )
    render(<AdminTasksSubTab />, { wrapper })
    await userEvent.click(screen.getByRole('checkbox', { name: 'Systemwartung einblenden' }))
    await userEvent.click(screen.getByRole('tab', { name: 'Nutzer-Aufgaben' }))
    await userEvent.click(await screen.findByRole('button', { name: 'Mehr laden' }))
    await waitFor(() =>
      expect(mocks.fetchTaskRuns).toHaveBeenCalledWith({
        scope: 'user',
        limit: 50,
        before: '2026-12-08T10:00:00Z,user-49',
      }),
    )
    expect(screen.getAllByRole('rowheader', { name: 'Aktivitäten neu verarbeiten' })).toHaveLength(50)
    expect(screen.queryByRole('button', { name: 'Mehr laden' })).not.toBeInTheDocument()
  })

  it.each([
    {
      status: 'skipped',
      error: 'import_running',
      code: null,
      label: 'Übersprungen',
      detail: 'Gerade läuft ein Import von Kartendaten.',
    },
    { status: 'failed', error: 'cancelled', code: 'cancelled', label: 'Abgebrochen', detail: null },
    {
      status: 'failed',
      error: 'ordinary failure',
      code: 'timeout',
      label: 'Fehlgeschlagen',
      detail: 'Zeitlimit überschritten',
    },
  ])('shows the same $label schedule outcome in both task lists', async ({ status, error, code, label, detail }) => {
    const outcome = { last_status: status, last_error: error, last_message_code: code }
    mocks.schedules = [sched(outcome)]
    mocks.userSchedules = [userSched(outcome)]
    render(<AdminTasksSubTab />, { wrapper })
    const systemRow = (await screen.findByRole('rowheader', { name: /Kartendaten aktualisieren/ })).closest('tr')!
    expect(within(systemRow).getByText(label)).toBeInTheDocument()
    if (detail) expect(within(systemRow).getByText(detail)).toBeInTheDocument()
    await userEvent.click(screen.getByRole('tab', { name: 'Nutzer-Aufgaben' }))
    const userRow = (await screen.findByRole('rowheader', { name: 'Aktivitäten neu verarbeiten' })).closest('tr')!
    expect(within(userRow).getByText(label)).toBeInTheDocument()
    if (detail) expect(within(userRow).getByText(detail)).toBeInTheDocument()
  })

  it('explains an empty list of database jobs', async () => {
    render(<AdminTasksSubTab />, { wrapper })
    expect(await screen.findByText('Die Datenbank hat keine eigenen Hintergrundaufgaben.')).toBeInTheDocument()
  })
})

describe('admin task helpers', () => {
  it("leaves direct starts and finished one-offs out of the users' list", () => {
    expect(isListedUserSchedule(userSched({}))).toBe(true)
    expect(isListedUserSchedule({ ...userSched({}), interactive: true })).toBe(false)
    const once = { kind: 'once' as const, run_at: '2026-12-20T10:00:00Z' }
    expect(isListedUserSchedule(userSched({ timing: once }))).toBe(true)
    expect(isListedUserSchedule(userSched({ timing: once, enabled: false }))).toBe(true)
    expect(isListedUserSchedule(userSched({ timing: once, enabled: false, last_run_at: '2026-12-20T10:00:00Z' }))).toBe(
      false,
    )
    // A disabled recurring schedule that ran stays listed.
    expect(isListedUserSchedule(userSched({ enabled: false, last_run_at: '2026-12-01T03:00:00Z' }))).toBe(true)
  })

  it('maps the database job status to the run status words', () => {
    expect(dbJobRunStatus('Success')).toBe('completed')
    expect(dbJobRunStatus('Failed')).toBe('failed')
    expect(dbJobRunStatus(null)).toBeNull()
  })
})
