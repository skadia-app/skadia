import '@testing-library/jest-dom/vitest'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '@/api/client'
import type { ActiveJob } from '@/api/jobs'
import { JobRow, type JobViewer, jobCancelRoute } from './ActiveJobsIndicator'

const mocks = vi.hoisted(() => ({
  cancelTaskRun: vi.fn(),
  cancelUserTaskRun: vi.fn(),
  addToast: vi.fn(),
}))

vi.mock('@/api/tasks', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/tasks')>()),
  cancelTaskRun: mocks.cancelTaskRun,
  cancelUserTaskRun: mocks.cancelUserTaskRun,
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
    user_id: 'system',
    ...overrides,
  }
}

const admin: JobViewer = { userId: 'admin-1', isAdmin: true }
const owner: JobViewer = { userId: 'user-1', isAdmin: false }
const otherUser: JobViewer = { userId: 'user-2', isAdmin: false }

/** A running cancellable recompute of `user-1`. */
function ownJob(overrides: Partial<ActiveJob> = {}): ActiveJob {
  return job({
    id: 'run-7',
    job_type: 'activity_recompute_all',
    task_key: 'activities.recompute',
    user_id: 'user-1',
    ...overrides,
  })
}

describe('jobs popover cancel', () => {
  beforeEach(() => {
    mocks.cancelTaskRun.mockReset()
    mocks.cancelUserTaskRun.mockReset()
    mocks.addToast.mockReset()
  })

  it('offers cancel to admins for running cancellable jobs of any type', () => {
    expect(jobCancelRoute(job(), admin)).toBe('admin')
    expect(jobCancelRoute(job({ job_type: 'routing_graph_build' }), admin)).toBe('admin')
    expect(jobCancelRoute(job(), owner)).toBeNull()
    expect(jobCancelRoute(job({ cancellable: false }), admin)).toBeNull()
    expect(jobCancelRoute(job({ cancellable: undefined, job_type: 'osm_import' }), admin)).toBeNull()
    expect(jobCancelRoute(job({ status: 'completed' }), admin)).toBeNull()
  })

  it('offers cancel to the owner of every running cancellable job', () => {
    expect(jobCancelRoute(ownJob(), owner)).toBe('owner')
    // Converted jobs of the user, e.g. best efforts or a segment publish.
    expect(jobCancelRoute(ownJob({ job_type: 'recalc_best_efforts', task_key: undefined }), owner)).toBe('owner')
    expect(jobCancelRoute(ownJob({ job_type: 'segment_publish', task_key: undefined }), owner)).toBe('owner')
    expect(jobCancelRoute(ownJob({ cancellable: false }), owner)).toBeNull()
    expect(jobCancelRoute(ownJob({ status: 'failed' }), owner)).toBeNull()
  })

  it('never offers cancel for jobs of other users to non-admins', () => {
    expect(jobCancelRoute(ownJob(), otherUser)).toBeNull()
    expect(jobCancelRoute(ownJob({ user_id: undefined }), owner)).toBeNull()
    expect(jobCancelRoute(ownJob(), { userId: undefined, isAdmin: false })).toBeNull()
  })

  it('lets an admin cancel their own job as its owner and other jobs as admin', () => {
    expect(jobCancelRoute(ownJob({ user_id: 'admin-1' }), admin)).toBe('owner')
    expect(jobCancelRoute(ownJob(), admin)).toBe('admin')
  })

  it('renders no cancel button for non-admins on jobs they do not own', () => {
    render(<JobRow job={job()} viewer={owner} />)
    expect(screen.queryByRole('button', { name: 'Job abbrechen' })).not.toBeInTheDocument()
    render(<JobRow job={ownJob()} viewer={otherUser} />)
    expect(screen.queryByRole('button', { name: 'Job abbrechen' })).not.toBeInTheDocument()
  })

  it('cancels an own job through the user endpoint', async () => {
    mocks.cancelUserTaskRun.mockResolvedValueOnce({ status: 'cancel_requested' })
    render(<JobRow job={ownJob()} viewer={owner} />)
    await userEvent.click(screen.getByRole('button', { name: 'Job abbrechen' }))
    expect(mocks.cancelUserTaskRun).toHaveBeenCalledWith('run-7')
    expect(mocks.cancelTaskRun).not.toHaveBeenCalled()
    expect(await screen.findByText('Abbruch angefordert')).toBeInTheDocument()
    expect(mocks.addToast).toHaveBeenCalledWith(expect.objectContaining({ title: 'Abbruch angefordert' }))
  })

  it("cancels another user's job through the admin endpoint", async () => {
    mocks.cancelTaskRun.mockResolvedValueOnce(undefined)
    render(<JobRow job={ownJob()} viewer={admin} />)
    await userEvent.click(screen.getByRole('button', { name: 'Job abbrechen' }))
    expect(mocks.cancelTaskRun).toHaveBeenCalledWith('run-7')
    expect(mocks.cancelUserTaskRun).not.toHaveBeenCalled()
  })

  it('reports a refused owner cancel and offers it again', async () => {
    mocks.cancelUserTaskRun.mockRejectedValueOnce(new ApiError(404, '{"error":"not_found"}', { error: 'not_found' }))
    render(<JobRow job={ownJob()} viewer={owner} />)
    await userEvent.click(screen.getByRole('button', { name: 'Job abbrechen' }))
    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith(
        expect.objectContaining({
          type: 'error',
          title: 'Abbruch fehlgeschlagen',
          message: 'Der Zeitplan oder Lauf existiert nicht mehr.',
          duration: 0,
        }),
      ),
    )
    expect(screen.getByRole('button', { name: 'Job abbrechen' })).toBeEnabled()
  })

  it('cancels through the generic endpoint and reports a 409', async () => {
    mocks.cancelTaskRun.mockRejectedValueOnce(new ApiError(409, '{"error":"not_running"}', { error: 'not_running' }))
    render(<JobRow job={job()} viewer={admin} />)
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
    render(<JobRow job={job()} viewer={admin} />)
    await userEvent.click(screen.getByRole('button', { name: 'Job abbrechen' }))
    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith(expect.objectContaining({ title: 'Abbruch angefordert' })),
    )
  })

  it('keeps a cancel error until dismissed', async () => {
    mocks.cancelTaskRun.mockRejectedValueOnce(
      new ApiError(409, '{"error":"not_cancellable"}', { error: 'not_cancellable' }),
    )
    render(<JobRow job={job()} viewer={admin} />)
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
    render(<JobRow job={job()} viewer={admin} />)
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
    render(<JobRow job={job({ cancel_requested: true })} viewer={admin} />)
    expect(screen.getByText('Abbruch angefordert')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Job abbrechen' })).not.toBeInTheDocument()
  })
})
