import '@testing-library/jest-dom/vitest'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '@/api/client'
import type { ActiveJob } from '@/api/jobs'
import { JobRow, canCancelJob } from './ActiveJobsIndicator'

const mocks = vi.hoisted(() => ({
  cancelTaskRun: vi.fn(),
  addToast: vi.fn(),
}))

vi.mock('@/api/tasks', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/tasks')>()),
  cancelTaskRun: mocks.cancelTaskRun,
}))

vi.mock('@/lib/toast', () => ({
  useToast: () => ({ addToast: mocks.addToast }),
}))

function job(overrides: Partial<ActiveJob> = {}): ActiveJob {
  return {
    id: 'job-1',
    job_type: 'geodata.osm_update',
    status: 'running',
    progress_current: 0,
    progress_total: 0,
    started_at: '2026-12-08T10:00:00Z',
    cancellable: true,
    task_key: 'geodata.osm_update',
    ...overrides,
  }
}

describe('jobs popover cancel', () => {
  beforeEach(() => {
    mocks.cancelTaskRun.mockReset()
    mocks.addToast.mockReset()
  })

  it('offers cancel to admins for running cancellable jobs of any type', () => {
    expect(canCancelJob(job(), true)).toBe(true)
    expect(canCancelJob(job({ job_type: 'routing_graph_build' }), true)).toBe(true)
    expect(canCancelJob(job(), false)).toBe(false)
    expect(canCancelJob(job({ cancellable: false }), true)).toBe(false)
    expect(canCancelJob(job({ cancellable: undefined, job_type: 'osm_import' }), true)).toBe(false)
    expect(canCancelJob(job({ status: 'completed' }), true)).toBe(false)
  })

  it('renders no cancel button for non-admins', () => {
    render(<JobRow job={job()} isAdmin={false} />)
    expect(screen.queryByRole('button', { name: 'Job abbrechen' })).not.toBeInTheDocument()
  })

  it('cancels through the generic endpoint and reports a 409', async () => {
    mocks.cancelTaskRun.mockRejectedValueOnce(new ApiError(409, '{"error":"not_running"}', { error: 'not_running' }))
    render(<JobRow job={job()} isAdmin />)
    expect(screen.getByText('Kartendaten aktualisieren')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Job abbrechen' }))
    expect(mocks.cancelTaskRun).toHaveBeenCalledWith('job-1')
    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith(
        expect.objectContaining({ type: 'info', title: 'Der Lauf ist bereits beendet.' }),
      ),
    )
  })

  it('confirms a cancel request', async () => {
    mocks.cancelTaskRun.mockResolvedValueOnce(undefined)
    render(<JobRow job={job()} isAdmin />)
    await userEvent.click(screen.getByRole('button', { name: 'Job abbrechen' }))
    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith(expect.objectContaining({ title: 'Abbruch angefordert' })),
    )
  })

  it('keeps a cancel error until dismissed', async () => {
    mocks.cancelTaskRun.mockRejectedValueOnce(
      new ApiError(409, '{"error":"not_cancellable"}', { error: 'not_cancellable' }),
    )
    render(<JobRow job={job()} isAdmin />)
    await userEvent.click(screen.getByRole('button', { name: 'Job abbrechen' }))
    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith(
        expect.objectContaining({ type: 'error', title: 'Dieser Lauf kann nicht abgebrochen werden.', duration: 0 }),
      ),
    )
    // The admin may try again after a failure.
    expect(screen.getByRole('button', { name: 'Job abbrechen' })).toBeEnabled()
  })

  it('sends one request and then shows the requested cancel', async () => {
    let resolve: () => void = () => {}
    mocks.cancelTaskRun.mockImplementationOnce(() => new Promise<void>(r => (resolve = r)))
    render(<JobRow job={job()} isAdmin />)
    const button = screen.getByRole('button', { name: 'Job abbrechen' })
    await userEvent.click(button)
    expect(button).toBeDisabled()
    await userEvent.click(button)
    expect(mocks.cancelTaskRun).toHaveBeenCalledTimes(1)
    resolve()
    expect(await screen.findByText('Abbruch angefordert')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Job abbrechen' })).not.toBeInTheDocument()
  })

  it('shows a cancel the server already knows about', () => {
    render(<JobRow job={job({ cancel_requested: true })} isAdmin />)
    expect(screen.getByText('Abbruch angefordert')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Job abbrechen' })).not.toBeInTheDocument()
  })
})
