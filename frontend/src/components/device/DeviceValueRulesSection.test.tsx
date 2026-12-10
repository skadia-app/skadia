import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, fireEvent, render, screen, within } from '@testing-library/react'
import type { ReactNode } from 'react'
import { I18nextProvider } from 'react-i18next'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { ApiError } from '@/api/client'
import type { Device } from '@/api/hardware'
import type { DeviceValueRule, ValueJob, ValueMetricCounts } from '@/api/valueCheck'
import { i18n } from '@/i18n/i18n'
import { ModalProvider } from '@/lib/modal'
import DeviceDetailPage from '@/pages/DeviceDetailPage'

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

import { DeviceValueRulesSection } from './DeviceValueRulesSection'

// ── Synthetic server ────────────────────────────────────────────────────────

const DEVICE_ID = 'dev-test-1'
const BASE = `/hardware/${DEVICE_ID}`

interface Server {
  device: Device
  rules: DeviceValueRule[]
  /** Answer of the apply route per dry_run flag. */
  applyJob: { dry: string; real: string }
  jobs: Record<string, ValueJob[]>
  jobCalls: Record<string, number>
}

let server: Server

function rule(metric: DeviceValueRule['metric'], policy: DeviceValueRule['policy']): DeviceValueRule {
  return { metric, policy, firmware: null, created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z' }
}

function checkJob(id: string, overrides: Partial<ValueJob> = {}): ValueJob {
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

function doneCheckJob(id: string, activities: ValueMetricCounts, dryRun: boolean, changed: number): ValueJob {
  return checkJob(id, {
    status: 'completed',
    progress_current: 4,
    value_check: { dry_run: dryRun, processed: 4, changed, errors: 0, activities },
  })
}

function routeApi(path: string, opts?: { method?: string; body?: Record<string, unknown> }) {
  const method = opts?.method ?? 'GET'
  if (path === BASE && method === 'GET') return Promise.resolve(server.device)
  if (path.startsWith(`${BASE}/activities`)) return Promise.resolve([])
  if (path === `${BASE}/value-rules` && method === 'GET') return Promise.resolve({ rules: server.rules })
  if (path === `${BASE}/value-rules/apply` && method === 'POST') {
    const jobId = opts?.body?.dry_run ? server.applyJob.dry : server.applyJob.real
    return Promise.resolve({ job_id: jobId, activities: jobId ? 4 : 0 })
  }
  const ruleMatch = path.match(/^\/hardware\/[^/]+\/value-rules\/(distance|elevation|moving_time)$/)
  if (ruleMatch && method === 'PUT') {
    const metric = ruleMatch[1] as DeviceValueRule['metric']
    const next = rule(metric, opts?.body?.policy as DeviceValueRule['policy'])
    server.rules = [...server.rules.filter(r => r.metric !== metric), next]
    return Promise.resolve(next)
  }
  if (ruleMatch && method === 'DELETE') {
    server.rules = server.rules.filter(r => r.metric !== ruleMatch[1])
    return Promise.resolve(null)
  }
  const cancel = path.match(/^\/value-jobs\/([^/]+)\/cancel$/)
  if (cancel && method === 'POST') return Promise.resolve(checkJob(cancel[1], { status: 'cancelled' }))
  if (path.startsWith('/value-jobs/')) {
    const id = path.slice('/value-jobs/'.length)
    const answers = server.jobs[id] ?? []
    const n = server.jobCalls[id] ?? 0
    server.jobCalls[id] = n + 1
    return Promise.resolve(answers[Math.min(n, answers.length - 1)])
  }
  return Promise.reject(new Error(`unexpected ${method} ${path}`))
}

function device(type: Device['type']): Device {
  return {
    id: DEVICE_ID,
    user_id: 'user-test-1',
    type,
    product_name: 'Test Unit',
    first_seen_at: '2026-01-01T00:00:00Z',
    last_seen_at: '2026-02-01T00:00:00Z',
    activity_count: 4,
    created_at: '2026-01-01T00:00:00Z',
  }
}

function newClient() {
  return new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
}

function wrap(children: ReactNode, qc: QueryClient) {
  return (
    <I18nextProvider i18n={i18n}>
      <QueryClientProvider client={qc}>{children}</QueryClientProvider>
    </I18nextProvider>
  )
}

function renderSection(qc = newClient()) {
  render(wrap(<DeviceValueRulesSection deviceId={DEVICE_ID} />, qc))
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

function writeCalls() {
  return mocks.apiClient.mock.calls
    .filter(([, opts]) => opts?.method === 'PUT' || opts?.method === 'DELETE' || opts?.method === 'POST')
    .map(([path, opts]) => [opts?.method, path, opts?.body])
}

/** Picks a policy and saves it (picking alone only stages it). */
function choose(label: string, value: string) {
  const select = screen.getByLabelText(label)
  fireEvent.change(select, { target: { value } })
  fireEvent.click(within(select.parentElement as HTMLElement).getByRole('button', { name: 'Save' }))
}

const PREVIEW_COUNTS: ValueMetricCounts = { device_rule: 3, auto: 0, hints: 1, new_hints: 0, removals: 2 }

beforeEach(async () => {
  await i18n.changeLanguage('en')
  vi.useFakeTimers()
  vi.clearAllMocks()
  server = {
    device: device('recorder'),
    rules: [rule('elevation', 'trust')],
    applyJob: { dry: 'job-dry', real: 'job-real' },
    jobs: {
      'job-dry': [checkJob('job-dry'), doneCheckJob('job-dry', PREVIEW_COUNTS, true, 5)],
      'job-real': [doneCheckJob('job-real', PREVIEW_COUNTS, false, 5)],
    },
    jobCalls: {},
  }
  mocks.apiClient.mockImplementation(routeApi)
})

afterEach(() => {
  vi.useRealTimers()
})

describe('DeviceValueRulesSection', () => {
  it('shows one select per metric with the stored policy and its help text', async () => {
    renderSection()
    await advance(0)
    expect(screen.getByLabelText('Distance')).toHaveValue('none')
    expect(screen.getByLabelText('Elevation')).toHaveValue('trust')
    expect(screen.getByLabelText('Moving time')).toHaveValue('none')
    expect(
      screen.getByText('Corrects nothing automatically and only shows a hint for impossible values.'),
    ).toBeVisible()
    expect(screen.getAllByText('Follows the general setting for automatic correction.')).toHaveLength(2)
    // Firmware is never stored yet, so no firmware line.
    expect(screen.queryByText(/Firmware/)).not.toBeInTheDocument()
  })

  it('shows the firmware line only when the rule carries one', async () => {
    server.rules = [{ ...rule('distance', 'strict'), firmware: '9.99' }]
    renderSection()
    await advance(0)
    expect(screen.getByText('9.99')).toBeInTheDocument()
  })

  it('PUTs a new policy and only offers the apply; the dialog runs the dry run and applies on confirm', async () => {
    renderSection()
    await advance(0)

    choose('Distance', 'strict')
    await advance(0)

    // The change itself starts no job: a keyboard user may be stepping through the options.
    expect(writeCalls()).toEqual([['PUT', `${BASE}/value-rules/distance`, { policy: 'strict' }]])
    expect(mocks.addToast).toHaveBeenCalledWith({ type: 'success', title: 'Device rule saved' })
    expect(screen.getByRole('status')).toHaveTextContent("The device's existing activities change only when")
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: 'Apply to existing activities …' }))
    await advance(0)
    expect(writeCalls().at(-1)).toEqual(['POST', `${BASE}/value-rules/apply`, { dry_run: true }])
    const dialog = screen.getByRole('dialog')
    expect(dialog).toHaveTextContent('Apply rule to existing activities')
    expect(dialog).toHaveTextContent('Checking activities …')
    // Selects stay locked while the check runs.
    expect(screen.getByLabelText('Elevation')).toBeDisabled()

    await advance(2_000)
    const lines = Array.from(screen.getByRole('dialog').querySelectorAll('li')).map(li => li.textContent)
    expect(lines).toEqual([
      'Distance, elevation or moving time changes for 5 activities in total',
      '3 of them by device rule',
      '2 activities are reset to the imported value',
      'Afterwards 1 activity shows a hint',
    ])
    expect(screen.getByLabelText('Distance')).toHaveValue('strict')

    fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Apply' }))
    await advance(0)
    expect(writeCalls().at(-1)).toEqual(['POST', `${BASE}/value-rules/apply`, { dry_run: false }])
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    await advance(0)
    expect(screen.getByRole('status')).toHaveTextContent('The rule has been applied.')
  })

  it('DELETEs the rule on "No rule" and offers the apply as well', async () => {
    server.jobs['job-dry'] = [
      doneCheckJob('job-dry', { device_rule: 0, auto: 1, hints: 0, new_hints: 0, removals: 2 }, true, 3),
    ]
    renderSection()
    await advance(0)

    choose('Elevation', 'none')
    await advance(0)

    expect(writeCalls()).toEqual([['DELETE', `${BASE}/value-rules/elevation`, undefined]])
    expect(mocks.addToast).toHaveBeenCalledWith({ type: 'success', title: 'Device rule removed' })
    // Removing re-checks the activities the rule had corrected at once: no "changes only when you apply".
    const note = screen.getByRole('status')
    expect(note).toHaveTextContent(
      'Rule removed. Activities whose values this rule had corrected are being checked again',
    )
    expect(note).not.toHaveTextContent('only when')
    expect(screen.queryByRole('button', { name: 'No, thanks' })).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Apply to existing activities …' })).not.toHaveClass('bg-accent-DEFAULT')
    fireEvent.click(screen.getByRole('button', { name: 'Apply to existing activities …' }))
    await advance(0)
    const lines = Array.from(screen.getByRole('dialog').querySelectorAll('li')).map(li => li.textContent)
    expect(lines).toEqual([
      'Distance, elevation or moving time changes for 3 activities in total',
      '1 of them corrected automatically',
      '2 activities are reset to the imported value',
    ])
    expect(screen.getByLabelText('Elevation')).toHaveValue('none')
  })

  it('closes the note of a removed rule', async () => {
    renderSection()
    await advance(0)
    choose('Elevation', 'none')
    await advance(0)
    fireEvent.click(screen.getByRole('button', { name: 'Close' }))
    expect(screen.queryByRole('status')).not.toBeInTheDocument()
  })

  it('dismisses the offer, and cancelling the dialog applies nothing', async () => {
    renderSection()
    await advance(0)
    choose('Moving time', 'trust')
    await advance(0)
    fireEvent.click(screen.getByRole('button', { name: 'No, thanks' }))
    await advance(0)
    expect(screen.queryByRole('status')).not.toBeInTheDocument()

    choose('Distance', 'trust')
    await advance(0)
    fireEvent.click(screen.getByRole('button', { name: 'Apply to existing activities …' }))
    await advance(2_000)
    fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Cancel' }))
    await advance(0)
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(screen.queryByRole('status')).not.toBeInTheDocument()
    expect(writeCalls().filter(c => c[1] === `${BASE}/value-rules/apply`)).toEqual([
      ['POST', `${BASE}/value-rules/apply`, { dry_run: true }],
    ])
  })

  it('offers the apply when only the total changes, and not for the hint state alone', async () => {
    const none = { device_rule: 0, auto: 0, hints: 0, new_hints: 0, removals: 0 }
    server.jobs['job-dry'] = [doneCheckJob('job-dry', none, true, 2)]
    renderSection()
    await advance(0)
    choose('Distance', 'strict')
    await advance(0)
    fireEvent.click(screen.getByRole('button', { name: 'Apply to existing activities …' }))
    await advance(0)
    let dialog = screen.getByRole('dialog')
    expect(Array.from(dialog.querySelectorAll('li')).map(li => li.textContent)).toEqual([
      'Distance, elevation or moving time changes for 2 activities in total',
    ])
    expect(within(dialog).getByRole('button', { name: 'Apply' })).toBeInTheDocument()
    fireEvent.click(within(dialog).getByRole('button', { name: 'Cancel' }))
    await advance(0)

    server.applyJob.dry = 'job-dry-2'
    server.jobs['job-dry-2'] = [doneCheckJob('job-dry-2', { ...none, hints: 3 }, true, 0)]
    choose('Distance', 'trust')
    await advance(0)
    fireEvent.click(screen.getByRole('button', { name: 'Apply to existing activities …' }))
    await advance(0)
    dialog = screen.getByRole('dialog')
    expect(Array.from(dialog.querySelectorAll('li')).map(li => li.textContent)).toEqual([
      'Afterwards 3 activities show a hint',
    ])
    expect(within(dialog).queryByRole('button', { name: 'Apply' })).not.toBeInTheDocument()
    expect(dialog).toHaveTextContent('Nothing changes for the existing activities.')
  })

  it('says so when the device has no activities', async () => {
    server.applyJob = { dry: '', real: '' }
    renderSection()
    await advance(0)
    choose('Distance', 'trust')
    await advance(0)
    fireEvent.click(screen.getByRole('button', { name: 'Apply to existing activities …' }))
    await advance(0)
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(screen.getByRole('status')).toHaveTextContent('There are no activities for this device.')
  })

  it('reports a failed save and opens no offer', async () => {
    mocks.apiClient.mockImplementation((path: string, opts?: { method?: string }) =>
      opts?.method === 'PUT' ? Promise.reject(new Error('boom')) : routeApi(path, opts as never),
    )
    renderSection()
    await advance(0)
    choose('Distance', 'strict')
    await advance(0)
    expect(mocks.addToast).toHaveBeenCalledWith({
      type: 'error',
      title: 'The device rule could not be saved.',
      duration: 0,
    })
    expect(screen.queryByRole('status')).not.toBeInTheDocument()
    // The choice stays staged with its save button, ready for another try.
    expect(screen.getByLabelText('Distance')).toHaveValue('strict')
    expect(screen.getByRole('button', { name: 'Save' })).toBeInTheDocument()
  })

  it('stages a picked policy: stepping through the options stores nothing until saved', async () => {
    renderSection()
    await advance(0)
    const select = screen.getByLabelText('Distance')
    fireEvent.change(select, { target: { value: 'strict' } })
    fireEvent.change(select, { target: { value: 'trust' } })
    await advance(0)
    expect(writeCalls()).toEqual([])
    expect(mocks.addToast).not.toHaveBeenCalled()
    // The help text explains the staged policy.
    expect(
      screen.getAllByText('Corrects nothing automatically and only shows a hint for impossible values.'),
    ).toHaveLength(2)
    // Back to the stored policy: nothing to save.
    fireEvent.change(select, { target: { value: 'none' } })
    expect(screen.queryByRole('button', { name: 'Save' })).not.toBeInTheDocument()

    fireEvent.change(select, { target: { value: 'trust' } })
    const save = screen.getByRole('button', { name: 'Save' })
    save.focus()
    fireEvent.click(save)
    // Pressed again while saving: ignored.
    fireEvent.click(save)
    await advance(0)
    expect(writeCalls()).toEqual([['PUT', `${BASE}/value-rules/distance`, { policy: 'trust' }]])
    expect(screen.getByLabelText('Distance')).toHaveValue('trust')
    expect(screen.queryByRole('button', { name: 'Save' })).not.toBeInTheDocument()
    // The save button is gone: the focus moved to the select of the row.
    expect(screen.getByLabelText('Distance')).toHaveFocus()
  })

  it('keeps the apply action available while the device has a rule', async () => {
    renderSection()
    await advance(0)
    // No change in this visit: the stored elevation rule can still be applied.
    expect(screen.queryByRole('status')).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Apply to existing activities …' }))
    await advance(0)
    expect(writeCalls()).toEqual([['POST', `${BASE}/value-rules/apply`, { dry_run: true }]])
    expect(screen.getByRole('dialog', { name: 'Apply rule to existing activities' })).toBeInTheDocument()
  })

  it('offers no apply action for a device without rules', async () => {
    server.rules = []
    renderSection()
    await advance(0)
    expect(screen.queryByRole('button', { name: 'Apply to existing activities …' })).not.toBeInTheDocument()
  })

  it('cancelling during the dry run stops the job, which holds the value-check slot', async () => {
    renderSection()
    await advance(0)
    fireEvent.click(screen.getByRole('button', { name: 'Apply to existing activities …' }))
    await advance(0)
    const dialog = screen.getByRole('dialog')
    expect(dialog).toHaveTextContent('Checking activities …')
    fireEvent.click(within(dialog).getByRole('button', { name: 'Cancel' }))
    await advance(0)
    expect(writeCalls().at(-1)).toEqual(['POST', '/value-jobs/job-dry/cancel', undefined])
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(screen.queryByRole('status')).not.toBeInTheDocument()
  })

  it('a rate-limited start says to wait instead of a generic failure', async () => {
    mocks.apiClient.mockImplementation((path: string, opts?: { method?: string; body?: Record<string, unknown> }) => {
      if (path === `${BASE}/value-rules/apply`) {
        return Promise.reject(new ApiError(429, '', { code: 'rate_limited' }))
      }
      return routeApi(path, opts)
    })
    renderSection()
    await advance(0)
    fireEvent.click(screen.getByRole('button', { name: 'Apply to existing activities …' }))
    await advance(0)
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(screen.getByRole('status')).toHaveTextContent('Too many requests in a short time.')
  })

  it('a busy slot closes the dialog for good: it does not come back when the other job ends', async () => {
    mocks.apiClient.mockImplementation((path: string, opts?: { method?: string; body?: Record<string, unknown> }) => {
      if (path === `${BASE}/value-rules/apply`) {
        return Promise.reject(new ApiError(409, '', { code: 'already_running', job_id: 'other-1' }))
      }
      return routeApi(path, opts)
    })
    server.jobs['other-1'] = [checkJob('other-1'), checkJob('other-1', { status: 'completed' })]
    renderSection()
    await advance(0)
    fireEvent.click(screen.getByRole('button', { name: 'Apply to existing activities …' }))
    await advance(0)
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(screen.getByRole('status')).toHaveTextContent('A check is already running.')
    await advance(2_000)
    await advance(2_000)
    expect(screen.queryByRole('status')).not.toBeInTheDocument()
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })
})

describe('DeviceDetailPage value rules', () => {
  function renderPage() {
    const qc = newClient()
    render(
      wrap(
        <ModalProvider>
          <MemoryRouter initialEntries={[`/hardware/detail/${DEVICE_ID}`]}>
            <Routes>
              <Route path="/hardware/detail/:id" element={<DeviceDetailPage />} />
            </Routes>
          </MemoryRouter>
        </ModalProvider>,
        qc,
      ),
    )
  }

  it('shows the rules for a recorder', async () => {
    renderPage()
    await advance(0)
    expect(screen.getByRole('heading', { name: 'Value check for this device' })).toBeInTheDocument()
  })

  it('hides the rules for a sensor and never reads them', async () => {
    server.device = device('sensor')
    renderPage()
    await advance(0)
    expect(screen.getByRole('heading', { name: 'Test Unit' })).toBeInTheDocument()
    expect(screen.queryByRole('heading', { name: 'Value check for this device' })).not.toBeInTheDocument()
    expect(mocks.apiClient.mock.calls.some(([path]) => String(path).includes('/value-rules'))).toBe(false)
  })
})
