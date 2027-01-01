import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import '@testing-library/jest-dom'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, describe, expect, it, vi, beforeEach } from 'vitest'
import { ApiError } from '@/api/client'
import { ToastProvider } from '@/lib/toast'
import type { Activity } from '@/api/types'
import type { RecomputeRunStatus } from '@/api/activities'

const {
  fetchActivitiesMock,
  startRecomputeAllMock,
  fetchRecomputeStatusMock,
  fetchUserTasksMock,
  fetchUserTaskSchedulesMock,
  deleteUserTaskScheduleMock,
  createUserTaskScheduleMock,
  addToastMock,
} = vi.hoisted(() => ({
  fetchActivitiesMock: vi.fn(),
  startRecomputeAllMock: vi.fn(),
  fetchRecomputeStatusMock: vi.fn(),
  fetchUserTasksMock: vi.fn(),
  fetchUserTaskSchedulesMock: vi.fn(),
  deleteUserTaskScheduleMock: vi.fn(),
  createUserTaskScheduleMock: vi.fn(),
  addToastMock: vi.fn(),
}))

vi.mock('@/api/activities', () => ({
  fetchActivities: fetchActivitiesMock,
  startRecomputeAll: startRecomputeAllMock,
  fetchRecomputeStatus: fetchRecomputeStatusMock,
}))

vi.mock('@/api/tasks', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/tasks')>()),
  fetchUserTasks: fetchUserTasksMock,
  fetchUserTaskSchedules: fetchUserTaskSchedulesMock,
  deleteUserTaskSchedule: deleteUserTaskScheduleMock,
  createUserTaskSchedule: createUserTaskScheduleMock,
  userTaskScheduleClient: {
    create: createUserTaskScheduleMock,
    update: vi.fn(),
    preview: vi.fn().mockResolvedValue({ next_runs: [] }),
  },
}))

vi.mock('@/lib/toast', async importOriginal => ({
  ...(await importOriginal<typeof import('@/lib/toast')>()),
  useToast: () => ({ addToast: addToastMock, removeToast: vi.fn(), clearGroup: vi.fn(), toasts: [] }),
}))

// The open-hints count would take a call of the mocked activity list.
vi.mock('@/hooks/useOpenValueReviewCount', () => ({ useOpenValueReviewCount: () => ({ count: null }) }))

import WorkshopReprocessPage, {
  RECOMPUTE_STATUS_ERROR_POLL_MS,
  RECOMPUTE_STATUS_POLL_MS,
} from '../WorkshopReprocessPage'

function makeActivity(id: string, title: string): Activity {
  return {
    id,
    user_id: 'user-1',
    title,
    title_auto: null,
    sport_type: 'cycling',
    sub_type: 'mountain',
    started_at: '2025-09-03T10:00:00Z',
    timezone: 'Europe/Berlin',
  } as Activity
}

function renderPage() {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })

  return render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <ToastProvider>
          <WorkshopReprocessPage />
        </ToastProvider>
      </QueryClientProvider>
    </MemoryRouter>,
  )
}

function resetApiMocks() {
  fetchActivitiesMock.mockReset()
  startRecomputeAllMock.mockReset()
  fetchRecomputeStatusMock.mockReset()
  fetchRecomputeStatusMock.mockResolvedValue({ status: 'idle' })
  fetchUserTasksMock.mockReset()
  fetchUserTasksMock.mockResolvedValue([])
  fetchUserTaskSchedulesMock.mockReset()
  fetchUserTaskSchedulesMock.mockResolvedValue([])
  deleteUserTaskScheduleMock.mockReset()
  deleteUserTaskScheduleMock.mockResolvedValue(undefined)
  createUserTaskScheduleMock.mockReset()
  addToastMock.mockReset()
}

describe('WorkshopReprocessPage activity selection', () => {
  beforeEach(() => {
    resetApiMocks()
  })

  it('sends the search text to the activities API instead of filtering only the first loaded page', async () => {
    fetchActivitiesMock.mockResolvedValue({
      activities: [makeActivity('a1', 'Beispielwald Nord')],
      next_cursor: null,
      total: 1,
    })

    renderPage()
    fireEvent.click(screen.getByRole('button', { name: 'Auswahl' }))
    fireEvent.change(screen.getByPlaceholderText('Titel oder Sportart suchen...'), {
      target: { value: 'beispielwald nord' },
    })

    await waitFor(() => {
      expect(fetchActivitiesMock).toHaveBeenCalledWith(undefined, 100, undefined, undefined, {
        search: 'beispielwald nord',
      })
    })
  })

  it('loads the next cursor page without clearing selected ids', async () => {
    fetchActivitiesMock
      .mockResolvedValueOnce({
        activities: [makeActivity('a1', 'Beispielwald Nord')],
        next_cursor: 'cursor-1',
        total: 2,
      })
      .mockResolvedValueOnce({ activities: [makeActivity('a2', 'Beispielwald Nord')], next_cursor: null, total: 2 })

    renderPage()
    fireEvent.click(screen.getByRole('button', { name: 'Auswahl' }))

    await screen.findByText('Beispielwald Nord')
    fireEvent.click(screen.getByText('Beispielwald Nord'))
    fireEvent.click(screen.getByRole('button', { name: 'Weitere laden' }))

    await waitFor(() => {
      expect(fetchActivitiesMock).toHaveBeenCalledWith('cursor-1', 100, undefined, undefined, undefined)
    })
    expect(screen.getByText('1 ausgewählt')).toBeInTheDocument()
  })

  it('offers auto title recompute and does not claim tags always remain unchanged', () => {
    fetchActivitiesMock.mockResolvedValue({ activities: [], next_cursor: null, total: 0 })

    renderPage()

    expect(screen.getByLabelText('Automatische Benennung')).toBeInTheDocument()
    expect(screen.queryByText(/Tags\) bleiben erhalten/)).not.toBeInTheDocument()
    expect(screen.getByText(/Tags bleiben nur unverändert/)).toBeInTheDocument()
  })

  it('uses scope-aware tag preservation copy in the confirmation dialog', () => {
    fetchActivitiesMock.mockResolvedValue({ activities: [], next_cursor: null, total: 0 })

    renderPage()
    fireEvent.click(screen.getByRole('button', { name: 'Neu verarbeiten' }))

    expect(screen.queryByText(/Tags, Sichtbarkeit\) bleiben erhalten/)).not.toBeInTheDocument()
    expect(screen.getByText(/Automations- und Systemtags neu ausgewertet/)).toBeInTheDocument()
  })
})

function running(overrides: Partial<RecomputeRunStatus> = {}): RecomputeRunStatus {
  return {
    status: 'running',
    job_id: 'job-1',
    schedule_id: 'sched-1',
    processed: 3,
    errors: 0,
    total: 10,
    started_at: '2026-12-09T10:00:05Z',
    ...overrides,
  }
}

async function startFromConfirm() {
  fireEvent.click(screen.getByRole('button', { name: 'Neu verarbeiten' }))
  const dialog = await screen.findByRole('dialog', { name: 'Aktivitäten neu verarbeiten?' })
  fireEvent.click(within(dialog).getByRole('button', { name: 'Bestätigen' }))
}

describe('WorkshopReprocessPage start', () => {
  beforeEach(() => {
    resetApiMocks()
    fetchActivitiesMock.mockResolvedValue({ activities: [], next_cursor: null, total: 0 })
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  it('starts in the background, waits for the run and follows it to the end', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    startRecomputeAllMock.mockResolvedValue({ status: 'requested', schedule_id: 'sched-1' })
    renderPage()
    await waitFor(() => expect(fetchRecomputeStatusMock).toHaveBeenCalledWith(undefined))

    fireEvent.change(screen.getByRole('combobox', { name: 'Sportart' }), { target: { value: 'cycling' } })
    fetchRecomputeStatusMock
      .mockResolvedValueOnce({ status: 'waiting', schedule_id: 'sched-1' })
      .mockResolvedValueOnce(running())
      .mockResolvedValue({
        ...running({ processed: 9, errors: 1 }),
        status: 'completed',
        finished_at: '2026-12-09T10:02:00Z',
        message_code: 'workshopOperations.reprocess.run.done',
      })
    await startFromConfirm()

    await waitFor(() =>
      expect(startRecomputeAllMock).toHaveBeenCalledWith(expect.objectContaining({ sport_types: ['cycling'] })),
    )
    const status = await screen.findByRole('status')
    expect(within(status).getByText('wartet auf Start')).toBeInTheDocument()
    expect(within(status).getByText(/sobald der Server Kapazität frei hat/)).toBeInTheDocument()
    expect(fetchRecomputeStatusMock).toHaveBeenLastCalledWith('sched-1')
    expect(screen.getByRole('button', { name: 'Neu verarbeiten' })).toBeDisabled()
    expect(addToastMock).toHaveBeenCalledWith(
      expect.objectContaining({ type: 'info', title: 'Neu verarbeiten angefordert' }),
    )

    await act(() => vi.advanceTimersByTimeAsync(RECOMPUTE_STATUS_POLL_MS))
    expect(await screen.findByText('läuft – 3 von 10 verarbeitet')).toBeInTheDocument()

    await act(() => vi.advanceTimersByTimeAsync(RECOMPUTE_STATUS_POLL_MS))
    expect(await screen.findByText('abgeschlossen')).toBeInTheDocument()
    expect(screen.getByText('Neu verarbeitet: 9 von 10. Fehlgeschlagen: 1.')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Neu verarbeiten' })).toBeEnabled()

    // Finished: no more polling.
    const calls = fetchRecomputeStatusMock.mock.calls.length
    await act(() => vi.advanceTimersByTimeAsync(RECOMPUTE_STATUS_POLL_MS * 3))
    expect(fetchRecomputeStatusMock).toHaveBeenCalledTimes(calls)
  })

  it('names activities that were recomputed only in part', async () => {
    startRecomputeAllMock.mockResolvedValue({ status: 'requested', schedule_id: 'sched-1' })
    renderPage()
    await waitFor(() => expect(fetchRecomputeStatusMock).toHaveBeenCalled())
    fetchRecomputeStatusMock.mockResolvedValue({
      ...running({ processed: 10, partial: 2, skipped_stages: { sensors: 1, streams: 2 } }),
      status: 'completed',
      finished_at: '2026-12-09T10:02:00Z',
      message_code: 'workshopOperations.reprocess.run.done',
    })
    await startFromConfirm()
    const status = await screen.findByRole('status')
    expect(within(status).getByText('Neu verarbeitet: 10 von 10. Fehlgeschlagen: 0.')).toBeInTheDocument()
    expect(
      within(status).getByText(
        '2 Aktivitäten konnten nur teilweise neu verarbeitet werden, weil ihre Originaldateien fehlen. Übersprungen: Sensoren und Streams & Track.',
      ),
    ).toBeInTheDocument()
  })

  it('names the parts a run left out', async () => {
    startRecomputeAllMock.mockResolvedValue({ status: 'requested', schedule_id: 'sched-1' })
    renderPage()
    await waitFor(() => expect(fetchRecomputeStatusMock).toHaveBeenCalled())
    fetchRecomputeStatusMock.mockResolvedValue({
      ...running({ processed: 10, skipped_scopes: ['summits', 'surfaces'] }),
      status: 'completed',
      finished_at: '2026-12-09T10:02:00Z',
    })
    await startFromConfirm()
    const status = await screen.findByRole('status')
    expect(
      within(status).getByText(
        'Nicht neu berechnet, weil auf diesem Server nicht verfügbar: Gipfel & Pässe und Untergrundtypen.',
      ),
    ).toBeInTheDocument()
  })

  it('names a start that waits for a free server', async () => {
    fetchRecomputeStatusMock.mockResolvedValue({
      status: 'waiting',
      schedule_id: 'sched-1',
      due_at: '2026-12-09T10:00:00Z',
      wait_reason: 'queued',
    })
    renderPage()
    const status = await screen.findByRole('status')
    expect(within(status).getByText('wartet auf einen freien Server')).toBeInTheDocument()
    expect(within(status).getByText(/sobald der Server Kapazität frei hat/)).toBeInTheDocument()
  })

  it('names the time of the new attempt while a failed start waits for its retry', async () => {
    const soon = new Date()
    soon.setHours(soon.getHours() < 22 ? soon.getHours() + 1 : 23, 15, 0, 0)
    fetchRecomputeStatusMock.mockResolvedValue({
      status: 'waiting',
      schedule_id: 'sched-1',
      due_at: soon.toISOString(),
      wait_reason: 'retry',
    })
    renderPage()
    const status = await screen.findByRole('status')
    const hhmm = `${String(soon.getHours()).padStart(2, '0')}:15`
    expect(within(status).getByText(`neuer Versuch um ${hhmm}`)).toBeInTheDocument()
    expect(within(status).getByText(/automatisch erneut versucht/)).toBeInTheDocument()
  })

  it('names the day of a new attempt that is not today', async () => {
    const later = new Date()
    later.setDate(later.getDate() + 2)
    later.setHours(9, 30, 0, 0)
    fetchRecomputeStatusMock.mockResolvedValue({
      status: 'waiting',
      schedule_id: 'sched-1',
      due_at: later.toISOString(),
      wait_reason: 'retry',
    })
    renderPage()
    const status = await screen.findByRole('status')
    expect(within(status).getByText(/^neuer Versuch am .*09:30/)).toBeInTheDocument()
  })

  it('withdraws a waiting direct start and shows the state afterwards', async () => {
    fetchRecomputeStatusMock.mockResolvedValue({ status: 'waiting', schedule_id: 'sched-1', wait_reason: 'queued' })
    renderPage()
    const withdraw = await screen.findByRole('button', { name: 'Start zurückziehen' })
    fetchRecomputeStatusMock.mockResolvedValue({ status: 'idle' })

    fireEvent.click(withdraw)

    await waitFor(() => expect(deleteUserTaskScheduleMock).toHaveBeenCalledWith('sched-1'))
    await waitFor(() => expect(screen.queryByRole('status')).not.toBeInTheDocument())
    expect(addToastMock).toHaveBeenCalledWith(expect.objectContaining({ type: 'info', title: 'Start zurückgezogen' }))
  })

  it('does not offer to withdraw a schedule the user planned', async () => {
    fetchRecomputeStatusMock.mockResolvedValue({ status: 'waiting', schedule_id: 'sched-1', wait_reason: 'retry' })
    fetchUserTaskSchedulesMock.mockResolvedValue([{ id: 'sched-1' }])
    renderPage()
    await screen.findByRole('status')
    await waitFor(() => expect(fetchUserTaskSchedulesMock).toHaveBeenCalled())
    expect(screen.queryByRole('button', { name: 'Start zurückziehen' })).not.toBeInTheDocument()
  })

  it('reports a withdraw that was refused and reads the state again', async () => {
    fetchRecomputeStatusMock.mockResolvedValue({ status: 'waiting', schedule_id: 'sched-1', wait_reason: 'queued' })
    deleteUserTaskScheduleMock.mockRejectedValue(new ApiError(404, ''))
    renderPage()
    fireEvent.click(await screen.findByRole('button', { name: 'Start zurückziehen' }))

    await waitFor(() =>
      expect(addToastMock).toHaveBeenCalledWith(
        expect.objectContaining({ type: 'error', title: 'Start konnte nicht zurückgezogen werden', duration: 0 }),
      ),
    )
    await waitFor(() => expect(fetchRecomputeStatusMock.mock.calls.length).toBeGreaterThan(1))
  })

  it('shows the recompute that already waits or runs instead of starting another', async () => {
    startRecomputeAllMock.mockResolvedValue({ status: 'already_running', schedule_id: 'sched-0', job_id: 'job-0' })
    renderPage()
    await waitFor(() => expect(fetchRecomputeStatusMock).toHaveBeenCalled())
    fetchRecomputeStatusMock.mockResolvedValue(running({ schedule_id: 'sched-0', processed: 40, total: 120 }))

    await startFromConfirm()

    expect(await screen.findByText('läuft – 40 von 120 verarbeitet')).toBeInTheDocument()
    expect(fetchRecomputeStatusMock).toHaveBeenCalledWith('sched-0')
    expect(addToastMock).toHaveBeenCalledWith(
      expect.objectContaining({ type: 'warning', title: 'Neuverarbeitung läuft bereits' }),
    )
  })

  it('shows a recompute that is already running when the page opens', async () => {
    fetchRecomputeStatusMock.mockResolvedValue(running({ errors: 2 }))
    renderPage()
    expect(await screen.findByText('läuft – 3 von 10 verarbeitet')).toBeInTheDocument()
    expect(screen.getByText('2 Fehler')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Neu verarbeiten' })).toBeDisabled()
  })

  it('does not bring up an old finished recompute when the page opens', async () => {
    fetchRecomputeStatusMock.mockResolvedValue({ ...running(), status: 'completed' })
    renderPage()
    await waitFor(() => expect(fetchRecomputeStatusMock).toHaveBeenCalled())
    expect(screen.queryByRole('status')).not.toBeInTheDocument()
  })

  it('names why a run failed', async () => {
    startRecomputeAllMock.mockResolvedValue({ status: 'requested', schedule_id: 'sched-1' })
    renderPage()
    await waitFor(() => expect(fetchRecomputeStatusMock).toHaveBeenCalled())
    fetchRecomputeStatusMock.mockResolvedValue({
      ...running({ processed: 5, errors: 5 }),
      status: 'failed',
      message_code: 'workshopOperations.reprocess.run.tooManyFailures',
    })
    await startFromConfirm()
    expect(await screen.findByText('fehlgeschlagen')).toBeInTheDocument()
    expect(
      screen.getByText(
        'Zu viele Aktivitäten ließen sich nicht neu verarbeiten (5 von 10), daher gilt der Lauf als fehlgeschlagen.',
      ),
    ).toBeInTheDocument()
  })

  it('shows a stopped run as cancelled, not as a failure', async () => {
    startRecomputeAllMock.mockResolvedValue({ status: 'requested', schedule_id: 'sched-1' })
    renderPage()
    await waitFor(() => expect(fetchRecomputeStatusMock).toHaveBeenCalled())
    fetchRecomputeStatusMock.mockResolvedValue({ ...running(), status: 'failed', message_code: 'cancelled' })
    await startFromConfirm()

    expect(await screen.findByText('abgebrochen')).toBeInTheDocument()
    expect(screen.queryByText('fehlgeschlagen')).not.toBeInTheDocument()
    expect(screen.getByRole('status').className).not.toMatch(/red/)
  })

  it('names the reason when the scheduler ended a run', async () => {
    startRecomputeAllMock.mockResolvedValue({ status: 'requested', schedule_id: 'sched-1' })
    renderPage()
    await waitFor(() => expect(fetchRecomputeStatusMock).toHaveBeenCalled())
    fetchRecomputeStatusMock.mockResolvedValue({ ...running(), status: 'failed', message_code: 'timeout' })
    await startFromConfirm()

    expect(await screen.findByText('fehlgeschlagen')).toBeInTheDocument()
    expect(screen.getByText('Zeitlimit überschritten')).toBeInTheDocument()
  })

  it('shows a skipped run with its reason', async () => {
    startRecomputeAllMock.mockResolvedValue({ status: 'requested', schedule_id: 'sched-1' })
    renderPage()
    await waitFor(() => expect(fetchRecomputeStatusMock).toHaveBeenCalled())
    fetchRecomputeStatusMock.mockResolvedValue({
      ...running({ processed: 0, total: 0 }),
      status: 'skipped',
      message_code: 'no_matching_scope',
    })
    await startFromConfirm()

    expect(await screen.findByText('übersprungen')).toBeInTheDocument()
    expect(screen.getByText(/Der gewählte Umfang nutzt keine Kartendaten/)).toBeInTheDocument()
    expect(screen.queryByText('abgeschlossen')).not.toBeInTheDocument()
    expect(screen.queryByText('fehlgeschlagen')).not.toBeInTheDocument()
  })

  it('does not poll while nothing runs', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    renderPage()
    await waitFor(() => expect(fetchRecomputeStatusMock).toHaveBeenCalledTimes(1))

    await act(() => vi.advanceTimersByTimeAsync(RECOMPUTE_STATUS_ERROR_POLL_MS * 2))

    expect(fetchRecomputeStatusMock).toHaveBeenCalledTimes(1)
  })

  it('drops the stale progress when a refresh fails, says so, and tries again slowly', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    fetchRecomputeStatusMock.mockResolvedValueOnce(running()).mockRejectedValue(new ApiError(500, ''))
    renderPage()
    expect(await screen.findByText('läuft – 3 von 10 verarbeitet')).toBeInTheDocument()

    await act(() => vi.advanceTimersByTimeAsync(RECOMPUTE_STATUS_POLL_MS))

    const alert = await screen.findByRole('alert')
    expect(alert).toHaveTextContent('Der Stand der Neuverarbeitung konnte nicht geladen werden.')
    expect(screen.queryByText('läuft – 3 von 10 verarbeitet')).not.toBeInTheDocument()
    // Backs off: the next try comes after the long interval, not the short one.
    const calls = fetchRecomputeStatusMock.mock.calls.length
    await act(() => vi.advanceTimersByTimeAsync(RECOMPUTE_STATUS_POLL_MS * 3))
    expect(fetchRecomputeStatusMock).toHaveBeenCalledTimes(calls)
    fetchRecomputeStatusMock.mockResolvedValue(running({ processed: 7 }))
    await act(() => vi.advanceTimersByTimeAsync(RECOMPUTE_STATUS_ERROR_POLL_MS))
    expect(await screen.findByText('läuft – 7 von 10 verarbeitet')).toBeInTheDocument()
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })

  it('retries the status on request', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    fetchRecomputeStatusMock.mockResolvedValueOnce(running()).mockRejectedValueOnce(new ApiError(500, ''))
    renderPage()
    expect(await screen.findByText('läuft – 3 von 10 verarbeitet')).toBeInTheDocument()
    await act(() => vi.advanceTimersByTimeAsync(RECOMPUTE_STATUS_POLL_MS))
    const alert = await screen.findByRole('alert')
    fetchRecomputeStatusMock.mockResolvedValue(running({ processed: 8 }))

    fireEvent.click(within(alert).getByRole('button', { name: 'Erneut versuchen' }))

    expect(await screen.findByText('läuft – 8 von 10 verarbeitet')).toBeInTheDocument()
  })

  it('names a feature the server lacks when the start is refused', async () => {
    startRecomputeAllMock.mockRejectedValue(
      new ApiError(503, '', { code: 'feature_unavailable', detail: 'feature surface_enrichment is unavailable' }),
    )
    renderPage()
    await startFromConfirm()
    await waitFor(() =>
      expect(addToastMock).toHaveBeenCalledWith(
        expect.objectContaining({
          type: 'error',
          message: 'Diese Funktion ist auf diesem Server gerade nicht verfügbar. Wähle einen anderen Umfang.',
        }),
      ),
    )
  })

  it('names an invalid selection when the start is refused with a 400', async () => {
    startRecomputeAllMock.mockRejectedValue(new ApiError(400, '', { detail: 'invalid filter: too many ids' }))
    renderPage()
    await startFromConfirm()
    await waitFor(() =>
      expect(addToastMock).toHaveBeenCalledWith(
        expect.objectContaining({
          message: 'Die Auswahl ist ungültig oder zu groß. Wähle weniger Aktivitäten oder einen anderen Filter.',
        }),
      ),
    )
  })

  it('reports a refused start', async () => {
    startRecomputeAllMock.mockRejectedValue(new ApiError(503, '', { error: 'engine_unavailable', message: 'x' }))
    renderPage()
    await startFromConfirm()
    await waitFor(() =>
      expect(addToastMock).toHaveBeenCalledWith(
        expect.objectContaining({
          type: 'error',
          title: 'Neuverarbeitung konnte nicht gestartet werden',
          message: 'Auf diesem Server laufen gerade keine Hintergrund-Jobs. Bitte versuche es später erneut.',
          duration: 0,
        }),
      ),
    )
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })
})

describe('WorkshopReprocessPage planning', () => {
  beforeEach(() => {
    resetApiMocks()
    fetchActivitiesMock.mockResolvedValue({ activities: [], next_cursor: null, total: 0 })
    createUserTaskScheduleMock.mockImplementation(async req => ({ id: 'sched-9', ...req }))
    fetchUserTasksMock.mockResolvedValue([
      {
        key: 'activities.recompute',
        schedule_kinds: ['once', 'calendar'],
        min_interval_s: 7 * 86400,
        event_min_interval_s: 86400,
        event_keys: ['geodata.changed'],
        enabled: true,
      },
    ])
  })

  it('plans one recompute with the selected filter', async () => {
    renderPage()
    fireEvent.change(screen.getByRole('combobox', { name: 'Sportart' }), { target: { value: 'running' } })
    await userEvent.click(screen.getByRole('button', { name: 'Einmalig planen …' }))

    const dialog = await screen.findByRole('dialog', { name: 'Neu verarbeiten einmalig planen' })
    expect(within(dialog).getByText('Alle passenden Aktivitäten werden neu verarbeitet.')).toBeInTheDocument()
    const date = within(dialog).getByLabelText('Datum')
    await userEvent.clear(date)
    await userEvent.type(date, '2099-06-01')
    await userEvent.click(within(dialog).getByRole('button', { name: 'Planen' }))

    await waitFor(() =>
      expect(createUserTaskScheduleMock).toHaveBeenCalledWith(
        expect.objectContaining({
          task_key: 'activities.recompute',
          params: expect.objectContaining({ sport_types: ['running'] }),
          timing: expect.objectContaining({ kind: 'once' }),
        }),
      ),
    )
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    expect(startRecomputeAllMock).not.toHaveBeenCalled()
  })

  it('plans a recurring recompute weekly or monthly with the selected filter', async () => {
    renderPage()
    fireEvent.change(screen.getByLabelText('Dateiformat'), { target: { value: 'gpx' } })
    await waitFor(() => expect(fetchUserTasksMock).toHaveBeenCalled())
    await userEvent.click(screen.getByRole('button', { name: 'Regelmäßig planen …' }))

    const dialog = await screen.findByRole('dialog', { name: /Neu verarbeiten nach Zeitplan/ })
    const options = within(within(dialog).getByLabelText('Häufigkeit')).getAllByRole('option')
    expect(options.map(o => (o as HTMLOptionElement).value)).toEqual(['weekly', 'monthly'])
    await userEvent.selectOptions(within(dialog).getByLabelText('Häufigkeit'), 'monthly')
    await userEvent.click(within(dialog).getByRole('button', { name: 'Speichern' }))

    await waitFor(() =>
      expect(createUserTaskScheduleMock).toHaveBeenCalledWith(
        expect.objectContaining({
          task_key: 'activities.recompute',
          params: expect.objectContaining({ format: 'gpx' }),
          timing: expect.objectContaining({ kind: 'calendar', frequency: 'monthly' }),
        }),
      ),
    )
    expect(addToastMock).toHaveBeenCalledWith(
      expect.objectContaining({
        type: 'success',
        message: 'Du findest den Zeitplan in der Werkstatt unter „Geplante Aufgaben“.',
      }),
    )
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
  })

  it('describes a schedule without a time as started only by rules or by hand', async () => {
    fetchUserTasksMock.mockResolvedValue([
      {
        key: 'activities.recompute',
        schedule_kinds: ['once', 'calendar', 'manual'],
        min_interval_s: 7 * 86400,
        event_min_interval_s: 86400,
        event_keys: ['geodata.changed'],
        enabled: true,
      },
    ])
    renderPage()
    fireEvent.change(screen.getByLabelText('Dateiformat'), { target: { value: 'gpx' } })
    await waitFor(() => expect(fetchUserTasksMock).toHaveBeenCalled())
    await userEvent.click(screen.getByRole('button', { name: 'Regelmäßig planen …' }))

    const dialog = await screen.findByRole('dialog', { name: /Neu verarbeiten nach Zeitplan/ })
    expect(within(dialog).getByText(/läuft regelmäßig mit den Einstellungen/)).toBeInTheDocument()

    await userEvent.selectOptions(within(dialog).getByLabelText('Häufigkeit'), 'manual')

    expect(
      within(dialog).getByText(/hat keinen festen Zeitpunkt\. Sie startet nur, wenn eine Regel/),
    ).toBeInTheDocument()
    expect(within(dialog).queryByText(/läuft regelmäßig/)).not.toBeInTheDocument()
  })

  it('cannot plan without anything to recompute', async () => {
    renderPage()
    await userEvent.click(screen.getByRole('button', { name: 'Auswahl' }))
    expect(screen.getByRole('button', { name: 'Einmalig planen …' })).toBeDisabled()
    expect(screen.getByRole('button', { name: 'Regelmäßig planen …' })).toBeDisabled()
  })
})
