import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { I18nextProvider } from 'react-i18next'
import { MemoryRouter, useLocation } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'

import type { Activity } from '@/api/types'
import type { ValueJob } from '@/api/valueCheck'
import { i18n } from '@/i18n/i18n'

const mocks = vi.hoisted(() => ({
  apiClient: vi.fn(),
  apiDownload: vi.fn(),
  apiFetch: vi.fn(),
  addToast: vi.fn(),
  triggerBlobDownload: vi.fn(),
}))

vi.mock('@/api/client', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/client')>()),
  apiClient: mocks.apiClient,
  apiDownload: mocks.apiDownload,
}))
vi.mock('@/lib/auth', async importOriginal => ({
  ...(await importOriginal<typeof import('@/lib/auth')>()),
  apiFetch: mocks.apiFetch,
}))
vi.mock('@/lib/utils', async importOriginal => ({
  ...(await importOriginal<typeof import('@/lib/utils')>()),
  triggerBlobDownload: mocks.triggerBlobDownload,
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

function LocationProbe() {
  return <div data-testid="activity-list-location">{useLocation().pathname}</div>
}

function renderPage(search: string) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={qc}>
      <I18nextProvider i18n={i18n}>
        <MemoryRouter initialEntries={[`/activities${search}`]}>
          <ActivitiesPage />
          <LocationProbe />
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
  sessionStorage.removeItem('skadia-activities-cursors')
  sessionStorage.removeItem('skadia-last-activity-id')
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

describe('ActivitiesPage table interactions', () => {
  it('expands disciplines and recording sources independently without reopening the parent activity', async () => {
    const multisport = { ...activity('act-multi', 'Synthetic multisport'), sport_type: 'multisport' }
    const grouped = { ...activity('act-grouped', 'Synthetic grouped ride'), recording_group_id: 'group-one' }
    mocks.apiClient.mockImplementation((path: string) => {
      if (path.startsWith('/activities?')) {
        return Promise.resolve({ activities: [multisport, grouped], next_cursor: null, total: 2 })
      }
      if (path === '/recording-groups/group-one') {
        return Promise.resolve({
          primary_activity_id: 'group-member',
          members: [
            {
              activity_id: 'group-member',
              recording_device_name: 'Synthetic recorder',
              distance_m: 2000,
            },
          ],
        })
      }
      return route(path)
    })
    mocks.apiFetch.mockImplementation((path: string) => {
      if (path === '/api/v1/activities/act-multi/children') {
        return Promise.resolve(Response.json({ children: [activity('act-child', 'Synthetic discipline')] }))
      }
      return Promise.resolve(Response.json([]))
    })
    renderPage('')
    await screen.findByText('Synthetic multisport')
    const location = screen.getByTestId('activity-list-location')
    expect(location.textContent).toBe('/activities')

    const expandDisciplines = screen.getByTitle(i18n.t('activities.row.showDisciplines'))
    fireEvent.click(expandDisciplines)
    await screen.findByText('Synthetic discipline')
    expect(location.textContent).toBe('/activities')
    expect(screen.queryByText('Synthetic recorder')).not.toBeInTheDocument()

    fireEvent.click(screen.getByTitle(i18n.t('activities.row.showRecordingGroup')))
    await screen.findByText('Synthetic recorder')
    expect(location.textContent).toBe('/activities')
    expect(screen.getByRole('link', { name: i18n.t('activities.recordingGroup.openGroupView') })).toHaveAttribute(
      'href',
      '/activities/group/group-one',
    )

    fireEvent.click(expandDisciplines)
    expect(screen.queryByText('Synthetic discipline')).not.toBeInTheDocument()
    expect(screen.getByText('Synthetic recorder')).toBeInTheDocument()
    fireEvent.click(expandDisciplines)
    expect(screen.getByText('Synthetic discipline')).toBeInTheDocument()
    expect(mocks.apiFetch.mock.calls.filter(([path]) => path === '/api/v1/activities/act-multi/children')).toHaveLength(
      1,
    )
  })
})

describe('ActivitiesPage list session', () => {
  function activityRequests() {
    return mocks.apiClient.mock.calls.flatMap(([path]) =>
      typeof path === 'string' && path.startsWith('/activities?')
        ? [new URLSearchParams(path.slice('/activities?'.length))]
        : [],
    )
  }

  it('uses the stored cursor and URL filter on the first fetch and debounces search changes', async () => {
    sessionStorage.setItem('skadia-activities-cursors', JSON.stringify([null, 'remembered-cursor']))
    renderPage('?page=2&q=synthetic')
    await screen.findByText('Synthetic ride one')
    expect(activityRequests()[0]?.get('cursor')).toBe('remembered-cursor')
    expect(activityRequests()[0]?.get('search')).toBe('synthetic')

    const search = screen.getByPlaceholderText(i18n.t('activities.search.placeholder'))
    fireEvent.change(search, { target: { value: 'r' } })
    fireEvent.change(search, { target: { value: 'ride' } })
    await waitFor(() => expect(activityRequests().at(-1)?.get('search')).toBe('ride'))
    expect(activityRequests().some(request => request.get('search') === 'r')).toBe(false)
  })

  it('uses the next-page cursor and clears the previous selection', async () => {
    mocks.apiClient.mockImplementation((path: string) => {
      if (path.startsWith('/activities?')) {
        const cursor = new URLSearchParams(path.slice('/activities?'.length)).get('cursor')
        return Promise.resolve(
          cursor === 'next-cursor'
            ? { activities: [activity('act-3', 'Synthetic ride three')], next_cursor: null, total: 3 }
            : { activities: ACTIVITIES, next_cursor: 'next-cursor', total: 3 },
        )
      }
      return route(path)
    })
    renderPage('')
    await screen.findByText('Synthetic ride one')
    selectRow('Synthetic ride one')
    expect(screen.getByText(i18n.t('activities.selectionBar.selected', { count: 1 }))).toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: new RegExp(i18n.t('activities.pagination.next')) }))
    await screen.findByText('Synthetic ride three')
    expect(activityRequests().at(-1)?.get('cursor')).toBe('next-cursor')
    expect(screen.queryByText(i18n.t('activities.selectionBar.selected', { count: 1 }))).not.toBeInTheDocument()
    expect(screen.getByRole('spinbutton')).toHaveValue(2)
  })
})

describe('ActivitiesPage selection downloads', () => {
  it('exports one selected activity in the requested format and several as one original ZIP', async () => {
    const blob = new Blob(['synthetic export'])
    mocks.apiDownload.mockResolvedValue({
      blob,
      filename: null,
      headers: new Headers({ 'X-Export-Skipped-Count': '1' }),
    })
    renderPage('')
    await screen.findByText('Synthetic ride one')
    selectRow('Synthetic ride one')

    fireEvent.click(screen.getByRole('button', { name: i18n.t('activities.export.download') }))
    fireEvent.click(
      screen.getByRole('button', { name: i18n.t('activityActions.export.exportAsCorrected', { format: 'GPX' }) }),
    )
    await waitFor(() => expect(mocks.triggerBlobDownload).toHaveBeenCalledWith(blob, 'activity.gpx'))
    expect(mocks.apiDownload).toHaveBeenLastCalledWith('/activities/act-1/export?format=gpx')
    expect(mocks.addToast).not.toHaveBeenCalled()

    selectRow('Synthetic ride two')
    fireEvent.click(screen.getByRole('button', { name: i18n.t('activities.export.download') }))
    await waitFor(() => expect(mocks.triggerBlobDownload).toHaveBeenCalledWith(blob, 'skadia-export.zip'))
    expect(mocks.apiDownload).toHaveBeenLastCalledWith('/activities/export-zip', {
      method: 'POST',
      body: { ids: ['act-1', 'act-2'], format: 'original' },
    })
    expect(mocks.addToast).toHaveBeenCalledWith({
      type: 'warning',
      title: i18n.t('activities.export.skippedWarning', { count: 1 }),
      duration: 0,
    })
  })
})
