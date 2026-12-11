import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, fireEvent, render, screen } from '@testing-library/react'
import { I18nextProvider } from 'react-i18next'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { ApiError } from '@/api/client'
import type { ValueJob } from '@/api/valueCheck'
import { i18n } from '@/i18n/i18n'

const mocks = vi.hoisted(() => ({
  apiClient: vi.fn(),
  addToast: vi.fn(),
}))

vi.mock('@/api/client', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/client')>()),
  apiClient: mocks.apiClient,
}))

vi.mock('@/lib/toast', () => ({
  useToast: () => ({ addToast: mocks.addToast, removeToast: vi.fn(), clearGroup: vi.fn() }),
}))

import { ValuePlausibilitySettingsSection } from './ValuePlausibilitySettingsSection'

// ── Synthetic server ────────────────────────────────────────────────────────

interface Server {
  settings: Record<string, unknown>
  bulk: () => Promise<unknown>
  jobs: ValueJob[]
  activeJobs: Array<{ id: string; job_type: string; status: string }>
  jobCalls: number
}

let server: Server

function bulkJob(overrides: Partial<ValueJob> = {}): ValueJob {
  return {
    id: 'job-revert',
    job_type: 'value_bulk',
    status: 'running',
    progress_current: 0,
    progress_total: 3,
    error: null,
    ...overrides,
  }
}

function routeApi(path: string, opts?: { method?: string; body?: Record<string, unknown> }) {
  const method = opts?.method ?? 'GET'
  if (path === '/settings/enrichment' && method === 'GET') return Promise.resolve(server.settings)
  if (path === '/settings/enrichment' && method === 'PUT') {
    server.settings = { ...server.settings, ...opts?.body }
    return Promise.resolve(server.settings)
  }
  if (path === '/activities/value-decisions/bulk' && method === 'POST') return server.bulk()
  if (path === '/jobs/active') return Promise.resolve({ jobs: server.activeJobs })
  if (path.startsWith('/value-jobs/')) {
    const answer = server.jobs[Math.min(server.jobCalls++, server.jobs.length - 1)]
    return Promise.resolve(answer)
  }
  return Promise.reject(new Error(`unexpected ${method} ${path}`))
}

function newClient() {
  return new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
}

function renderSection(qc = newClient()) {
  render(
    <I18nextProvider i18n={i18n}>
      <QueryClientProvider client={qc}>
        <ValuePlausibilitySettingsSection />
      </QueryClientProvider>
    </I18nextProvider>,
  )
  return qc
}

async function advance(ms: number) {
  await act(async () => {
    await vi.advanceTimersByTimeAsync(ms)
  })
  for (let i = 0; i < 3; i++) {
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1)
    })
  }
}

function bulkCalls() {
  return mocks.apiClient.mock.calls.filter(([path]) => path === '/activities/value-decisions/bulk')
}

async function confirmRevert() {
  fireEvent.click(screen.getByRole('button', { name: 'Undo automatic corrections' }))
  const dialog = screen.getByRole('dialog')
  expect(dialog).toHaveTextContent('Your own decisions and device rules are kept.')
  const buttons = dialog.querySelectorAll('button')
  fireEvent.click(buttons[buttons.length - 1])
  await advance(0)
}

beforeEach(async () => {
  await i18n.changeLanguage('en')
  vi.useFakeTimers()
  vi.clearAllMocks()
  server = {
    settings: { enable_value_auto_correction: true, route_duplicate_hausdorff_m: 100 },
    bulk: () => Promise.resolve({ job_id: 'job-revert', activities: 3 }),
    jobs: [bulkJob()],
    activeJobs: [],
    jobCalls: 0,
  }
  mocks.apiClient.mockImplementation(routeApi)
})

afterEach(() => {
  vi.useRealTimers()
})

describe('ValuePlausibilitySettingsSection', () => {
  it('shows the switch with its help text and PUTs only its own field', async () => {
    renderSection()
    await advance(0)
    const toggle = screen.getByRole('switch', { name: 'Correct impossible values automatically' })
    expect(toggle).toHaveAttribute('aria-checked', 'true')
    expect(screen.getByText(/If this is off, only hints appear/)).toBeInTheDocument()

    fireEvent.click(toggle)
    await advance(0)

    const puts = mocks.apiClient.mock.calls.filter(([, opts]) => opts?.method === 'PUT')
    expect(puts).toEqual([['/settings/enrichment', { method: 'PUT', body: { enable_value_auto_correction: false } }]])
    expect(screen.getByRole('switch', { name: 'Correct impossible values automatically' })).toHaveAttribute(
      'aria-checked',
      'false',
    )
  })

  it('keeps the switch disabled when the settings failed to load', async () => {
    mocks.apiClient.mockImplementation((path: string, opts?: { method?: string }) =>
      path === '/settings/enrichment' && (opts?.method ?? 'GET') === 'GET'
        ? Promise.reject(new ApiError(500, 'boom'))
        : routeApi(path, opts as never),
    )
    renderSection()
    await advance(0)
    const toggle = screen.getByRole('switch', { name: 'Correct impossible values automatically' })
    expect(toggle).toBeDisabled()
    fireEvent.click(toggle)
    await advance(0)
    expect(mocks.apiClient.mock.calls.filter(([, o]) => o?.method === 'PUT')).toEqual([])
  })

  it('reverts after confirmation, follows the job and reports the reset values', async () => {
    server.jobs = [
      bulkJob(),
      bulkJob({
        status: 'completed',
        progress_current: 3,
        value_bulk: { action: 'revert_auto', processed: 3, changed: 3, queued: 1, skipped: 0, errors: 0 },
      }),
    ]
    const qc = renderSection()
    const invalidate = vi.spyOn(qc, 'invalidateQueries')
    await advance(0)

    await confirmRevert()
    expect(bulkCalls()).toEqual([
      ['/activities/value-decisions/bulk', { method: 'POST', body: { action: 'revert_auto' } }],
    ])
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Undoing corrections …' })).toBeDisabled()
    expect(server.jobCalls).toBe(1)
    expect(mocks.addToast).not.toHaveBeenCalled()

    await advance(2_000)
    expect(server.jobCalls).toBe(2)
    expect(mocks.addToast).toHaveBeenCalledWith({
      type: 'success',
      title: '4 values reset',
      message: 'The hints stay open; you can apply or ignore the suggestions later.',
      duration: 8000,
    })
    for (const key of ['activities', 'activities-infinite', 'analytics', 'gear']) {
      expect(invalidate).toHaveBeenCalledWith({ queryKey: [key] })
    }
    expect(screen.getByRole('button', { name: 'Undo automatic corrections' })).toBeEnabled()

    // The terminal job is not polled again.
    await advance(10_000)
    expect(server.jobCalls).toBe(2)
  })

  it('uses the singular for one reset value', async () => {
    server.jobs = [
      bulkJob({
        status: 'completed',
        value_bulk: { action: 'revert_auto', processed: 1, changed: 1, queued: 0, skipped: 0, errors: 0 },
      }),
    ]
    renderSection()
    await advance(0)
    await confirmRevert()
    expect(mocks.addToast).toHaveBeenCalledWith({
      type: 'success',
      title: '1 value reset',
      message: 'The hint stays open; you can apply or ignore the suggestion later.',
      duration: 8000,
    })
  })

  it('reports nothing to undo when no job starts', async () => {
    server.bulk = () => Promise.resolve({ job_id: '', activities: 0 })
    renderSection()
    await advance(0)
    await confirmRevert()
    expect(mocks.addToast).toHaveBeenCalledWith({ type: 'info', title: 'There are no automatic corrections.' })
    expect(server.jobCalls).toBe(0)
  })

  it('reports nothing to undo when the job changed nothing', async () => {
    server.jobs = [
      bulkJob({
        status: 'completed',
        value_bulk: { action: 'revert_auto', processed: 2, changed: 0, queued: 0, skipped: 2, errors: 0 },
      }),
    ]
    renderSection()
    await advance(0)
    await confirmRevert()
    expect(mocks.addToast).toHaveBeenCalledWith({ type: 'info', title: 'There are no automatic corrections.' })
  })

  it('reports item errors separately', async () => {
    server.jobs = [
      bulkJob({
        status: 'completed',
        value_bulk: { action: 'revert_auto', processed: 3, changed: 2, queued: 0, skipped: 0, errors: 1 },
      }),
    ]
    renderSection()
    await advance(0)
    await confirmRevert()
    expect(mocks.addToast).toHaveBeenCalledWith({
      type: 'success',
      title: '2 values reset',
      message: 'The hints stay open; you can apply or ignore the suggestions later.',
      duration: 8000,
    })
    expect(mocks.addToast).toHaveBeenCalledWith({
      type: 'warning',
      title: '1 value could not be reset.',
      duration: 0,
    })
  })

  it('a revert that ends failed shows the error and still refreshes what it changed', async () => {
    server.jobs = [bulkJob({ status: 'failed', error: 'boom' })]
    const qc = renderSection()
    const spy = vi.spyOn(qc, 'invalidateQueries')
    await advance(0)
    await confirmRevert()
    expect(mocks.addToast).toHaveBeenCalledWith(expect.objectContaining({ type: 'error', duration: 0 }))
    const keys = spy.mock.calls.map(c => (c[0] as { queryKey: string[] }).queryKey[0])
    expect(keys).toEqual(expect.arrayContaining(['activities', 'activity-value-check-status']))
  })

  it('a rate-limited revert says to wait instead of reporting a failure', async () => {
    server.bulk = () => Promise.reject(new ApiError(429, 'limited', { code: 'rate_limited' }))
    renderSection()
    await advance(0)
    await confirmRevert()
    expect(mocks.addToast).toHaveBeenCalledWith({
      type: 'warning',
      title: 'Too many requests in a short time. Please wait a moment and try again.',
    })
    expect(mocks.addToast).not.toHaveBeenCalledWith(expect.objectContaining({ type: 'error' }))
  })

  it('reports a running bulk job on 409', async () => {
    server.bulk = () => Promise.reject(new ApiError(409, 'conflict', { code: 'already_running', job_id: 'job-other' }))
    renderSection()
    await advance(0)
    await confirmRevert()
    expect(mocks.addToast).toHaveBeenCalledWith({ type: 'info', title: 'A job of this kind is already running.' })
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(server.jobCalls).toBe(0)
  })

  it('does not call the API when the confirmation is cancelled', async () => {
    renderSection()
    await advance(0)
    fireEvent.click(screen.getByRole('button', { name: 'Undo automatic corrections' }))
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    await advance(0)
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(bulkCalls()).toHaveLength(0)
  })

  it('re-attaches to a running revert after mount and reports its count', async () => {
    server.activeJobs = [{ id: 'job-revert', job_type: 'value_bulk', status: 'running' }]
    server.jobs = [
      bulkJob({ action: 'revert_auto' }),
      bulkJob({ action: 'revert_auto' }),
      bulkJob({
        action: 'revert_auto',
        status: 'completed',
        value_bulk: { action: 'revert_auto', processed: 3, changed: 2, queued: 1, skipped: 0, errors: 0 },
      }),
    ]
    renderSection()
    await advance(0)
    await advance(0)
    expect(screen.getByRole('button', { name: 'Undoing corrections …' })).toBeDisabled()
    expect(mocks.addToast).not.toHaveBeenCalled()
    await advance(2_000)
    expect(mocks.addToast).toHaveBeenCalledWith({
      type: 'success',
      title: '3 values reset',
      message: 'The hints stay open; you can apply or ignore the suggestions later.',
      duration: 8000,
    })
    expect(screen.getByRole('button', { name: 'Undo automatic corrections' })).toBeEnabled()
  })

  it('does not re-attach to another running bulk action', async () => {
    server.activeJobs = [{ id: 'job-ack', job_type: 'value_bulk', status: 'running' }]
    server.jobs = [bulkJob({ id: 'job-ack', action: 'acknowledge' })]
    renderSection()
    await advance(0)
    await advance(0)
    expect(server.jobCalls).toBe(1)
    expect(screen.getByRole('button', { name: 'Undo automatic corrections' })).toBeEnabled()
    await advance(10_000)
    expect(server.jobCalls).toBe(1)
  })
})
