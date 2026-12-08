import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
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
let jobAnswer: ValueJob

function renderBar(selectedIds: string[], embedded = false) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const spy = vi.spyOn(qc, 'invalidateQueries')
  const onDone = vi.fn()
  render(
    <QueryClientProvider client={qc}>
      <I18nextProvider i18n={i18n}>
        <ValueReviewBulkBar selectedIds={selectedIds} embedded={embedded} onDone={onDone} />
      </I18nextProvider>
    </QueryClientProvider>,
  )
  return { spy, onDone }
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
  mocks.apiClient.mockImplementation((path: string) => {
    if (path === '/activities/value-decisions/bulk') return bulk()
    if (path.startsWith('/value-jobs/')) return Promise.resolve(jobAnswer)
    return Promise.reject(new Error(`unexpected ${path}`))
  })
})

describe('ValueReviewBulkBar', () => {
  it('without a selection: the three actions, all-open help texts and the account-wide scope', () => {
    renderBar([])
    // Confirming is the one filled (accent) action; the others are outlined.
    expect(
      screen.getByRole('button', {
        name: 'Automatische Korrekturen bestätigen',
      }),
    ).toHaveClass('bg-accent-DEFAULT')
    expect(screen.getByRole('button', { name: 'Vorschläge übernehmen' })).not.toHaveClass('bg-accent-DEFAULT')
    expect(screen.getByRole('button', { name: 'Hinweise ignorieren' })).not.toHaveClass('bg-accent-DEFAULT')
    expect(screen.getByText(/Bestätigt alle offenen automatischen Korrekturen/)).toBeInTheDocument()
    expect(screen.getByText(/Übernimmt den Vorschlag aller offenen Hinweise/)).toBeInTheDocument()
    expect(screen.getByText(/Behält bei allen offenen Hinweisen den importierten Wert/)).toBeInTheDocument()
    expect(screen.getByText('Alle offenen Einträge (alle Aktivitäten)')).toBeInTheDocument()
    expect(screen.getByText(/die übrigen Listenfilter werden nicht berücksichtigt/)).toBeInTheDocument()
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
    fireEvent.click(screen.getByRole('button', { name: 'Vorschläge übernehmen' }))

    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith({
        type: 'success',
        title: '2 Werte verarbeitet',
      }),
    )
    expect(bulkCalls()[0][1]).toEqual({
      method: 'POST',
      body: { action: 'apply_suggested', activity_ids: ['a1', 'a2'] },
    })
    const keys = spy.mock.calls.map(c => (c[0] as { queryKey: string[] }).queryKey[0])
    expect(keys).toEqual(expect.arrayContaining(['activities', 'analytics', 'gear']))
    expect(onDone).toHaveBeenCalled()
  })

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
    fireEvent.click(screen.getByRole('button', { name: 'Hinweise ignorieren' }))

    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith({
        type: 'success',
        title: '1 Wert verarbeitet (3 übersprungen)',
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
    fireEvent.click(
      screen.getByRole('button', {
        name: 'Automatische Korrekturen bestätigen',
      }),
    )
    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith({
        type: 'info',
        title: 'Es gibt nichts zu verarbeiten.',
      }),
    )
  })

  it('reports an already running bulk job on 409', async () => {
    bulk = () => Promise.reject(new ApiError(409, 'conflict'))
    renderBar([])
    fireEvent.click(
      screen.getByRole('button', {
        name: 'Automatische Korrekturen bestätigen',
      }),
    )
    await waitFor(() =>
      expect(mocks.addToast).toHaveBeenCalledWith({
        type: 'info',
        title: 'Es läuft bereits ein Auftrag dieser Art.',
      }),
    )
  })
})
