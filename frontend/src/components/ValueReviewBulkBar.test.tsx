import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { I18nextProvider } from 'react-i18next'
import { beforeEach, describe, expect, it, vi } from 'vitest'

import { ApiError } from '@/api/client'
import type { ValueJob } from '@/api/valueCheck'
import { i18n } from '@/i18n/i18n'

const mocks = vi.hoisted(() => ({ apiClient: vi.fn(), addToast: vi.fn() }))

vi.mock('@/api/client', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/client')>()),
  apiClient: mocks.apiClient,
}))
vi.mock('@/lib/toast', () => ({
  useToast: () => ({
    addToast: mocks.addToast,
    removeToast: vi.fn(),
    clearGroup: vi.fn(),
  }),
}))

import ValueReviewBulkBar from './ValueReviewBulkBar'

function job(overrides: Partial<ValueJob> = {}): ValueJob {
  return {
    id: 'job-1',
    job_type: 'value_bulk',
    status: 'completed',
    progress_current: 2,
    progress_total: 2,
    error: null,
    value_bulk: {
      action: 'acknowledge',
      processed: 2,
      changed: 2,
      queued: 0,
      skipped: 0,
      errors: 0,
    },
    ...overrides,
  }
}

let bulk: () => Promise<unknown>
let jobAnswer: ValueJob | (() => ValueJob)
let activeJobs: Array<{ id: string; job_type: string; status: string }>
// Activities with an open entry, as the list total of the value_review=open filter.
let openCount: number | 'fail'
// Activities with an open automatic correction, as the list reports it with that filter.
let openAuto: number | undefined

function renderBar(selectedIds: string[], embedded = false) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const spy = vi.spyOn(qc, 'invalidateQueries')
  const onDone = vi.fn()
  const tree = (ids: string[], emb: boolean) => (
    <QueryClientProvider client={qc}>
      <I18nextProvider i18n={i18n}>
        <ValueReviewBulkBar key={emb ? 'embedded' : 'standalone'} selectedIds={ids} embedded={emb} onDone={onDone} />
      </I18nextProvider>
    </QueryClientProvider>
  )
  const view = render(tree(selectedIds, embedded))
  return { qc, spy, onDone, rerender: (ids: string[], emb: boolean) => view.rerender(tree(ids, emb)) }
}

/** Applying the suggestions changes values: the button opens a dialog, its button starts the job. */
function applySuggestions() {
  fireEvent.click(screen.getByRole('button', { name: 'Vorschläge übernehmen' }))
  fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Vorschläge übernehmen' }))
}

/** Every open entry of the account: the action asks first, its dialog button starts the job. */
function runForAll(name: string) {
  fireEvent.click(screen.getByRole('button', { name }))
  fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name }))
}

function bulkCalls() {
  return mocks.apiClient.mock.calls.filter(c => c[0] === '/activities/value-decisions/bulk')
}

beforeEach(async () => {
  await i18n.changeLanguage('de')
  mocks.apiClient.mockReset()
  mocks.addToast.mockReset()
  bulk = () => Promise.resolve({ job_id: 'job-1', activities: 2 })
  jobAnswer = job()
  activeJobs = []
  openCount = 7
  openAuto = undefined
  mocks.apiClient.mockImplementation((path: string) => {
    if (path.startsWith('/activities?')) {
      return openCount === 'fail'
        ? Promise.reject(new Error('count failed'))
        : Promise.resolve({ activities: [], next_cursor: null, total: openCount, value_review_open_auto: openAuto })
    }
    if (path === '/activities/value-decisions/bulk') return bulk()
    if (path === '/jobs/active') return Promise.resolve({ jobs: activeJobs, pending_enrichments: 0 })
    if (path.startsWith('/value-jobs/'))
      return Promise.resolve(typeof jobAnswer === 'function' ? jobAnswer() : jobAnswer)
    return Promise.reject(new Error(`unexpected ${path}`))
  })
})

describe('ValueReviewBulkBar', () => {
  it('without a selection: the three actions, all-open help texts and the account-wide scope', () => {
    renderBar([])
    // No filled button: nothing is pre-selected as the safe default while the number of open corrections is unknown.
    for (const name of ['Automatische Korrekturen bestätigen', 'Vorschläge übernehmen', 'Hinweise ignorieren']) {
      expect(screen.getByRole('button', { name })).not.toHaveClass('bg-accent-DEFAULT')
    }
    expect(screen.getByText(/Bestätigt alle offenen automatischen Korrekturen/)).toBeInTheDocument()
    expect(screen.getByText(/Übernimmt den Vorschlag aller offenen Hinweise/)).toBeInTheDocument()
    expect(screen.getByText(/Behält bei allen offenen Hinweisen den importierten Wert/)).toBeInTheDocument()
    expect(screen.getByText('Alle offenen Einträge (alle Aktivitäten)')).toBeInTheDocument()
    expect(screen.getByText(/die übrigen Listenfilter werden nicht berücksichtigt/)).toBeInTheDocument()
  })

  it('highlights confirming the automatic corrections only while some are open', async () => {
    openAuto = 3
    const { qc } = renderBar([])
    const confirm = screen.getByRole('button', { name: 'Automatische Korrekturen bestätigen' })
    await waitFor(() => expect(confirm).toHaveClass('bg-accent-DEFAULT'))
    for (const name of ['Vorschläge übernehmen', 'Hinweise ignorieren']) {
      expect(screen.getByRole('button', { name })).not.toHaveClass('bg-accent-DEFAULT')
    }

    openAuto = 0
    await act(() => qc.invalidateQueries({ queryKey: ['activities', 'value-review-open-count'] }))
    await waitFor(() => expect(confirm).not.toHaveClass('bg-accent-DEFAULT'))
  })

  it('does not highlight confirming in the selection bar: the selection may hold no automatic correction', async () => {
    openAuto = 3
    renderBar(['a1'], true)
    await waitFor(() =>
      expect(mocks.apiClient.mock.calls.some(c => String(c[0]).startsWith('/activities?'))).toBe(true),
    )
    await act(async () => {})
    expect(screen.getByRole('button', { name: 'Automatische Korrekturen bestätigen' })).not.toHaveClass(
      'bg-accent-DEFAULT',
    )
  })

  it('with a selection: a row for the selection bar with selection help texts and no count of its own', () => {
    renderBar(['a1'], true)
    expect(screen.queryByText(/1 ausgewählt/)).not.toBeInTheDocument()
    expect(screen.queryByText(/Alle offenen Einträge/)).not.toBeInTheDocument()
    expect(screen.getByText('Wertprüfung der ausgewählten Aktivitäten')).toBeInTheDocument()
    expect(
      screen.getByText(/Bestätigt die offenen automatischen Korrekturen der ausgewählten Aktivitäten/),
    ).toBeInTheDocument()
    expect(
      screen.getByText(/Übernimmt den Vorschlag der offenen Hinweise der ausgewählten Aktivitäten/),
    ).toBeInTheDocument()
    expect(
      screen.getByText(/Behält bei den offenen Hinweisen der ausgewählten Aktivitäten den importierten Wert/),
    ).toBeInTheDocument()
    expect(screen.queryByText(/Bestätigt alle offenen/)).not.toBeInTheDocument()
  })

  it('sends the selected ids and finishes with a plural toast and invalidations', async () => {
    const { spy, onDone } = renderBar(['a1', 'a2'], true)
    applySuggestions()

    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith({
        type: 'success',
        title: '2 Werte verarbeitet',
        duration: 8000,
      }),
    )
    expect(bulkCalls()[0][1]).toEqual({
      method: 'POST',
      body: { action: 'apply_suggested', activity_ids: ['a1', 'a2'] },
    })
    // The account-wide set of a real value run (lists, aggregates, value-check reads).
    const keys = spy.mock.calls.map(c => (c[0] as { queryKey: string[] }).queryKey[0])
    expect(keys).toEqual(
      expect.arrayContaining([
        'activities',
        'calendar-activities',
        'analytics',
        'gear',
        'activity-value-check-status',
        'personal-records',
      ]),
    )
    expect(onDone).toHaveBeenCalled()
  })

  it('applying the suggestions asks first and names the selected activities; cancelling starts nothing', async () => {
    renderBar(['a1', 'a2', 'a3'], true)
    fireEvent.click(screen.getByRole('button', { name: 'Vorschläge übernehmen' }))
    const dialog = screen.getByRole('dialog')
    expect(within(dialog).getByText('Vorschläge übernehmen?')).toBeInTheDocument()
    expect(dialog).toHaveTextContent('der 3 ausgewählten Aktivitäten wird der Vorschlag übernommen')
    // A non-destructive confirmation: accent, not red.
    expect(within(dialog).getByRole('button', { name: 'Vorschläge übernehmen' })).toHaveClass('bg-accent-DEFAULT')
    fireEvent.click(within(dialog).getByRole('button', { name: 'Abbrechen' }))
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(bulkCalls()).toHaveLength(0)
  })

  it('the all-open confirmation names the number of activities with open entries', async () => {
    renderBar([])
    await waitFor(() => expect(screen.getByRole('button', { name: 'Vorschläge übernehmen' })).toBeInTheDocument())
    await act(async () => {
      await new Promise(r => setTimeout(r, 0))
    })
    fireEvent.click(screen.getByRole('button', { name: 'Vorschläge übernehmen' }))
    expect(screen.getByRole('dialog')).toHaveTextContent('(7 Aktivitäten mit offenen Einträgen)')
    fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Vorschläge übernehmen' }))
    await waitFor(() => expect(bulkCalls()).toHaveLength(1))
    expect(bulkCalls()[0][1]).toEqual({ method: 'POST', body: { action: 'apply_suggested' } })
    // The dialog closes once the job has started.
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
  })

  it('without a known count the all-open confirmation does not name one', async () => {
    openCount = 'fail'
    renderBar([])
    await act(async () => {
      await new Promise(r => setTimeout(r, 0))
    })
    fireEvent.click(screen.getByRole('button', { name: 'Vorschläge übernehmen' }))
    expect(screen.getByRole('dialog')).toHaveTextContent(
      'Für die offenen Hinweise aller Aktivitäten deines Kontos wird',
    )
  })

  it('with a selection confirming and ignoring start at once, without a dialog', async () => {
    renderBar(['a1'], true)
    fireEvent.click(screen.getByRole('button', { name: 'Hinweise ignorieren' }))
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    await waitFor(() => expect(bulkCalls()).toHaveLength(1))
    expect(bulkCalls()[0][1]).toEqual({ method: 'POST', body: { action: 'ignore', activity_ids: ['a1'] } })
  })

  it('for every open entry ignoring asks first and names the activities with open entries', async () => {
    renderBar([])
    await act(async () => {
      await new Promise(r => setTimeout(r, 0))
    })
    fireEvent.click(screen.getByRole('button', { name: 'Hinweise ignorieren' }))
    const dialog = screen.getByRole('dialog')
    expect(within(dialog).getByText('Hinweise ignorieren?')).toBeInTheDocument()
    expect(dialog).toHaveTextContent('(7 Aktivitäten mit offenen Einträgen) bleibt der importierte Wert')
    fireEvent.click(within(dialog).getByRole('button', { name: 'Abbrechen' }))
    expect(bulkCalls()).toHaveLength(0)
  })

  it('for every open entry confirming asks first and names the activities with an open correction', async () => {
    openAuto = 3
    renderBar([])
    await act(async () => {
      await new Promise(r => setTimeout(r, 0))
    })
    fireEvent.click(screen.getByRole('button', { name: 'Automatische Korrekturen bestätigen' }))
    const dialog = screen.getByRole('dialog')
    expect(within(dialog).getByText('Automatische Korrekturen bestätigen?')).toBeInTheDocument()
    expect(dialog).toHaveTextContent('(3 Aktivitäten mit offener Korrektur)')
    fireEvent.click(within(dialog).getByRole('button', { name: 'Automatische Korrekturen bestätigen' }))
    await waitFor(() => expect(bulkCalls()).toHaveLength(1))
    expect(bulkCalls()[0][1]).toEqual({ method: 'POST', body: { action: 'acknowledge' } })
  })

  it('without a known count of open corrections the confirmation does not name one', async () => {
    renderBar([])
    await act(async () => {
      await new Promise(r => setTimeout(r, 0))
    })
    fireEvent.click(screen.getByRole('button', { name: 'Automatische Korrekturen bestätigen' }))
    expect(screen.getByRole('dialog')).toHaveTextContent(
      'Die offenen automatischen Korrekturen aller Aktivitäten deines Kontos werden bestätigt.',
    )
  })

  it('hides the all-open bar without any open entry and shows it again with one', async () => {
    openCount = 0
    const { qc } = renderBar([])
    await waitFor(() => expect(screen.queryByText('Alle offenen Einträge (alle Aktivitäten)')).not.toBeInTheDocument())
    expect(screen.queryByRole('button', { name: 'Vorschläge übernehmen' })).not.toBeInTheDocument()
    openCount = 2
    await act(async () => {
      await qc.invalidateQueries({ queryKey: ['activities'] })
    })
    expect(await screen.findByText('Alle offenen Einträge (alle Aktivitäten)')).toBeInTheDocument()
  })

  it('keeps the selection row without open entries and still reports a job that ends while hidden', async () => {
    openCount = 0
    let finished = false
    jobAnswer = () => (finished ? job() : job({ status: 'running', progress_current: 0 }))
    const { rerender } = renderBar(['a1'], true)
    expect(screen.getByText('Wertprüfung der ausgewählten Aktivitäten')).toBeInTheDocument()
    applySuggestions()
    await screen.findByText('Werte werden verarbeitet …')

    // The selection is gone and nothing is open any more: the bar is hidden, its job is not lost.
    rerender([], false)
    await act(async () => {
      await new Promise(r => setTimeout(r, 0))
    })
    finished = true
    await waitFor(
      () =>
        expect(mocks.addToast).toHaveBeenCalledWith({
          type: 'success',
          title: '2 Werte verarbeitet',
          duration: 8000,
        }),
      { timeout: 4000 },
    )
    expect(screen.queryByText('Alle offenen Einträge (alle Aktivitäten)')).not.toBeInTheDocument()
  })

  it.each(['failed', 'cancelled'] as const)(
    'a job that ends %s shows the error and still refreshes what it changed',
    async status => {
      jobAnswer = job({ status, error: status === 'failed' ? 'boom' : null })
      const { spy } = renderBar([])
      applySuggestions()
      await waitFor(() =>
        expect(mocks.addToast).toHaveBeenCalledWith({
          type: 'error',
          title: 'Der Wert konnte nicht geändert werden.',
          duration: 0,
        }),
      )
      const keys = spy.mock.calls.map(c => (c[0] as { queryKey: string[] }).queryKey[0])
      expect(keys).toEqual(expect.arrayContaining(['activities', 'activity-value-check-status', 'gear-detail']))
    },
  )

  it('omits the ids for the all-open variant and shows skipped', async () => {
    jobAnswer = job({
      value_bulk: {
        action: 'ignore',
        processed: 4,
        changed: 1,
        queued: 0,
        skipped: 3,
        errors: 0,
      },
    })
    renderBar([])
    runForAll('Hinweise ignorieren')

    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith({
        type: 'success',
        title: '1 Wert verarbeitet',
        message: '3 Werte wurden übersprungen.',
        duration: 8000,
      }),
    )
    expect(bulkCalls()[0][1]).toEqual({
      method: 'POST',
      body: { action: 'ignore' },
    })
  })

  it('reports nothing to do when no job starts', async () => {
    bulk = () => Promise.resolve({ job_id: '', activities: 0 })
    renderBar([])
    runForAll('Automatische Korrekturen bestätigen')
    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith({
        type: 'info',
        title: 'Es gibt nichts zu verarbeiten.',
      }),
    )
  })

  it('counts queued values as processed and warns about errors', async () => {
    jobAnswer = job({
      value_bulk: { action: 'apply_suggested', processed: 3, changed: 0, queued: 2, skipped: 0, errors: 1 },
    })
    renderBar([])
    applySuggestions()
    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith({ type: 'success', title: '2 Werte verarbeitet', duration: 8000 }),
    )
    expect(mocks.addToast).toHaveBeenCalledWith({
      type: 'warning',
      title: '1 Wert konnte nicht verarbeitet werden.',
      duration: 0,
    })
    expect(mocks.addToast).not.toHaveBeenCalledWith(
      expect.objectContaining({ title: 'Es gibt nichts zu verarbeiten.' }),
    )
  })

  it('only errors: the warning without a nothing-to-do toast', async () => {
    jobAnswer = job({
      value_bulk: { action: 'acknowledge', processed: 2, changed: 0, queued: 0, skipped: 0, errors: 2 },
    })
    renderBar([])
    runForAll('Automatische Korrekturen bestätigen')
    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith({
        type: 'warning',
        title: '2 Werte konnten nicht verarbeitet werden.',
        duration: 0,
      }),
    )
    expect(mocks.addToast).toHaveBeenCalledTimes(1)
  })

  it('a running job survives the switch between the standalone and the embedded bar', async () => {
    let finished = false
    jobAnswer = () => (finished ? job() : job({ status: 'running', progress_current: 0 }))
    const { rerender, onDone } = renderBar([])
    applySuggestions()
    await screen.findByText('Werte werden verarbeitet …')

    // A row gets selected: the embedded bar takes over and is busy as well.
    rerender(['a1'], true)
    expect(screen.getByText('Wertprüfung der ausgewählten Aktivitäten')).toBeInTheDocument()
    expect(screen.getByText('Werte werden verarbeitet …')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Vorschläge übernehmen' })).toBeDisabled()

    // The selection is cleared again before the job ends.
    rerender([], false)
    expect(screen.getByText('Werte werden verarbeitet …')).toBeInTheDocument()
    finished = true
    await waitFor(
      () =>
        expect(mocks.addToast).toHaveBeenCalledWith({ type: 'success', title: '2 Werte verarbeitet', duration: 8000 }),
      { timeout: 4000 },
    )
    expect(mocks.addToast).toHaveBeenCalledTimes(1)
    expect(bulkCalls()).toHaveLength(1)
    expect(onDone).toHaveBeenCalledTimes(1)
    await waitFor(() => expect(screen.queryByText('Werte werden verarbeitet …')).not.toBeInTheDocument())
  })

  it('re-attaches on mount to a bulk job that is still running', async () => {
    activeJobs = [{ id: 'job-9', job_type: 'value_bulk', status: 'running' }]
    let finished = false
    jobAnswer = () => (finished ? job({ id: 'job-9' }) : job({ id: 'job-9', status: 'running', progress_current: 0 }))
    renderBar([])
    await screen.findByText('Werte werden verarbeitet …')
    expect(screen.getByRole('button', { name: 'Hinweise ignorieren' })).toBeDisabled()
    finished = true
    await waitFor(
      () =>
        expect(mocks.addToast).toHaveBeenCalledWith({ type: 'success', title: '2 Werte verarbeitet', duration: 8000 }),
      { timeout: 4000 },
    )
    expect(bulkCalls()).toHaveLength(0)
  })

  it('does not re-attach to a listed job that has already ended', async () => {
    activeJobs = [{ id: 'job-9', job_type: 'value_bulk', status: 'running' }]
    jobAnswer = job({ id: 'job-9' })
    const { qc } = renderBar([])
    await waitFor(() => expect(mocks.apiClient.mock.calls.some(([path]) => path === '/value-jobs/job-9')).toBe(true))
    // The job read is answered and handled; a bar that attached to it would
    // show the running state by now.
    await waitFor(() => expect(qc.isFetching()).toBe(0))
    for (let i = 0; i < 3; i++) {
      await act(async () => {
        await new Promise(resolve => setTimeout(resolve, 0))
      })
    }
    expect(screen.queryByText('Werte werden verarbeitet …')).not.toBeInTheDocument()
    expect(mocks.addToast).not.toHaveBeenCalled()
  })

  it('on 409 with the running job: follows it and reports its end', async () => {
    bulk = () => Promise.reject(new ApiError(409, 'conflict', { error_code: 'already_running', job_id: 'job-7' }))
    let finished = false
    jobAnswer = () => (finished ? job({ id: 'job-7' }) : job({ id: 'job-7', status: 'running' }))
    renderBar([])
    runForAll('Hinweise ignorieren')
    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith({
        type: 'info',
        title: 'Es läuft bereits ein Auftrag dieser Art.',
      }),
    )
    expect(await screen.findByText('Werte werden verarbeitet …')).toBeInTheDocument()
    finished = true
    await waitFor(
      () =>
        expect(mocks.addToast).toHaveBeenCalledWith({ type: 'success', title: '2 Werte verarbeitet', duration: 8000 }),
      { timeout: 4000 },
    )
  })

  it('a rate-limited start says to wait instead of reporting a data problem', async () => {
    bulk = () => Promise.reject(new ApiError(429, 'limited', { code: 'rate_limited' }))
    renderBar([])
    runForAll('Automatische Korrekturen bestätigen')
    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith({
        type: 'warning',
        title: 'Zu viele Anfragen in kurzer Zeit. Bitte warte einen Moment und versuche es dann erneut.',
      }),
    )
    expect(mocks.addToast).not.toHaveBeenCalledWith(expect.objectContaining({ type: 'error' }))
  })

  it('reports an already running bulk job on 409', async () => {
    bulk = () => Promise.reject(new ApiError(409, 'conflict'))
    renderBar([])
    runForAll('Automatische Korrekturen bestätigen')
    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith({
        type: 'info',
        title: 'Es läuft bereits ein Auftrag dieser Art.',
      }),
    )
  })
})
