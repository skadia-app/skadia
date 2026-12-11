import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, fireEvent, render, screen, within } from '@testing-library/react'
import { I18nextProvider } from 'react-i18next'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { ApiError } from '@/api/client'
import type { ActiveJob } from '@/api/jobs'
import type { Activity } from '@/api/types'
import type { ValueCheckJobCounts, ValueJob, ValueMetricCounts } from '@/api/valueCheck'
import { i18n } from '@/i18n/i18n'
import { VALUE_CHECK_SCOPE } from '@/lib/reprocessScopes'

const mocks = vi.hoisted(() => ({
  apiClient: vi.fn(),
  addToast: vi.fn(),
  fetchActivities: vi.fn(),
}))

vi.mock('@/api/client', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/client')>()),
  apiClient: mocks.apiClient,
}))

vi.mock('@/api/activities', () => ({
  fetchActivities: mocks.fetchActivities,
  reprocessAllActivities: vi.fn(),
  isReprocessAccepted: vi.fn(),
}))

vi.mock('@/lib/toast', () => ({
  useToast: () => ({ addToast: mocks.addToast, removeToast: vi.fn(), clearGroup: vi.fn() }),
}))

vi.mock('@/hooks/useCapabilities', () => ({
  useCapabilities: () => ({ data: null }),
}))

import WorkshopReprocessPage from './WorkshopReprocessPage'

// ── Synthetic server ────────────────────────────────────────────────────────

interface Server {
  activeJobs: ActiveJob[]
  autoCorrection: boolean
  /** Answer of POST /activities/value-check per dry_run flag, or an error. */
  start: { dry: string | ApiError; real: string | ApiError }
  /** GET /value-jobs/{id}: one answer per poll, the last repeats. */
  jobs: Record<string, ValueJob[]>
  cancel: Record<string, ValueJob | ApiError>
}

let server: Server

const NO_COUNTS: ValueMetricCounts = { auto: 0, device_rule: 0, hints: 0, new_hints: 0, removals: 0 }

function counts(changed: number, activities: Partial<ValueMetricCounts> = {}, errors = 0): ValueCheckJobCounts {
  return { dry_run: true, processed: 12, changed, errors, activities: { ...NO_COUNTS, ...activities } }
}

function job(id: string, overrides: Partial<ValueJob> = {}): ValueJob {
  return {
    id,
    job_type: 'value_check',
    status: 'running',
    progress_current: 4,
    progress_total: 12,
    error: null,
    origin: 'workshop',
    dry_run: true,
    ...overrides,
  }
}

function routeApi(path: string, opts?: { method?: string; body?: Record<string, unknown> }) {
  const method = opts?.method ?? 'GET'
  if (path === '/jobs/active') return Promise.resolve({ jobs: server.activeJobs, pending_enrichments: 0 })
  if (path === '/settings/enrichment') {
    return Promise.resolve({ enable_value_auto_correction: server.autoCorrection })
  }
  if (path === '/activities/value-check' && method === 'POST') {
    const answer = opts?.body?.dry_run ? server.start.dry : server.start.real
    if (answer instanceof ApiError) return Promise.reject(answer)
    return Promise.resolve({ job_id: answer, activities: answer ? 12 : 0 })
  }
  const cancel = path.match(/^\/value-jobs\/([^/]+)\/cancel$/)
  if (cancel && method === 'POST') {
    const answer = server.cancel[cancel[1]]
    return answer instanceof ApiError ? Promise.reject(answer) : Promise.resolve(answer)
  }
  if (path.startsWith('/value-jobs/')) {
    const list = server.jobs[path.slice('/value-jobs/'.length)] ?? []
    return Promise.resolve(list.length > 1 ? list.shift() : list[0])
  }
  return Promise.reject(new Error(`unexpected ${method} ${path}`))
}

function makeActivity(n: number): Activity {
  return {
    id: `act-${n}`,
    user_id: 'user-test-1',
    title: `Testrunde ${n}`,
    sport_type: 'cycling',
    started_at: '2026-01-05T08:00:00Z',
    timezone: 'UTC',
  } as Activity
}

// ── Helpers ─────────────────────────────────────────────────────────────────

const tr = (key: string, opts: Record<string, unknown> = {}) => i18n.t(key, opts)
const valueCheckBox = () => screen.getByLabelText(tr(`reprocessScopes.items.${VALUE_CHECK_SCOPE}.label`))
const previewButton = () => screen.getByRole('button', { name: tr('valueCheck.workshop.previewButton') })

function renderPage(entry = '/workshop/reprocess') {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  render(
    <I18nextProvider i18n={i18n}>
      <QueryClientProvider client={qc}>
        <MemoryRouter initialEntries={[entry]}>
          <WorkshopReprocessPage />
        </MemoryRouter>
      </QueryClientProvider>
    </I18nextProvider>,
  )
  return qc
}

async function advance(ms: number) {
  await act(async () => {
    await vi.advanceTimersByTimeAsync(ms)
  })
  // A zero-delay timer the query client creates while the fake clock ticks
  // (notifications, refetches from effects) only runs on a later tick.
  for (let i = 0; i < 3; i++) {
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1)
    })
  }
}

function startCalls() {
  return mocks.apiClient.mock.calls
    .filter(([path, opts]) => path === '/activities/value-check' && opts?.method === 'POST')
    .map(([, opts]) => opts?.body)
}

function cancelCalls() {
  return mocks.apiClient.mock.calls.filter(([path]) => /\/cancel$/.test(path)).map(([path]) => path)
}

/** Selects the value check with no other scope left selected. */
async function enterValueCheckMode() {
  renderPage()
  await advance(0)
  fireEvent.click(valueCheckBox())
}

async function openPreview() {
  await enterValueCheckMode()
  fireEvent.click(previewButton())
  // The start answer, then the first poll of the job.
  await advance(0)
  await advance(0)
  return screen.getByRole('dialog')
}

beforeEach(async () => {
  await i18n.changeLanguage('de')
  vi.useFakeTimers()
  vi.clearAllMocks()
  server = {
    activeJobs: [],
    autoCorrection: true,
    start: { dry: 'dry-1', real: 'real-1' },
    jobs: {},
    cancel: {},
  }
  mocks.apiClient.mockImplementation(routeApi)
  mocks.fetchActivities.mockResolvedValue({ activities: [], next_cursor: null, total: 0 })
})

afterEach(() => {
  vi.useRealTimers()
})

// ── Scope list ──────────────────────────────────────────────────────────────

describe('Workshop value check scope', () => {
  it('runs alone: the other scopes are disabled with their selection kept, and restored on deselect', async () => {
    renderPage()
    await advance(0)
    // The sport filter carries the same label: query the scope checkboxes by role.
    const streams = screen.getByRole('checkbox', { name: tr('reprocessScopes.items.streams.label') })
    const sport = screen.getByRole('checkbox', { name: tr('reprocessScopes.items.sport_type.label') })
    expect(streams).toBeChecked()
    expect(sport).not.toBeChecked()
    expect(screen.queryByText(tr('valueCheck.workshop.exclusiveNote'))).not.toBeInTheDocument()

    fireEvent.click(valueCheckBox())
    expect(valueCheckBox()).toBeChecked()
    expect(streams).toBeDisabled()
    expect(streams).toBeChecked()
    expect(sport).toBeDisabled()
    expect(screen.getByText(tr('valueCheck.workshop.exclusiveNote'))).toBeInTheDocument()
    // Another scope cannot be selected meanwhile.
    fireEvent.click(sport)
    expect(sport).not.toBeChecked()
    // The start button opens the preview, not the reprocess confirmation.
    expect(previewButton()).toBeEnabled()
    expect(
      screen.queryByRole('button', { name: tr('workshopOperations.reprocess.startButton') }),
    ).not.toBeInTheDocument()

    fireEvent.click(valueCheckBox())
    expect(streams).toBeEnabled()
    expect(streams).toBeChecked()
    expect(sport).not.toBeChecked()
    expect(screen.getByRole('button', { name: tr('workshopOperations.reprocess.startButton') })).toBeEnabled()
  })

  it('has its own small heading and a visible explanation instead of a tooltip', async () => {
    renderPage()
    await advance(0)
    const group = screen.getByRole('group', { name: tr(`reprocessScopes.items.${VALUE_CHECK_SCOPE}.heading`) })
    expect(group).toHaveTextContent(tr(`reprocessScopes.items.${VALUE_CHECK_SCOPE}.description`))
    // The explanation names the checkbox, and sits after the divider like the geo group's heading.
    expect(valueCheckBox()).toHaveAccessibleDescription(tr(`reprocessScopes.items.${VALUE_CHECK_SCOPE}.description`))
    expect(group.parentElement).toHaveClass('border-t')
    expect(within(group).getByText(tr(`reprocessScopes.items.${VALUE_CHECK_SCOPE}.heading`))).toHaveClass('text-xs')
    expect(tr(`reprocessScopes.items.${VALUE_CHECK_SCOPE}.heading`)).toBe('Wertprüfung')
    // Hovering for a second adds no tooltip: the text is already there.
    fireEvent.mouseEnter(valueCheckBox().closest('label') as HTMLElement)
    await advance(1100)
    expect(screen.getAllByText(tr(`reprocessScopes.items.${VALUE_CHECK_SCOPE}.description`))).toHaveLength(1)
  })

  it('starts with only the value check selected when opened from the Workshop card', async () => {
    renderPage(`/workshop/reprocess?scope=${VALUE_CHECK_SCOPE}`)
    await advance(0)
    expect(valueCheckBox()).toBeChecked()
    expect(screen.getByLabelText(tr('reprocessScopes.items.streams.label'))).toBeDisabled()
    expect(screen.getByLabelText(tr('reprocessScopes.items.streams.label'))).not.toBeChecked()
    expect(previewButton()).toBeEnabled()
  })

  it('keeps the usual default scopes for other or unknown scope values', async () => {
    renderPage('/workshop/reprocess?scope=streams')
    await advance(0)
    expect(valueCheckBox()).not.toBeChecked()
    expect(screen.getByLabelText(tr('reprocessScopes.items.streams.label'))).toBeChecked()
  })

  it('links to the activities with open hints, with their number', async () => {
    mocks.fetchActivities.mockResolvedValue({ activities: [], next_cursor: null, total: 7 })
    renderPage()
    await advance(0)
    const link = screen.getByRole('link', { name: tr('valueCheck.workshop.showOpenCount', { count: 7 }) })
    expect(link).toHaveAttribute('href', '/activities?value_review=open')
    expect(mocks.fetchActivities).toHaveBeenCalledWith(undefined, 1, undefined, undefined, { valueReview: 'open' })
  })

  it('links without a number while there is none to show', async () => {
    mocks.fetchActivities.mockResolvedValue({ activities: [], next_cursor: null, total: 0 })
    renderPage()
    await advance(0)
    expect(screen.getByRole('link', { name: tr('valueCheck.workshop.showOpen') })).toHaveAttribute(
      'href',
      '/activities?value_review=open',
    )
  })

  it('ignores the scope selection for the start: enabled with no other scope selected', async () => {
    renderPage()
    await advance(0)
    for (const box of screen.getAllByRole('checkbox')) {
      if ((box as HTMLInputElement).checked) fireEvent.click(box)
    }
    expect(screen.getByRole('button', { name: tr('workshopOperations.reprocess.startButton') })).toBeDisabled()
    fireEvent.click(valueCheckBox())
    expect(previewButton()).toBeEnabled()
  })

  it('selection mode: disabled without ids and above the id limit, with the reason', async () => {
    const many = Array.from({ length: 5001 }, (_, i) => makeActivity(i))
    mocks.fetchActivities.mockResolvedValue({ activities: many, next_cursor: null, total: many.length })
    await enterValueCheckMode()
    fireEvent.click(screen.getByRole('button', { name: tr('workshopOperations.reprocess.modeSelection') }))
    await advance(0)
    expect(previewButton()).toBeDisabled()
    expect(screen.queryByText(tr('valueCheck.workshop.tooMany', { max: 5000 }))).not.toBeInTheDocument()

    fireEvent.click(screen.getByText('Testrunde 1'))
    expect(previewButton()).toBeEnabled()

    // The table's header checkbox selects every loaded activity.
    fireEvent.click(screen.getAllByRole('checkbox')[0])
    expect(screen.getByText(tr('workshopOperations.reprocess.selectedCount', { count: 5001 }))).toBeInTheDocument()
    expect(previewButton()).toBeDisabled()
    expect(screen.getByText(tr('valueCheck.workshop.tooMany', { max: 5000 }))).toBeInTheDocument()
  }, 60_000)

  it('selection mode: the table checkboxes follow the accent colour', async () => {
    const some = Array.from({ length: 2 }, (_, i) => makeActivity(i))
    mocks.fetchActivities.mockResolvedValue({ activities: some, next_cursor: null, total: some.length })
    await enterValueCheckMode()
    fireEvent.click(screen.getByRole('button', { name: tr('workshopOperations.reprocess.modeSelection') }))
    await advance(0)
    const tableBoxes = screen.getAllByRole('checkbox').filter(b => b.closest('table'))
    expect(tableBoxes).toHaveLength(3)
    for (const box of tableBoxes) expect(box).toHaveClass('accent-accent-DEFAULT')
  })
})

// ── Requests ────────────────────────────────────────────────────────────────

describe('Workshop value check requests', () => {
  it('all mode without filters sends neither ids nor filter', async () => {
    server.jobs['dry-1'] = [job('dry-1')]
    await openPreview()
    expect(startCalls()).toEqual([{ dry_run: true }])
  })

  it('all mode sends each set filter', async () => {
    server.jobs['dry-1'] = [job('dry-1')]
    await enterValueCheckMode()
    const [sport, format] = screen.getAllByRole('combobox')
    fireEvent.change(sport, { target: { value: 'cycling' } })
    fireEvent.change(format, { target: { value: 'fit' } })
    const dates = document.querySelectorAll('input[type="date"]')
    fireEvent.change(dates[0], { target: { value: '2026-01-01' } })
    fireEvent.change(dates[1], { target: { value: '2026-02-01' } })
    fireEvent.click(previewButton())
    await advance(0)
    expect(startCalls()).toEqual([
      {
        dry_run: true,
        filter: {
          sport_types: ['cycling'],
          format: 'fit',
          after: new Date('2026-01-01').toISOString(),
          before: new Date('2026-02-01').toISOString(),
        },
      },
    ])
  })

  it('all mode with only one filter sends only that field', async () => {
    server.jobs['dry-1'] = [job('dry-1')]
    await enterValueCheckMode()
    fireEvent.change(screen.getAllByRole('combobox')[1], { target: { value: 'gpx' } })
    fireEvent.click(previewButton())
    await advance(0)
    expect(startCalls()).toEqual([{ dry_run: true, filter: { format: 'gpx' } }])
  })

  it('selection mode sends the selected ids', async () => {
    server.jobs['dry-1'] = [job('dry-1')]
    mocks.fetchActivities.mockResolvedValue({
      activities: [makeActivity(1), makeActivity(2)],
      next_cursor: null,
      total: 2,
    })
    await enterValueCheckMode()
    fireEvent.click(screen.getByRole('button', { name: tr('workshopOperations.reprocess.modeSelection') }))
    await advance(0)
    fireEvent.click(screen.getByText('Testrunde 2'))
    fireEvent.click(previewButton())
    await advance(0)
    expect(startCalls()).toEqual([{ dry_run: true, activity_ids: ['act-2'] }])
  })
})

// ── Dialog ──────────────────────────────────────────────────────────────────

describe('Workshop value check dialog', () => {
  it('preview → start sends the real run from the preview, then reports done', async () => {
    server.autoCorrection = false
    server.jobs['dry-1'] = [
      job('dry-1'),
      job('dry-1', { status: 'completed', progress_current: 12, value_check: counts(5, { auto: 3 }, 1) }),
    ]
    server.jobs['real-1'] = [
      job('real-1', { dry_run: false, progress_current: 6 }),
      job('real-1', {
        dry_run: false,
        status: 'completed',
        value_check: { ...counts(5, { auto: 3 }), dry_run: false },
      }),
    ]
    const dialog = await openPreview()
    expect(dialog).toHaveTextContent(tr('valueCheck.workshop.previewRunning'))
    expect(dialog).toHaveTextContent(tr('valueCheck.workshop.progressCount', { current: 4, total: 12 }))
    // Only the phase is announced: the counter sits outside the live region.
    const live = dialog.querySelector('[aria-live]') as HTMLElement
    expect(live).toHaveTextContent(tr('valueCheck.workshop.previewRunning'))
    expect(live).not.toHaveTextContent(tr('valueCheck.workshop.progressCount', { current: 4, total: 12 }))

    await advance(2_000)
    expect(dialog).toHaveTextContent(tr('valueCheck.workshop.previewSummary', { count: 12 }))
    expect(Array.from(dialog.querySelectorAll('li')).map(li => li.textContent)).toEqual([
      tr('valueCheck.run.count.changed', { count: 5 }),
      tr('valueCheck.run.count.auto', { count: 3 }),
    ])
    expect(dialog).toHaveTextContent(tr('valueCheck.workshop.errors', { count: 1 }))
    expect(dialog).toHaveTextContent(tr('valueCheck.workshop.autoOff'))

    fireEvent.click(within(dialog).getByRole('button', { name: tr('valueCheck.workshop.startButton') }))
    await advance(0)
    expect(startCalls().at(-1)).toEqual({ dry_run: false, from_job: 'dry-1' })
    expect(screen.getByRole('dialog')).toHaveTextContent(tr('valueCheck.workshop.applying'))
    expect(screen.getByRole('dialog')).toHaveTextContent(
      tr('valueCheck.workshop.progressCount', { current: 6, total: 12 }),
    )
    expect(screen.getByRole('dialog')).toHaveTextContent(tr('valueCheck.workshop.applyingBackground'))

    await advance(2_000)
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(mocks.addToast).toHaveBeenCalledWith({
      type: 'success',
      title: tr('valueCheck.workshop.done'),
      message: tr('valueCheck.run.count.changed', { count: 5 }),
    })
  })

  it('a preview with only the hint state offers no start', async () => {
    server.jobs['dry-1'] = [job('dry-1', { status: 'completed', value_check: counts(0, { hints: 4 }) })]
    const dialog = await openPreview()
    await advance(0)
    expect(dialog).toHaveTextContent(tr('valueCheck.run.count.hints', { count: 4 }))
    expect(dialog).toHaveTextContent(tr('valueCheck.workshop.noChanges'))
    expect(within(dialog).queryByRole('button', { name: tr('valueCheck.workshop.startButton') })).toBeNull()
    expect(dialog).not.toHaveTextContent(tr('valueCheck.workshop.autoOff'))
  })

  it('a preview with only new hints offers the start', async () => {
    server.jobs['dry-1'] = [job('dry-1', { status: 'completed', value_check: counts(0, { new_hints: 2 }) })]
    const dialog = await openPreview()
    await advance(0)
    expect(dialog).toHaveTextContent(tr('valueCheck.run.count.newHints', { count: 2 }))
    expect(within(dialog).getByRole('button', { name: tr('valueCheck.workshop.startButton') })).toBeEnabled()
  })

  it('nothing matches → none', async () => {
    server.start.dry = ''
    const dialog = await openPreview()
    expect(dialog).toHaveTextContent(tr('valueCheck.workshop.none'))
  })

  it('cancelling the preview shows cancelling until the worker stops', async () => {
    server.jobs['dry-1'] = [
      job('dry-1'),
      job('dry-1', { cancel_requested: true }),
      job('dry-1', { status: 'cancelled', value_check: counts(1) }),
    ]
    server.cancel['dry-1'] = job('dry-1', { cancel_requested: true })
    const dialog = await openPreview()
    fireEvent.click(within(dialog).getByRole('button', { name: tr('valueCheck.workshop.cancel') }))
    await advance(0)
    expect(cancelCalls()).toEqual(['/value-jobs/dry-1/cancel'])
    expect(screen.getByRole('dialog')).toHaveTextContent(tr('valueCheck.workshop.cancelling'))

    await advance(2_000)
    await advance(2_000)
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(mocks.addToast).toHaveBeenCalledWith({ type: 'info', title: tr('valueCheck.workshop.previewCancelled') })
  })

  it('cancelling the real run shows cancelling, then the cancelled toast', async () => {
    server.jobs['dry-1'] = [job('dry-1', { status: 'completed', value_check: counts(2) })]
    server.jobs['real-1'] = [
      job('real-1', { dry_run: false }),
      job('real-1', { dry_run: false, cancel_requested: true }),
      job('real-1', { dry_run: false, status: 'cancelled', value_check: counts(1) }),
    ]
    server.cancel['real-1'] = job('real-1', { dry_run: false, cancel_requested: true })
    const dialog = await openPreview()
    await advance(0)
    fireEvent.click(within(dialog).getByRole('button', { name: tr('valueCheck.workshop.startButton') }))
    await advance(0)
    fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: tr('valueCheck.workshop.cancel') }))
    await advance(0)
    expect(cancelCalls()).toEqual(['/value-jobs/real-1/cancel'])
    expect(screen.getByRole('dialog')).toHaveTextContent(tr('valueCheck.workshop.cancelling'))

    await advance(2_000)
    await advance(2_000)
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(mocks.addToast).toHaveBeenCalledWith({ type: 'info', title: tr('valueCheck.workshop.cancelled') })
  })

  it('closing the dialog during the real run keeps it running and shows the status row', async () => {
    server.jobs['dry-1'] = [job('dry-1', { status: 'completed', value_check: counts(2) })]
    server.jobs['real-1'] = [job('real-1', { dry_run: false, progress_current: 7 })]
    const dialog = await openPreview()
    await advance(0)
    fireEvent.click(within(dialog).getByRole('button', { name: tr('valueCheck.workshop.startButton') }))
    await advance(0)
    fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: tr('common.close') }))
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(cancelCalls()).toEqual([])
    expect(screen.getByRole('status')).toHaveTextContent(
      tr('valueCheck.workshop.attachedRunning', { current: 7, total: 12 }),
    )
    expect(previewButton()).toBeDisabled()
    fireEvent.click(screen.getByRole('button', { name: tr('valueCheck.workshop.attachedOpen') }))
    expect(screen.getByRole('dialog')).toHaveTextContent(tr('valueCheck.workshop.applying'))
    expect(screen.getByRole('dialog')).toHaveTextContent(
      tr('valueCheck.workshop.progressCount', { current: 7, total: 12 }),
    )
  })

  it('closing the dialog returns focus to the page: the open button of a running run, else the preview button', async () => {
    server.jobs['dry-1'] = [job('dry-1', { status: 'completed', value_check: counts(2) })]
    server.jobs['real-1'] = [job('real-1', { dry_run: false, progress_current: 7 })]
    const dialog = await openPreview()
    await advance(0)
    // Esc on the focused element inside the dialog (ModalShell focuses its first control).
    expect(dialog).toContainElement(document.activeElement as HTMLElement)
    fireEvent.keyDown(document.activeElement as Element, { key: 'Escape' })
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(previewButton()).toHaveFocus()

    fireEvent.click(previewButton())
    await advance(0)
    await advance(0)
    fireEvent.click(
      within(screen.getByRole('dialog')).getByRole('button', { name: tr('valueCheck.workshop.startButton') }),
    )
    await advance(0)
    fireEvent.keyDown(document.activeElement as Element, { key: 'Escape' })
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: tr('valueCheck.workshop.attachedOpen') })).toHaveFocus()
  })

  it('keeps the keyboard focus inside the dialog when the pressed start button gives way to the run', async () => {
    server.jobs['dry-1'] = [job('dry-1', { status: 'completed', value_check: counts(2) })]
    server.jobs['real-1'] = [job('real-1', { dry_run: false, progress_current: 3 })]
    const dialog = await openPreview()
    await advance(0)
    expect(screen.getByRole('dialog', { name: tr('valueCheck.workshop.dialogTitle') })).toBe(dialog)
    const start = within(dialog).getByRole('button', { name: tr('valueCheck.workshop.startButton') })
    start.focus()
    fireEvent.click(start)
    await advance(0)
    const running = screen.getByRole('dialog')
    expect(running).toHaveTextContent(tr('valueCheck.workshop.applying'))
    // Not on the page behind, and not on the cancel button that took the start button's place.
    expect(running).toContainElement(document.activeElement as HTMLElement)
    expect(within(running).getByRole('button', { name: tr('valueCheck.workshop.cancel') })).not.toHaveFocus()
    fireEvent.keyDown(document.activeElement as Element, { key: 'Escape' })
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(cancelCalls()).toEqual([])
  })

  it('409 before the other job is read: a neutral busy text, no cancel', async () => {
    server.start.dry = new ApiError(409, '', { code: 'already_running', job_id: 'other-9' })
    server.jobs['other-9'] = []
    const dialog = await openPreview()
    await advance(0)
    expect(dialog).toHaveTextContent(tr('valueCheck.workshop.busyOther'))
    expect(dialog).not.toHaveTextContent(tr('valueCheck.deviceRule.applyBusy'))
    expect(within(dialog).queryByRole('button', { name: tr('valueCheck.workshop.cancel') })).not.toBeInTheDocument()
  })

  it('409 from a device-rule real run: busy names it, cancelling needs a confirmation', async () => {
    server.start.dry = new ApiError(409, '', { code: 'already_running', job_id: 'rule-1' })
    server.jobs['rule-1'] = [job('rule-1', { origin: 'device_rule', dry_run: false, progress_current: 2 })]
    server.cancel['rule-1'] = job('rule-1', { origin: 'device_rule', dry_run: false, status: 'cancelled' })
    const dialog = await openPreview()
    await advance(0)
    expect(dialog).toHaveTextContent(tr('valueCheck.workshop.busyDeviceRule'))
    expect(dialog).toHaveTextContent(tr('valueCheck.workshop.attachedRunning', { current: 2, total: 12 }))

    fireEvent.click(within(dialog).getByRole('button', { name: tr('valueCheck.workshop.cancel') }))
    expect(cancelCalls()).toEqual([])
    const confirm = screen
      .getAllByRole('dialog')
      .find(d => d.textContent?.includes(tr('valueCheck.workshop.cancelOtherTitle'))) as HTMLElement
    expect(confirm).toHaveTextContent(tr('valueCheck.workshop.cancelOtherMessage'))
    const confirmButton = within(confirm).getByRole('button', { name: tr('valueCheck.workshop.cancel') })
    expect(confirmButton.className).toContain('bg-accent-DEFAULT')
    fireEvent.click(confirmButton)
    await advance(0)
    expect(cancelCalls()).toEqual(['/value-jobs/rule-1/cancel'])
    // The slot is free again: the dialog offers the preview.
    expect(screen.getByRole('dialog')).toHaveTextContent(tr(`reprocessScopes.items.${VALUE_CHECK_SCOPE}.description`))
  })

  it('409 from another Workshop preview: busy names the Workshop, cancels without confirmation', async () => {
    server.start.dry = new ApiError(409, '', { code: 'already_running', job_id: 'ws-1' })
    server.jobs['ws-1'] = [job('ws-1')]
    server.cancel['ws-1'] = job('ws-1', { cancel_requested: true })
    const dialog = await openPreview()
    await advance(0)
    expect(dialog).toHaveTextContent(tr('valueCheck.workshop.busyWorkshop'))
    fireEvent.click(within(dialog).getByRole('button', { name: tr('valueCheck.workshop.cancel') }))
    await advance(0)
    expect(cancelCalls()).toEqual(['/value-jobs/ws-1/cancel'])
  })

  it('an invalid selection is reported as an error toast', async () => {
    server.start.dry = new ApiError(400, '', { code: 'invalid_value_check_selection' })
    await enterValueCheckMode()
    fireEvent.click(previewButton())
    await advance(0)
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(mocks.addToast).toHaveBeenCalledWith({
      type: 'error',
      title: tr('valueCheck.workshop.invalidSelection'),
      duration: 0,
    })
  })
})

// ── Re-attach ───────────────────────────────────────────────────────────────

describe('Workshop value check re-attach', () => {
  function running(id: string): ActiveJob {
    return {
      id,
      job_type: 'value_check',
      status: 'running',
      progress_current: 4,
      progress_total: 12,
      started_at: '2026-01-01T00:00:00Z',
    }
  }

  it('follows a running Workshop preview and confirms from it with its selection', async () => {
    server.activeJobs = [running('dry-9')]
    // The page's read of the job, the poll's first read, then the end.
    server.jobs['dry-9'] = [
      job('dry-9', { selection: { kind: 'filter', filter: { format: 'fit' } } }),
      job('dry-9', { selection: { kind: 'filter', filter: { format: 'fit' } } }),
      job('dry-9', {
        status: 'completed',
        selection: { kind: 'filter', filter: { format: 'fit' } },
        value_check: counts(3),
      }),
    ]
    renderPage()
    await advance(0)
    expect(screen.getByRole('status')).toHaveTextContent(
      tr('valueCheck.workshop.attachedPreview', { current: 4, total: 12 }),
    )
    expect(startCalls()).toEqual([])

    fireEvent.click(screen.getByRole('button', { name: tr('valueCheck.workshop.attachedOpen') }))
    await advance(2_000)
    const dialog = screen.getByRole('dialog')
    expect(dialog).toHaveTextContent(tr('valueCheck.workshop.previewSummary', { count: 12 }))
    expect(dialog).toHaveTextContent(`${tr('workshopOperations.reprocess.filters.fileFormat')}: FIT`)

    fireEvent.click(within(dialog).getByRole('button', { name: tr('valueCheck.workshop.startButton') }))
    await advance(0)
    expect(startCalls()).toEqual([{ dry_run: false, from_job: 'dry-9' }])
  })

  it('follows a running Workshop real run', async () => {
    server.activeJobs = [running('real-9')]
    server.jobs['real-9'] = [job('real-9', { dry_run: false, progress_current: 9 })]
    renderPage()
    await advance(0)
    expect(screen.getByRole('status')).toHaveTextContent(
      tr('valueCheck.workshop.attachedRunning', { current: 9, total: 12 }),
    )
  })

  it('does not take over a device-rule run', async () => {
    server.activeJobs = [running('rule-9')]
    server.jobs['rule-9'] = [job('rule-9', { origin: 'device_rule', dry_run: false })]
    renderPage()
    await advance(0)
    expect(mocks.apiClient).toHaveBeenCalledWith('/value-jobs/rule-9')
    expect(screen.queryByRole('status')).not.toBeInTheDocument()
    fireEvent.click(valueCheckBox())
    expect(previewButton()).toBeEnabled()
  })
})
