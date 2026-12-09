import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import type { ReactNode } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '@/api/client'
import { RECOMPUTE_TASK_KEY, USER_TASK_SCHEDULES_QUERY_KEY } from '@/api/tasks'
import PlanRecomputeDialog from './PlanRecomputeDialog'

const mocks = vi.hoisted(() => ({
  createUserTaskSchedule: vi.fn(),
  addToast: vi.fn(),
}))

vi.mock('@/api/tasks', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/tasks')>()),
  createUserTaskSchedule: mocks.createUserTaskSchedule,
}))

vi.mock('@/lib/toast', () => ({
  useToast: () => ({ addToast: mocks.addToast }),
}))

const params = { sport_types: ['cycling'], scope: ['climbs', 'lifts'] }

function renderDialog() {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const invalidate = vi.spyOn(queryClient, 'invalidateQueries')
  const onClose = vi.fn()
  const onPlanned = vi.fn()
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
  )
  render(
    <PlanRecomputeDialog
      params={params}
      summary={<span>Umfang: Anstiege, Lifte</span>}
      timeZone="Europe/Berlin"
      onClose={onClose}
      onPlanned={onPlanned}
    />,
    { wrapper },
  )
  return { onClose, onPlanned, invalidate }
}

describe('PlanRecomputeDialog', () => {
  beforeEach(() => {
    // Wednesday 2026-12-09 10:00 UTC (11:00 in Berlin).
    vi.useFakeTimers({ toFake: ['Date'] })
    vi.setSystemTime(new Date('2026-12-09T10:00:00Z'))
    mocks.createUserTaskSchedule.mockReset()
    mocks.createUserTaskSchedule.mockImplementation(async req => ({ id: 'sched-1', ...req }))
    mocks.addToast.mockReset()
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  it('plans one recompute with the page filter at the chosen time', async () => {
    const { onClose, onPlanned, invalidate } = renderDialog()

    expect(screen.getByRole('dialog', { name: 'Neu verarbeiten einmalig planen' })).toBeInTheDocument()
    expect(screen.getByText('Umfang: Anstiege, Lifte')).toBeInTheDocument()
    expect(screen.getByText('Zeitzone: Europe/Berlin')).toBeInTheDocument()
    // Tomorrow at night is prefilled, and the date field has the focus.
    const date = screen.getByLabelText('Datum') as HTMLInputElement
    expect(date.value).toBe('2026-12-10')
    expect(date).toHaveFocus()
    expect((screen.getByLabelText('Uhrzeit') as HTMLInputElement).value).toBe('03:00')

    await userEvent.clear(screen.getByLabelText('Uhrzeit'))
    await userEvent.type(screen.getByLabelText('Uhrzeit'), '22:30')
    await userEvent.click(screen.getByRole('button', { name: 'Planen' }))

    await waitFor(() =>
      expect(mocks.createUserTaskSchedule).toHaveBeenCalledWith({
        task_key: RECOMPUTE_TASK_KEY,
        params,
        timing: { kind: 'once', run_at: '2026-12-10T21:30:00.000Z', timezone: 'Europe/Berlin' },
      }),
    )
    expect(mocks.addToast).toHaveBeenCalledWith(
      expect.objectContaining({
        type: 'success',
        title: 'Neuverarbeitung geplant',
        message: expect.stringContaining('Du findest sie in der Werkstatt unter „Geplante Aufgaben“.'),
      }),
    )
    expect(invalidate).toHaveBeenCalledWith({ queryKey: USER_TASK_SCHEDULES_QUERY_KEY })
    expect(onPlanned).toHaveBeenCalledWith(expect.objectContaining({ id: 'sched-1' }))
    expect(onClose).toHaveBeenCalled()
  })

  it('submits with the Enter key', async () => {
    renderDialog()
    await userEvent.type(screen.getByLabelText('Uhrzeit'), '{Enter}')
    await waitFor(() => expect(mocks.createUserTaskSchedule).toHaveBeenCalledTimes(1))
  })

  it('refuses a time in the past without asking the server', async () => {
    renderDialog()
    const date = screen.getByLabelText('Datum')
    await userEvent.clear(date)
    await userEvent.type(date, '2026-12-09')
    // 03:00 in Berlin today has passed.
    await userEvent.click(screen.getByRole('button', { name: 'Planen' }))
    expect(
      await screen.findByText('Der Zeitpunkt liegt in der Vergangenheit. Wähle einen späteren.'),
    ).toBeInTheDocument()
    expect(date).toHaveAttribute('aria-invalid', 'true')
    expect(mocks.createUserTaskSchedule).not.toHaveBeenCalled()
  })

  it('asks for a date when the field is empty', async () => {
    renderDialog()
    await userEvent.clear(screen.getByLabelText('Datum'))
    await userEvent.click(screen.getByRole('button', { name: 'Planen' }))
    expect(await screen.findByText('Bitte ein Datum angeben.')).toBeInTheDocument()
    expect(mocks.createUserTaskSchedule).not.toHaveBeenCalled()
  })

  it('explains why the server refuses a time too close to another run', async () => {
    mocks.createUserTaskSchedule.mockRejectedValue(
      new ApiError(422, '', {
        error: 'once_too_close',
        message: 'english',
        details: { min_gap_s: 42 * 3600, conflict: 'last_run' },
      }),
    )
    const { onClose } = renderDialog()
    await userEvent.click(screen.getByRole('button', { name: 'Planen' }))
    expect(
      await screen.findByText(
        'Dieser Zeitpunkt liegt zu nah an einem anderen Lauf dieser Aufgabe. Halte mindestens 42 Stunden Abstand.',
      ),
    ).toBeInTheDocument()
    expect(onClose).not.toHaveBeenCalled()
    expect(mocks.addToast).not.toHaveBeenCalled()
  })

  it('falls back to the general text for other server errors', async () => {
    mocks.createUserTaskSchedule.mockRejectedValue(
      new ApiError(503, '', { error: 'engine_unavailable', message: 'english' }),
    )
    renderDialog()
    await userEvent.click(screen.getByRole('button', { name: 'Planen' }))
    expect(
      await screen.findByText(
        'Auf diesem Server laufen gerade keine Hintergrund-Jobs. Bitte versuche es später erneut.',
      ),
    ).toBeInTheDocument()
  })

  it('closes with Escape', async () => {
    const { onClose } = renderDialog()
    await userEvent.keyboard('{Escape}')
    expect(onClose).toHaveBeenCalled()
  })
})
