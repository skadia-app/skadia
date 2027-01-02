import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '@/api/client'
import { USER_TASK_SCHEDULES_QUERY_KEY, type TaskRun, type UserTaskInfo, type UserTaskSchedule } from '@/api/tasks'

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

import WorkshopTasksPage, { ACTIVE_POLL_MS, ERROR_POLL_MS, pollInterval } from './WorkshopTasksPage'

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

  it('shows a schedule whose last run was stopped on request as cancelled, not as failed', async () => {
    api.fetchUserTaskSchedules.mockResolvedValue([
      schedule({
        last_run_at: '2025-12-01T03:00:00Z',
        last_status: 'failed',
        last_error: 'cancelled',
        last_message_code: 'cancelled',
      }),
    ])
    renderPage()

    const item = (await screen.findByRole('heading', { name: 'Aktivitäten neu verarbeiten', level: 3 })).closest('li')
    const scope = within(item as HTMLElement)
    expect(scope.getByText('Abgebrochen')).toBeInTheDocument()
    expect(scope.queryByText('Fehlgeschlagen')).not.toBeInTheDocument()
    expect(scope.queryByText(/fehlgeschlagen/)).not.toBeInTheDocument()
    expect((item as HTMLElement).querySelector('.text-red-600, .text-red-700')).toBeNull()
  })

  it('names why the engine switched a schedule off when its owner may no longer run it', async () => {
    api.fetchUserTaskSchedules.mockResolvedValue([
      schedule({
        enabled: false,
        next_run_at: null,
        last_run_at: '2025-12-01T03:00:00Z',
        last_status: 'failed',
        last_error: 'owner_not_permitted',
      }),
      schedule({ id: 'sched-2', label: 'Andere', enabled: false, next_run_at: null, last_error: null }),
    ])
    renderPage()

    const reason = await screen.findByText('Abgeschaltet, weil der Besitzer diese Aufgabe nicht mehr ausführen darf')
    // Once, with the schedule it belongs to; the stored code is no failure of the last run.
    expect(screen.getAllByText(/Abgeschaltet, weil/)).toHaveLength(1)
    expect(within(reason.closest('li') as HTMLElement).getByText('Deaktiviert')).toBeInTheDocument()
    expect(screen.queryByText('Der Lauf ist fehlgeschlagen. Die technische Meldung steht darunter.')).toBeNull()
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

  it('runs a disabled schedule without enabling it', async () => {
    api.fetchUserTaskSchedules.mockResolvedValue([schedule({ enabled: false, run_now_allowed: true })])
    api.runUserTaskScheduleNow.mockResolvedValue({ status: 'requested' })
    renderPage()

    await userEvent.click(await screen.findByRole('button', { name: 'Jetzt ausführen: Aktivitäten neu verarbeiten' }))
    expect(api.runUserTaskScheduleNow).toHaveBeenCalledWith('sched-1')
    expect(api.updateUserTaskSchedule).not.toHaveBeenCalled()
    expect(screen.getByText('Deaktiviert')).toBeInTheDocument()
  })

  it('shows a waiting manual request after reload and blocks duplicate clicks', async () => {
    api.fetchUserTaskSchedules.mockResolvedValue([
      schedule({ enabled: false, run_now_allowed: true, run_now_pending: true }),
    ])
    renderPage()
    expect(await screen.findByText('Lauf angefordert')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /Jetzt ausführen/ })).toBeDisabled()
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
      api.createUserTaskSchedule.mockRejectedValue(new ApiError(429, '', { error: 'rate_limited', message: 'english' }))
      const user = userEvent.setup()
      renderPage()

      await waitFor(() => expect(switchControl()).toBeEnabled())
      await user.click(switchControl())

      await waitFor(() =>
        expect(api.addToast).toHaveBeenCalledWith({
          type: 'error',
          title: 'Die Einstellung konnte nicht gespeichert werden.',
          message: 'Diese Aufgabe lief gerade erst. Bitte versuche es später erneut.',
          duration: 0,
        }),
      )
      expect(switchControl()).toHaveAttribute('aria-checked', 'false')
    })

    it('switches on the schedule another tab created instead of reporting a conflict', async () => {
      api.createUserTaskSchedule.mockRejectedValue(
        new ApiError(409, '', { error: 'event_schedule_exists', message: 'english' }),
      )
      api.fetchUserTaskSchedules.mockResolvedValueOnce([]).mockResolvedValue([{ ...EVENT_SCHEDULE, enabled: false }])
      api.updateUserTaskSchedule.mockImplementation(async () => {
        api.fetchUserTaskSchedules.mockResolvedValue([EVENT_SCHEDULE])
        return EVENT_SCHEDULE
      })
      const user = userEvent.setup()
      renderPage()

      await waitFor(() => expect(switchControl()).toBeEnabled())
      await user.click(switchControl())

      await waitFor(() => expect(api.updateUserTaskSchedule).toHaveBeenCalledWith('sched-event', { enabled: true }))
      expect(api.addToast).not.toHaveBeenCalled()
      await waitFor(() => expect(switchControl()).toHaveAttribute('aria-checked', 'true'))
    })

    it('accepts an event schedule that is already on without a second save', async () => {
      api.createUserTaskSchedule.mockRejectedValue(new ApiError(409, '', { error: 'event_schedule_exists' }))
      api.fetchUserTaskSchedules.mockResolvedValueOnce([]).mockResolvedValue([EVENT_SCHEDULE])
      const user = userEvent.setup()
      renderPage()

      await waitFor(() => expect(switchControl()).toBeEnabled())
      await user.click(switchControl())

      await waitFor(() => expect(switchControl()).toHaveAttribute('aria-checked', 'true'))
      expect(api.updateUserTaskSchedule).not.toHaveBeenCalled()
      expect(api.addToast).not.toHaveBeenCalled()
    })

    it('says so when the existing schedule cannot be found after a conflict', async () => {
      api.createUserTaskSchedule.mockRejectedValue(new ApiError(409, '', { error: 'event_schedule_exists' }))
      const user = userEvent.setup()
      renderPage()

      await waitFor(() => expect(switchControl()).toBeEnabled())
      await user.click(switchControl())

      await waitFor(() =>
        expect(api.addToast).toHaveBeenCalledWith(
          expect.objectContaining({
            type: 'error',
            message: 'Das Neuauswerten nach Kartenupdates gibt es schon. Die Seite wurde aktualisiert.',
          }),
        ),
      )
    })

    it('shows why the last run skipped or failed', async () => {
      api.fetchUserTaskSchedules.mockResolvedValue([
        {
          ...EVENT_SCHEDULE,
          last_run_at: '2025-12-01T03:00:00Z',
          last_status: 'skipped',
          last_error: 'no_matching_scope',
        },
      ])
      const view = renderPage()

      expect(await screen.findByText(/Letzter Lauf: .* · Übersprungen/)).toBeInTheDocument()
      expect(screen.getByText(/Der gewählte Umfang nutzt keine Kartendaten/)).toBeInTheDocument()

      api.fetchUserTaskSchedules.mockResolvedValue([
        {
          ...EVENT_SCHEDULE,
          last_run_at: '2025-12-02T03:00:00Z',
          last_status: 'failed',
          last_message_code: 'workshopOperations.reprocess.run.scopeUnavailable',
        },
      ])
      await view.queryClient.invalidateQueries({ queryKey: USER_TASK_SCHEDULES_QUERY_KEY })

      expect(await screen.findByText(/Letzter Lauf: .* · Fehlgeschlagen/)).toBeInTheDocument()
      expect(screen.getByText(/Neu verarbeiten war nicht möglich/)).toBeInTheDocument()
    })

    it('shows a run that was stopped on request as cancelled, not as a failure', async () => {
      api.fetchUserTaskSchedules.mockResolvedValue([
        {
          ...EVENT_SCHEDULE,
          last_run_at: '2025-12-01T03:00:00Z',
          last_status: 'failed',
          last_error: 'cancelled',
          last_message_code: 'cancelled',
        },
      ])
      renderPage()

      expect(await screen.findByText(/Letzter Lauf: .* · Abgebrochen/)).toBeInTheDocument()
      expect(screen.queryByText(/Fehlgeschlagen/)).not.toBeInTheDocument()
    })

    it('links the hint and, when the task is off, the reason to the switch', async () => {
      api.fetchUserTasks.mockResolvedValue([
        { ...RECOMPUTE_TASK, enabled: false, disabled_reason_code: 'server_config' },
      ])
      renderPage()

      await screen.findByText(/aus den Originaldateien neu ausgewertet/)
      await waitFor(() => expect(switchControl()).toBeDisabled())
      const described = (switchControl().getAttribute('aria-describedby') ?? '').split(' ')
      expect(described).toHaveLength(2)
      const texts = described.map(id => document.getElementById(id)?.textContent ?? '')
      expect(texts[0]).toMatch(/aus den Originaldateien neu ausgewertet/)
      expect(texts[1]).not.toBe('')
    })

    it('still lets a switched-on schedule be switched off while the task is off', async () => {
      api.fetchUserTasks.mockResolvedValue([{ ...RECOMPUTE_TASK, enabled: false }])
      api.fetchUserTaskSchedules.mockResolvedValue([EVENT_SCHEDULE])
      api.updateUserTaskSchedule.mockResolvedValue({ ...EVENT_SCHEDULE, enabled: false })
      const user = userEvent.setup()
      renderPage()

      await waitFor(() => expect(switchControl()).toHaveAttribute('aria-checked', 'true'))
      expect(switchControl()).toBeEnabled()
      await user.click(switchControl())

      expect(api.updateUserTaskSchedule).toHaveBeenCalledWith('sched-event', { enabled: false })
    })

    it('shows a load error with a retry when the tasks cannot be loaded', async () => {
      api.fetchUserTasks.mockRejectedValueOnce(new ApiError(503, '')).mockResolvedValue([RECOMPUTE_TASK])
      const user = userEvent.setup()
      renderPage()

      const alert = await screen.findByRole('alert')
      expect(alert).toHaveTextContent('Aufgaben konnten nicht geladen werden.')
      expect(screen.queryByRole('switch')).not.toBeInTheDocument()
      await user.click(within(alert).getByRole('button', { name: 'Erneut versuchen' }))

      await waitFor(() => expect(switchControl()).toBeInTheDocument())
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

    it('shows a cancelled run in a neutral state and a failed one in red', async () => {
      api.fetchUserTaskRuns.mockResolvedValue([
        run({ id: 'run-c', status: 'failed', error: 'cancelled', message_code: 'cancelled' }),
        run({ id: 'run-f', status: 'failed', error: 'boom', message_code: 'timeout' }),
      ])
      renderPage()

      const table = await screen.findByRole('table')
      const [, cancelledRow, failedRow] = within(table).getAllByRole('row')
      expect(within(cancelledRow).getByText('Abgebrochen')).toBeInTheDocument()
      expect(within(cancelledRow).queryByText('Fehlgeschlagen')).not.toBeInTheDocument()
      expect(cancelledRow.querySelector('.text-red-600, .text-red-700')).toBeNull()
      expect(within(failedRow).getByText('Fehlgeschlagen')).toBeInTheDocument()
      expect(failedRow.querySelector('.text-red-600')).not.toBeNull()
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

describe('pollInterval', () => {
  it('does not poll while nothing is active', () => {
    expect(pollInterval(false, false)).toBe(false)
    expect(pollInterval(false, true)).toBe(false)
  })

  it('polls an active run, slower the more pages it reloads', () => {
    expect(pollInterval(true, false)).toBe(ACTIVE_POLL_MS)
    expect(pollInterval(true, false, 4)).toBe(ACTIVE_POLL_MS * 4)
    expect(pollInterval(true, false, 0)).toBe(ACTIVE_POLL_MS)
  })

  it('backs off after a failed refresh of an active run', () => {
    expect(pollInterval(true, true, 3)).toBe(ERROR_POLL_MS)
  })
})
