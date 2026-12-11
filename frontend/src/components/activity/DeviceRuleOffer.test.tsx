import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, cleanup, fireEvent, render, screen, within } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { ApiError } from '@/api/client'
import type { DeviceValueRule, ValueJob, ValueMetricName, ValuePolicy } from '@/api/valueCheck'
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

import { DeviceRuleOffer } from './DeviceRuleOffer'

// ── Synthetic server ────────────────────────────────────────────────────────

const DEVICE_ID = 'dev-offer-1'
const BASE = `/hardware/${DEVICE_ID}`

interface Server {
  /** Answer of the dry-run start: a job id or a problem. */
  dryRun: string | ApiError
  jobs: Record<string, ValueJob[]>
  jobCalls: Record<string, number>
}

let server: Server

function job(id: string, overrides: Partial<ValueJob> = {}): ValueJob {
  return {
    id,
    job_type: 'value_check',
    status: 'running',
    progress_current: 0,
    progress_total: 4,
    error: null,
    ...overrides,
  }
}

function routeApi(path: string, opts?: { method?: string; body?: Record<string, unknown> }) {
  const method = opts?.method ?? 'GET'
  if (path === `${BASE}/value-rules` && method === 'GET') return Promise.resolve({ rules: [] as DeviceValueRule[] })
  if (path === `${BASE}/value-rules/distance` && method === 'PUT') {
    return Promise.resolve({
      metric: 'distance',
      policy: opts?.body?.policy,
      firmware: null,
      created_at: '2026-01-01T00:00:00Z',
      updated_at: '2026-01-01T00:00:00Z',
    })
  }
  if (path === `${BASE}/value-rules/apply` && method === 'POST') {
    if (server.dryRun instanceof ApiError) return Promise.reject(server.dryRun)
    return Promise.resolve({ job_id: server.dryRun, activities: 4 })
  }
  const cancel = path.match(/^\/value-jobs\/([^/]+)\/cancel$/)
  if (cancel && method === 'POST') return Promise.resolve(job(cancel[1], { status: 'cancelled' }))
  if (path.startsWith('/value-jobs/')) {
    const id = path.slice('/value-jobs/'.length)
    const answers = server.jobs[id] ?? []
    const n = server.jobCalls[id] ?? 0
    server.jobCalls[id] = n + 1
    return Promise.resolve(answers[Math.min(n, answers.length - 1)])
  }
  return Promise.reject(new Error(`unexpected ${method} ${path}`))
}

function postCalls() {
  return mocks.apiClient.mock.calls.filter(([, opts]) => opts?.method === 'POST').map(([path]) => path)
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

function renderOffer(onDismiss = vi.fn(), metric: ValueMetricName = 'distance', policy: ValuePolicy = 'strict') {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  render(
    <QueryClientProvider client={qc}>
      <DeviceRuleOffer deviceId={DEVICE_ID} metric={metric} policy={policy} onDismiss={onDismiss} />
    </QueryClientProvider>,
  )
  return onDismiss
}

async function accept() {
  await advance(0)
  fireEvent.click(screen.getByRole('button', { name: 'Create rule' }))
  await advance(0)
}

beforeEach(async () => {
  await i18n.changeLanguage('en')
  vi.useFakeTimers()
  vi.clearAllMocks()
  server = { dryRun: 'dry-1', jobs: { 'dry-1': [job('dry-1')] }, jobCalls: {} }
  mocks.apiClient.mockImplementation(routeApi)
})

afterEach(() => {
  vi.useRealTimers()
})

describe('DeviceRuleOffer', () => {
  it('the strict offer names the second source for elevation and moving time', async () => {
    const cases: [ValueMetricName, string][] = [
      ['distance', 'Apply this correction to all future activities from this device?'],
      [
        'elevation',
        'Apply this correction to all future activities from this device when a second source backs it (a distance counter that stood still or another device that recorded the same activity)?',
      ],
      [
        'moving_time',
        'Apply this correction to all future activities from this device when a distance counter that stood still backs it or the moving time is longer than the whole recording?',
      ],
    ]
    for (const [metric, text] of cases) {
      renderOffer(vi.fn(), metric)
      await advance(0)
      expect(screen.getByText(text)).toBeInTheDocument()
      cleanup()
    }
  })

  it('a busy slot reports next to the offer; the dialog stays closed when the other job ends', async () => {
    server.dryRun = new ApiError(409, '', { code: 'already_running', job_id: 'other-1' })
    server.jobs['other-1'] = [job('other-1'), job('other-1', { status: 'completed' })]
    renderOffer()
    await accept()
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(screen.getByRole('status')).toHaveTextContent('A check is already running.')

    // The other job ends: the run goes back to idle, which is a dialog phase.
    await advance(2_000)
    await advance(2_000)
    expect(server.jobCalls['other-1']).toBeGreaterThanOrEqual(2)
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })

  it('cancelling during the dry run cancels the job before closing', async () => {
    const onDismiss = renderOffer()
    await accept()
    const dialog = screen.getByRole('dialog')
    expect(dialog).toHaveTextContent('Checking activities …')

    fireEvent.click(within(dialog).getByRole('button', { name: 'Cancel' }))
    await advance(0)
    expect(postCalls()).toEqual([`${BASE}/value-rules/apply`, '/value-jobs/dry-1/cancel'])
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(onDismiss).toHaveBeenCalled()
    expect(mocks.addToast).not.toHaveBeenCalledWith(expect.objectContaining({ type: 'error' }))
  })

  it('closing the finished preview cancels nothing', async () => {
    server.jobs['dry-1'] = [
      job('dry-1', {
        status: 'completed',
        value_check: {
          dry_run: true,
          processed: 4,
          changed: 0,
          errors: 0,
          activities: { device_rule: 0, auto: 0, hints: 0, new_hints: 0, removals: 0 },
        },
      }),
    ]
    renderOffer()
    await accept()
    const dialog = screen.getByRole('dialog')
    expect(dialog).toHaveTextContent('Nothing changes for the existing activities.')
    fireEvent.click(within(dialog).getByRole('button', { name: 'Close' }))
    await advance(0)
    expect(postCalls()).toEqual([`${BASE}/value-rules/apply`])
  })

  it('confirming moves the focus to the status line, as the dialog trigger is gone', async () => {
    const counts = { device_rule: 3, auto: 0, hints: 0, new_hints: 0, removals: 0 }
    server.jobs['dry-1'] = [
      job('dry-1', {
        status: 'completed',
        value_check: { dry_run: true, processed: 4, changed: 3, errors: 0, activities: counts },
      }),
    ]
    server.jobs['run-1'] = [job('run-1', { dry_run: false })]
    mocks.apiClient.mockImplementation((path: string, opts?: { method?: string; body?: Record<string, unknown> }) =>
      path === `${BASE}/value-rules/apply` && opts?.body?.dry_run === false
        ? Promise.resolve({ job_id: 'run-1', activities: 4 })
        : routeApi(path, opts),
    )
    renderOffer()
    await accept()
    const dialog = screen.getByRole('dialog')
    fireEvent.click(within(dialog).getByRole('button', { name: 'Apply' }))
    await advance(0)
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    const status = screen.getByRole('status')
    expect(status).toHaveTextContent('Applying the rule …')
    expect(document.activeElement).not.toBe(document.body)
    expect(document.activeElement?.contains(status)).toBe(true)
  })
})
