import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '@/api/client'
import type { TaskRun, UserTaskInfo, UserTaskSchedule } from '@/api/tasks'
import { USER_TASK_SCHEDULES_QUERY_KEY } from '@/components/tasks/PlanRecomputeDialog'

const api = vi.hoisted(() => ({
  fetchUserTasks: vi.fn(),
  fetchUserTaskSchedules: vi.fn(),
  fetchUserTaskRuns: vi.fn(),
  createUserTaskSchedule: vi.fn(),
  updateUserTaskSchedule: vi.fn(),
  deleteUserTaskSchedule: vi.fn(),
  runUserTaskScheduleNow: vi.fn(),
  cancelUserTaskRun: vi.fn(),
  preview: vi.fn(),
  addToast: vi.fn(),
}))

vi.mock('@/api/tasks', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/tasks')>()),
  fetchUserTasks: api.fetchUserTasks,
  fetchUserTaskSchedules: api.fetchUserTaskSchedules,
  fetchUserTaskRuns: api.fetchUserTaskRuns,
  createUserTaskSchedule: api.createUserTaskSchedule,
  updateUserTaskSchedule: api.updateUserTaskSchedule,
  deleteUserTaskSchedule: api.deleteUserTaskSchedule,
  runUserTaskScheduleNow: api.runUserTaskScheduleNow,
  cancelUserTaskRun: api.cancelUserTaskRun,
  userTaskScheduleClient: {
    create: api.createUserTaskSchedule,
    update: api.updateUserTaskSchedule,
    preview: api.preview,
  },
}))

vi.mock('@/lib/toast', async importOriginal => ({
  ...(await importOriginal<typeof import('@/lib/toast')>()),
  useToast: () => ({ addToast: api.addToast, removeToast: vi.fn(), clearGroup: vi.fn(), toasts: [] }),
}))

import WorkshopTasksPage from './WorkshopTasksPage'

const RECOMPUTE_TASK: UserTaskInfo = {
  key: 'activities.recompute',
  schedule_kinds: ['once', 'calendar'],
  min_interval_s: 604800,
  event_min_interval_s: 86400,
  event_keys: ['geodata.changed'],
  enabled: true,
}

function schedule(overrides: Partial<UserTaskSchedule> = {}): UserTaskSchedule {
  return {
    id: 'sched-1',
    task_key: 'activities.recompute',
    builtin: false,
    timing_locked: false,
    required: false,
    retired: false,
    label: null,
    params: { sport_types: ['cycling'], scope: [] },
    timing: { kind: 'calendar', frequency: 'monthly', every: 1, day: 1, time: '03:00', timezone: 'UTC' },
    enabled: true,
    next_run_at: '2026-01-01T03:00:00Z',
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

const EVENT_SCHEDULE = schedule({
  id: 'sched-event',
  params: {},
  timing: { kind: 'event', event_key: 'geodata.changed' },
  next_run_at: null,
})

function run(overrides: Partial<TaskRun> = {}): TaskRun {
  return {
    id: 'run-1',
    task_key: 'activities.recompute',
    schedule_id: 'sched-1',
    triggered_by: 'schedule',
    attempt: 1,
    status: 'completed',
    phase: null,
    progress_current: 0,
    progress_total: 0,
    started_at: '2025-12-01T03:00:00Z',
    finished_at: '2025-12-01T03:10:00Z',
    error: null,
    message_code: null,
    params: null,
    worker_id: null,
    cancellable: false,
    ...overrides,
  }
}

function renderPage() {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <WorkshopTasksPage />
      </QueryClientProvider>
    </MemoryRouter>,
  )
  return { queryClient, ...view }
}

function switchControl() {
  return screen.getByRole('switch', { name: 'Nach Kartenupdates betroffene Aktivitäten neu auswerten' })
}

describe('WorkshopTasksPage', () => {
  beforeEach(() => {
    for (const fn of Object.values(api)) fn.mockReset()
    api.fetchUserTasks.mockResolvedValue([RECOMPUTE_TASK])
    api.fetchUserTaskSchedules.mockResolvedValue([])
    api.fetchUserTaskRuns.mockResolvedValue([])
    api.preview.mockResolvedValue({ next_runs: [] })
  })

  it('lists own schedules with rhythm, coverage, next and last run, but not the switch or direct starts', async () => {
    api.fetchUserTaskSchedules.mockResolvedValue([
      schedule({ last_run_at: '2025-12-01T03:00:00Z', last_status: 'completed' }),
      schedule({ id: 'sched-interactive', interactive: true, label: 'Direkter Start' }),
      EVENT_SCHEDULE,
    ])
    renderPage()

    const item = (await screen.findByRole('heading', { name: 'Aktivitäten neu verarbeiten', level: 3 })).closest('li')
    expect(item).not.toBeNull()
    const scope = within(item as HTMLElement)
    expect(scope.getByText(/monatlich am 1\. 03:00 UTC/)).toBeInTheDocument()
    expect(scope.getByText(/Radfahren/)).toBeInTheDocument()
    expect(scope.getByText(/Umfang: alle Auswertungen/)).toBeInTheDocument()
    expect(scope.getByText('Nächster Lauf')).toBeInTheDocument()
    expect(scope.getByText('Letzter Lauf')).toBeInTheDocument()
    expect(scope.getByText('Erfolgreich')).toBeInTheDocument()
    expect(screen.getAllByRole('listitem')).toHaveLength(1)
    expect(screen.queryByText('Direkter Start')).not.toBeInTheDocument()
  })

  it('shows an empty state that points to planning on the reprocess page', async () => {
    renderPage()

    expect(await screen.findByText(/Du hast noch nichts geplant/)).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Zu „Neu verarbeiten“' })).toHaveAttribute('href', '/workshop/reprocess')
    expect(await screen.findByText('Noch keine Läufe.')).toBeInTheDocument()
  })

  it('shows a load error with a retry', async () => {
    api.fetchUserTaskSchedules.mockRejectedValueOnce(new ApiError(500, '')).mockResolvedValue([schedule()])
    const user = userEvent.setup()
    renderPage()

    const alerts = await screen.findAllByRole('alert')
    expect(alerts[0]).toHaveTextContent('Aufgaben konnten nicht geladen werden.')
    await user.click(within(alerts[0]).getByRole('button', { name: 'Erneut versuchen' }))
    expect(await screen.findByRole('heading', { name: 'Aktivitäten neu verarbeiten', level: 3 })).toBeInTheDocument()
  })

  it('refreshes the list when a schedule was planned elsewhere', async () => {
    const { queryClient } = renderPage()
    await screen.findByText(/Du hast noch nichts geplant/)
    api.fetchUserTaskSchedules.mockResolvedValue([schedule()])

    await queryClient.invalidateQueries({ queryKey: USER_TASK_SCHEDULES_QUERY_KEY })

    expect(await screen.findByRole('heading', { name: 'Aktivitäten neu verarbeiten', level: 3 })).toBeInTheDocument()
  })

  it('runs a schedule now and says so until the run starts', async () => {
    api.fetchUserTaskSchedules.mockResolvedValue([schedule()])
    api.runUserTaskScheduleNow.mockResolvedValue({ status: 'requested' })
    const user = userEvent.setup()
    renderPage()

    await user.click(await screen.findByRole('button', { name: 'Jetzt ausführen: Aktivitäten neu verarbeiten' }))

    expect(api.runUserTaskScheduleNow).toHaveBeenCalledWith('sched-1')
    expect(api.addToast).toHaveBeenCalledWith({ type: 'info', title: 'Lauf angefordert' })
    expect(await screen.findByText('Lauf angefordert')).toBeInTheDocument()
  })

  it('explains a run-now that came too soon after the last run', async () => {
    api.fetchUserTaskSchedules.mockResolvedValue([schedule()])
    api.runUserTaskScheduleNow.mockRejectedValue(new ApiError(429, '', { error: 'rate_limited', message: 'english' }))
    const user = userEvent.setup()
    renderPage()

    await user.click(await screen.findByRole('button', { name: 'Jetzt ausführen: Aktivitäten neu verarbeiten' }))

    await waitFor(() =>
      expect(api.addToast).toHaveBeenCalledWith({
        type: 'error',
        title: 'Lauf konnte nicht angefordert werden',
        message: 'Diese Aufgabe lief gerade erst. Bitte versuche es später erneut.',
        duration: 0,
      }),
    )
  })

  it('does not offer run-now for a disabled schedule', async () => {
    api.fetchUserTaskSchedules.mockResolvedValue([schedule({ enabled: false })])
    renderPage()

    expect(await screen.findByRole('button', { name: 'Jetzt ausführen: Aktivitäten neu verarbeiten' })).toBeDisabled()
    expect(screen.getByText('Deaktiviert')).toBeInTheDocument()
  })

  it('offers no run-now for an event schedule', async () => {
    api.fetchUserTaskSchedules.mockResolvedValue([
      schedule({
        id: 'sched-other-event',
        label: 'Nach Ereignis',
        params: {},
        timing: { kind: 'event', event_key: 'other.event' },
        next_run_at: null,
      }),
    ])
    renderPage()

    expect(await screen.findByRole('button', { name: 'Bearbeiten: Nach Ereignis' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /Jetzt ausführen/ })).not.toBeInTheDocument()
  })

  it('deletes a schedule after confirmation', async () => {
    api.fetchUserTaskSchedules.mockResolvedValueOnce([schedule()]).mockResolvedValue([])
    api.deleteUserTaskSchedule.mockResolvedValue(undefined)
    const user = userEvent.setup()
    renderPage()

    await user.click(await screen.findByRole('button', { name: 'Löschen: Aktivitäten neu verarbeiten' }))
    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByText('Diese geplante Aufgabe löschen? Sie läuft danach nicht mehr.')).toBeInTheDocument()
    expect(api.deleteUserTaskSchedule).not.toHaveBeenCalled()
    await user.click(within(dialog).getByRole('button', { name: 'Löschen' }))

    expect(api.deleteUserTaskSchedule).toHaveBeenCalledWith('sched-1')
    expect(await screen.findByText(/Du hast noch nichts geplant/)).toBeInTheDocument()
    expect(api.addToast).toHaveBeenCalledWith({ type: 'success', title: 'Geplante Aufgabe gelöscht' })
  })

  it('edits a schedule in the user editor, weekly or monthly only', async () => {
    api.fetchUserTaskSchedules.mockResolvedValue([schedule()])
    const user = userEvent.setup()
    renderPage()

    await user.click(await screen.findByRole('button', { name: 'Bearbeiten: Aktivitäten neu verarbeiten' }))

    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByText('Zeitplan bearbeiten')).toBeInTheDocument()
    const frequency = within(dialog).getAllByRole('combobox')[0] as HTMLSelectElement
    const options = Array.from(frequency.options).map(o => o.value)
    expect(options).toEqual(['weekly', 'monthly'])
    await waitFor(() => expect(api.preview).toHaveBeenCalled())
  })

  describe('switch after map data updates', () => {
    it('is off by default and creates the event schedule when switched on', async () => {
      api.createUserTaskSchedule.mockImplementation(async () => {
        api.fetchUserTaskSchedules.mockResolvedValue([EVENT_SCHEDULE])
        return EVENT_SCHEDULE
      })
      const user = userEvent.setup()
      renderPage()

      expect(await screen.findByText(/aus den Originaldateien neu ausgewertet, höchstens einmal am Tag/)).toBeVisible()
      await waitFor(() => expect(switchControl()).toBeEnabled())
      expect(switchControl()).toHaveAttribute('aria-checked', 'false')
      await user.click(switchControl())

      expect(api.createUserTaskSchedule).toHaveBeenCalledWith({
        task_key: 'activities.recompute',
        params: {},
        timing: { kind: 'event', event_key: 'geodata.changed' },
      })
      await waitFor(() => expect(switchControl()).toHaveAttribute('aria-checked', 'true'))
    })

    it('disables the existing event schedule when switched off', async () => {
      api.fetchUserTaskSchedules.mockResolvedValue([EVENT_SCHEDULE])
      api.updateUserTaskSchedule.mockResolvedValue({ ...EVENT_SCHEDULE, enabled: false })
      const user = userEvent.setup()
      renderPage()

      await waitFor(() => expect(switchControl()).toHaveAttribute('aria-checked', 'true'))
      await user.click(switchControl())

      expect(api.updateUserTaskSchedule).toHaveBeenCalledWith('sched-event', { enabled: false })
      expect(api.createUserTaskSchedule).not.toHaveBeenCalled()
    })

    it('re-enables a disabled event schedule instead of creating a second one', async () => {
      api.fetchUserTaskSchedules.mockResolvedValue([{ ...EVENT_SCHEDULE, enabled: false }])
      api.updateUserTaskSchedule.mockResolvedValue(EVENT_SCHEDULE)
      const user = userEvent.setup()
      renderPage()

      await waitFor(() => expect(switchControl()).toBeEnabled())
      await user.click(switchControl())

      expect(api.updateUserTaskSchedule).toHaveBeenCalledWith('sched-event', { enabled: true })
      expect(api.createUserTaskSchedule).not.toHaveBeenCalled()
    })

    it('keeps the state and shows an error when saving fails', async () => {
      api.createUserTaskSchedule.mockRejectedValue(
        new ApiError(409, '', { error: 'event_schedule_exists', message: 'english' }),
      )
      const user = userEvent.setup()
      renderPage()

      await waitFor(() => expect(switchControl()).toBeEnabled())
      await user.click(switchControl())

      await waitFor(() =>
        expect(api.addToast).toHaveBeenCalledWith({
          type: 'error',
          title: 'Die Einstellung konnte nicht gespeichert werden.',
          message: 'Das Neuauswerten nach Kartenupdates ist bereits eingeschaltet.',
          duration: 0,
        }),
      )
      expect(switchControl()).toHaveAttribute('aria-checked', 'false')
    })

    it('is not shown when the task cannot follow map data updates', async () => {
      api.fetchUserTasks.mockResolvedValue([{ ...RECOMPUTE_TASK, event_keys: [] }])
      renderPage()

      await screen.findByText(/Du hast noch nichts geplant/)
      expect(screen.queryByRole('switch')).not.toBeInTheDocument()
    })
  })

  describe('history', () => {
    it('shows own runs with progress, trigger and result', async () => {
      api.fetchUserTaskRuns.mockResolvedValue([
        run({
          id: 'run-2',
          status: 'running',
          progress_current: 12,
          progress_total: 40,
          triggered_by: 'event',
          finished_at: null,
        }),
        run({
          message_code: 'workshopOperations.reprocess.run.done',
          params: { processed: 40, failed: 0, total: 40 },
        }),
      ])
      renderPage()

      const table = await screen.findByRole('table')
      expect(within(table).getByText('12 von 40')).toBeInTheDocument()
      expect(within(table).getByText('Kartenupdate')).toBeInTheDocument()
      expect(within(table).getByText('Neu verarbeitet: 40 von 40. Fehlgeschlagen: 0.')).toBeInTheDocument()
      expect(api.fetchUserTaskRuns).toHaveBeenCalledWith({ limit: 50, before: undefined })
    })

    it('cancels a running run of the user', async () => {
      api.fetchUserTaskRuns.mockResolvedValue([run({ status: 'running', cancellable: true, finished_at: null })])
      api.cancelUserTaskRun.mockResolvedValue({ status: 'cancel_requested' })
      const user = userEvent.setup()
      renderPage()

      await user.click(await screen.findByRole('button', { name: 'Lauf abbrechen: Aktivitäten neu verarbeiten' }))

      expect(api.cancelUserTaskRun).toHaveBeenCalledWith('run-1')
      expect(await screen.findByText('Abbruch angefordert')).toBeInTheDocument()
    })

    it('loads older runs page by page', async () => {
      const page = Array.from({ length: 50 }, (_, i) =>
        run({ id: `run-${i}`, started_at: `2025-11-${String((i % 28) + 1).padStart(2, '0')}T03:00:00Z` }),
      )
      api.fetchUserTaskRuns.mockResolvedValueOnce(page).mockResolvedValue([])
      const user = userEvent.setup()
      renderPage()

      await user.click(await screen.findByRole('button', { name: 'Mehr laden' }))

      await waitFor(() =>
        expect(api.fetchUserTaskRuns).toHaveBeenLastCalledWith({
          limit: 50,
          before: `${page[49].started_at},${page[49].id}`,
        }),
      )
    })
  })
})
