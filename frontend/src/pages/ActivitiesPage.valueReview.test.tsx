import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { I18nextProvider } from 'react-i18next'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'

import type { Activity } from '@/api/types'
import type { ValueJob } from '@/api/valueCheck'
import { i18n } from '@/i18n/i18n'

const mocks = vi.hoisted(() => ({ apiClient: vi.fn(), apiFetch: vi.fn(), addToast: vi.fn() }))

vi.mock('@/api/client', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/client')>()),
  apiClient: mocks.apiClient,
}))
vi.mock('@/lib/auth', async importOriginal => ({
  ...(await importOriginal<typeof import('@/lib/auth')>()),
  apiFetch: mocks.apiFetch,
}))
vi.mock('@/lib/toast', () => ({
  useToast: () => ({ addToast: mocks.addToast, removeToast: vi.fn(), clearGroup: vi.fn() }),
}))
vi.mock('@/providers/UserProvider', () => ({
  useUser: () => ({ locale: 'de', units: 'metric' }),
}))

import ActivitiesPage from './ActivitiesPage'

// Synthetic fixtures.
function activity(id: string, title: string): Activity {
  return {
    id,
    user_id: 'user-1',
    title,
    sport_type: 'cycling',
    sub_type: null,
    is_electric: false,
    is_virtual: false,
    is_commute: false,
    is_indoor: false,
    exclude_from_heatmap: false,
    exclude_from_stats: false,
    started_at: '2026-01-02T08:00:00Z',
    elapsed_time_s: 3600,
    distance_m: 20000,
    elevation_gain_m: 200,
    elevation_loss_m: 200,
    tags: [],
    visibility: 'private',
    enrichment_status: 'complete',
    needs_classification: false,
    has_gps: true,
    created_at: '2026-01-02T12:00:00Z',
    updated_at: '2026-01-02T12:00:00Z',
  } as Activity
}

const ACTIVITIES = [activity('act-1', 'Synthetic ride one'), activity('act-2', 'Synthetic ride two')]

let jobDone: boolean

function bulkJob(): ValueJob {
  return {
    id: 'bulk-1',
    job_type: 'value_bulk',
    status: jobDone ? 'completed' : 'running',
    progress_current: jobDone ? 2 : 0,
    progress_total: 2,
    error: null,
    value_bulk: jobDone
      ? { action: 'acknowledge', processed: 2, changed: 2, queued: 0, skipped: 0, errors: 0 }
      : undefined,
  }
}

function route(path: string): Promise<unknown> {
  if (path.startsWith('/activities?')) {
    return Promise.resolve({ activities: ACTIVITIES, next_cursor: null, total: ACTIVITIES.length })
  }
  if (path === '/activities/value-decisions/bulk') return Promise.resolve({ job_id: 'bulk-1', activities: 2 })
  if (path === '/value-jobs/bulk-1') return Promise.resolve(bulkJob())
  if (path === '/jobs/active') return Promise.resolve({ jobs: [], pending_enrichments: 0 })
  // Filter options, badges and the like: empty answers.
  return Promise.resolve([])
}

function renderPage(search: string) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={qc}>
      <I18nextProvider i18n={i18n}>
        <MemoryRouter initialEntries={[`/activities${search}`]}>
          <ActivitiesPage />
        </MemoryRouter>
      </I18nextProvider>
    </QueryClientProvider>,
  )
}

const selectRow = (title: string) =>
  fireEvent.click(screen.getByRole('checkbox', { name: i18n.t('activities.row.selectActivity', { title }) }))

beforeEach(async () => {
  await i18n.changeLanguage('de')
  vi.clearAllMocks()
  jobDone = false
  mocks.apiClient.mockImplementation(route)
  mocks.apiFetch.mockImplementation(() => Promise.resolve(new Response('[]', { status: 200 })))
})

describe('ActivitiesPage value review bulk bar', () => {
  it('shows no bulk bar without the open-review filter', async () => {
    renderPage('')
    await screen.findByText('Synthetic ride one')
    expect(screen.queryByText('Alle offenen Einträge (alle Aktivitäten)')).not.toBeInTheDocument()
    selectRow('Synthetic ride one')
    expect(screen.queryByText('Wertprüfung der ausgewählten Aktivitäten')).not.toBeInTheDocument()
  })

  it('standalone without a selection, inside the selection bar with one, never both', async () => {
    renderPage('?value_review=open')
    await screen.findByText('Synthetic ride one')
    expect(screen.getByText('Alle offenen Einträge (alle Aktivitäten)')).toBeInTheDocument()
    expect(screen.queryByText('Wertprüfung der ausgewählten Aktivitäten')).not.toBeInTheDocument()

    selectRow('Synthetic ride one')
    expect(screen.queryByText('Alle offenen Einträge (alle Aktivitäten)')).not.toBeInTheDocument()
    expect(screen.getByText('Wertprüfung der ausgewählten Aktivitäten')).toBeInTheDocument()
    expect(screen.getAllByRole('button', { name: 'Automatische Korrekturen bestätigen' })).toHaveLength(1)
  })

  it('a job started without a selection survives selecting and clearing rows', async () => {
    renderPage('?value_review=open')
    await screen.findByText('Synthetic ride one')
    // Confirming every open entry asks first.
    fireEvent.click(screen.getByRole('button', { name: 'Automatische Korrekturen bestätigen' }))
    fireEvent.click(
      within(screen.getByRole('dialog')).getByRole('button', { name: 'Automatische Korrekturen bestätigen' }),
    )
    await screen.findByText('Werte werden verarbeitet …')

    // The embedded bar takes over the running job: busy, no second start.
    selectRow('Synthetic ride two')
    const embedded = screen.getByText('Wertprüfung der ausgewählten Aktivitäten').parentElement as HTMLElement
    expect(within(embedded).getByText('Werte werden verarbeitet …')).toBeInTheDocument()
    expect(within(embedded).getByRole('button', { name: 'Automatische Korrekturen bestätigen' })).toBeDisabled()

    // Back to the standalone bar; the job ends there with one report.
    selectRow('Synthetic ride two')
    expect(screen.getByText('Alle offenen Einträge (alle Aktivitäten)')).toBeInTheDocument()
    expect(screen.getByText('Werte werden verarbeitet …')).toBeInTheDocument()
    jobDone = true
    await waitFor(
      () =>
        expect(mocks.addToast).toHaveBeenCalledWith({ type: 'success', title: '2 Werte verarbeitet', duration: 8000 }),
      { timeout: 4000 },
    )
    expect(mocks.addToast).toHaveBeenCalledTimes(1)
    expect(mocks.apiClient.mock.calls.filter(([p]) => p === '/activities/value-decisions/bulk')).toHaveLength(1)
  })
})
