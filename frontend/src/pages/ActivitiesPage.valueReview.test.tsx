import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { I18nextProvider } from 'react-i18next'
import { MemoryRouter, useLocation, useNavigate } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { filtersToApiParams, paramsToFilters } from '@/components/ActivityFilters'
import type { ActivitiesResponse, Activity } from '@/api/types'
import type { ValueJob } from '@/api/valueCheck'
import { i18n } from '@/i18n/i18n'

const mocks = vi.hoisted(() => ({
  currentUserId: vi.fn<() => string>(),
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
  useCurrentUserId: mocks.currentUserId,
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
const CURSOR_KEY = 'skadia-activities-cursors:user-1'
const LAST_ACTIVITY_KEY = 'skadia-last-activity-id:user-1'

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
  if (path.startsWith('/fusion-queue')) return Promise.resolve({ cases: [], total: 0, computing: false })
  // Filter options, badges and the like: empty answers.
  return Promise.resolve([])
}

function LocationProbe() {
  const location = useLocation()
  const navigate = useNavigate()
  return (
    <>
      <div data-testid="activity-list-location">{location.pathname}</div>
      <output data-testid="location">{location.pathname + location.search}</output>
      <button onClick={() => navigate('/activities?q=other&page=3&include_tags=new-tag&note=new&note=again')}>
        Synthetic navigation
      </button>
      <button onClick={() => navigate(-1)}>Synthetic back</button>
      <button onClick={() => navigate(1)}>Synthetic forward</button>
    </>
  )
}

function renderPage(search: string, strict = false) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const page = () => (
    <QueryClientProvider client={qc}>
      <I18nextProvider i18n={i18n}>
        <MemoryRouter initialEntries={[`/activities${search}`]}>
          <ActivitiesPage />
          <LocationProbe />
        </MemoryRouter>
      </I18nextProvider>
    </QueryClientProvider>
  )
  const view = render(page(), { reactStrictMode: strict })
  return { ...view, qc, rerenderPage: () => view.rerender(page()) }
}

const selectRow = (title: string) =>
  fireEvent.click(screen.getByRole('checkbox', { name: i18n.t('activities.row.selectActivity', { title }) }))

beforeEach(async () => {
  await i18n.changeLanguage('de')
  vi.clearAllMocks()
  jobDone = false
  sessionStorage.clear()
  mocks.currentUserId.mockReturnValue('user-1')
  mocks.apiClient.mockImplementation(route)
  mocks.apiFetch.mockImplementation(() => Promise.resolve(new Response('[]', { status: 200 })))
})

afterEach(() => vi.unstubAllGlobals())

it.each([true, false])(
  'explains only selected fusions (%s) and refreshes details outside the selection',
  async selected => {
    const merged = {
      ...activity('merged', 'Combined trip'),
      fusion_memberships: [{ field_key: 'gps', source_id: 'source' }],
    }
    mocks.apiClient.mockImplementation((path: string) => {
      if (path.startsWith('/activities?'))
        return Promise.resolve({ activities: [...ACTIVITIES, merged], next_cursor: null, total: 3 })
      if (path === '/activities/group') return Promise.resolve({ id: 'parent' })
      return route(path)
    })
    const { qc } = renderPage('')
    qc.setQueryData(['activity', 'source'], { id: 'source' })
    await screen.findByText('Synthetic ride one')
    selectRow('Synthetic ride one')
    selectRow(selected ? 'Combined trip' : 'Synthetic ride two')
    fireEvent.click(screen.getByRole('button', { name: i18n.t('activities.selectionBar.group') }))
    const dialog = within(screen.getByRole('dialog'))
    expect(dialog.queryAllByText(i18n.t('activities.groupModal.fusion'))).toHaveLength(selected ? 1 : 0)
    fireEvent.click(dialog.getByRole('button', { name: i18n.t('activities.groupModal.create') }))
    await waitFor(() => expect(screen.getByTestId('activity-list-location')).toHaveTextContent('/activities/parent'))
    expect(qc.getQueryState(['activity', 'source'])?.isInvalidated).toBe(true)
  },
)

it.each([
  ['a fusion result', { fusion_memberships: [{ field_key: 'gps', source_id: 'source' }] }, true],
  ['a multisport activity', { sport_type: 'multisport' }, true],
  ['no originals', {}, false],
])('asks about the originals of a selection with %s', async (_, fields, asks) => {
  const third = { ...activity('third', 'Synthetic third trip'), ...fields }
  mocks.apiClient.mockImplementation((path: string) =>
    path.startsWith('/activities?')
      ? Promise.resolve({ activities: [...ACTIVITIES, third], next_cursor: null, total: 3 })
      : route(path),
  )
  renderPage('')
  await screen.findByText('Synthetic ride one')
  selectRow('Synthetic ride one')
  selectRow('Synthetic third trip')
  fireEvent.click(screen.getByRole('button', { name: i18n.t('activities.selectionBar.delete') }))
  const question = within(screen.getByRole('dialog')).queryByText(
    i18n.t('activities.deleteConfirm.sourcesQuestionBulk'),
  )
  expect(question !== null).toBe(asks)
})

it('asks about the originals of a selected fusion result that a reload moved off the page', async () => {
  const merged = {
    ...activity('merged', 'Combined trip'),
    fusion_memberships: [{ field_key: 'gps', source_id: 'source' }],
  }
  let page = [...ACTIVITIES, merged]
  mocks.apiClient.mockImplementation((path: string) =>
    path.startsWith('/activities?') ? Promise.resolve({ activities: page, next_cursor: null, total: 4 }) : route(path),
  )
  const { qc } = renderPage('')
  await screen.findByText('Combined trip')
  selectRow('Synthetic ride one')
  selectRow('Combined trip')
  page = [activity('new', 'Synthetic new ride'), ...ACTIVITIES]
  await act(() => qc.invalidateQueries({ queryKey: ['activities'] }))
  await screen.findByText('Synthetic new ride')
  expect(screen.queryByText('Combined trip')).not.toBeInTheDocument()

  fireEvent.click(screen.getByRole('button', { name: i18n.t('activities.selectionBar.delete') }))

  expect(
    within(screen.getByRole('dialog')).getByText(i18n.t('activities.deleteConfirm.sourcesQuestionBulk')),
  ).toBeInTheDocument()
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
      if (path === '/activities/act-multi/children') {
        return Promise.resolve({ children: [activity('act-child', 'Synthetic discipline')] })
      }
      return route(path)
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
    expect(mocks.apiClient.mock.calls.filter(([path]) => path === '/activities/act-multi/children')).toHaveLength(1)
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

  function saveCursorSession(key = CURSOR_KEY, cursor = 'remembered-cursor', search = 'q=synthetic&gps=true') {
    const filterKey = JSON.stringify(filtersToApiParams(paramsToFilters(new URLSearchParams(search))))
    sessionStorage.setItem(
      key,
      JSON.stringify({
        version: 1,
        context: JSON.stringify([filterKey, 20, 'started_at', 'desc', '']),
        cursors: [null, cursor],
      }),
    )
  }

  function currentParams() {
    return new URL(screen.getByTestId('location').textContent!, 'https://example.test').searchParams
  }

  function mockCursorPages() {
    mocks.apiClient.mockImplementation((path: string) => {
      if (path.startsWith('/activities?')) {
        const cursor = new URLSearchParams(path.slice('/activities?'.length)).get('cursor')
        return Promise.resolve(
          cursor === 'remembered-cursor'
            ? { activities: [activity('act-3', 'Synthetic ride three')], next_cursor: null, total: 40 }
            : { activities: ACTIVITIES, next_cursor: 'remembered-cursor', total: 40 },
        )
      }
      return route(path)
    })
  }

  it.each(['sort', 'direction', 'size', 'filter', 'date'])(
    'rebuilds URL-page cursors after the saved %s context changes on remount',
    async context => {
      mockCursorPages()
      const view = renderPage(context === 'filter' ? '?q=before' : '?q=synthetic')
      await screen.findByText('Synthetic ride one')
      if (context === 'sort') {
        fireEvent.click(screen.getByRole('columnheader', { name: i18n.t('activities.table.distance') }))
      } else if (context === 'direction') {
        fireEvent.click(screen.getByRole('columnheader', { name: i18n.t('activities.table.date') }))
      } else if (context === 'size') {
        fireEvent.click(screen.getByRole('button', { name: '50' }))
      } else if (context === 'date') {
        fireEvent.change(screen.getByLabelText(i18n.t('activities.dateJump.label')), {
          target: { value: '2025-01-02' },
        })
      }
      fireEvent.click(screen.getByRole('button', { name: new RegExp(i18n.t('activities.pagination.next')) }))
      await screen.findByText('Synthetic ride three')
      expect(currentParams().get('page')).toBe('2')
      view.unmount()
      mocks.apiClient.mockClear()
      renderPage('?page=2&q=synthetic')
      await screen.findByText('Synthetic ride three')
      expect(activityRequests()[0]?.get('cursor')).toBeNull()
      expect(activityRequests()[0]?.get('sort_by')).toBe('started_at')
      expect(activityRequests()[0]?.get('limit')).toBe('20')
      expect(screen.getByLabelText(i18n.t('activities.dateJump.label'))).toHaveValue('')
      expect(screen.getByRole('spinbutton')).toHaveValue(2)
    },
  )

  it('reuses the persisted cursor without refetching earlier pages for an unchanged list', async () => {
    mockCursorPages()
    const view = renderPage('?q=synthetic')
    await screen.findByText('Synthetic ride one')
    fireEvent.click(screen.getByRole('button', { name: new RegExp(i18n.t('activities.pagination.next')) }))
    await screen.findByText('Synthetic ride three')
    view.unmount()
    mocks.apiClient.mockClear()
    renderPage('?page=2&q=synthetic')
    await screen.findByText('Synthetic ride three')
    expect(activityRequests()).toHaveLength(1)
    expect(activityRequests()[0]?.get('cursor')).toBe('remembered-cursor')
    expect(screen.getByRole('spinbutton')).toHaveValue(2)
  })

  it.each(['changed', 'terminal', 'unchanged'] as const)(
    'reconciles a %s successor from a fresh page after a real remount',
    async successor => {
      let remounted = false
      mocks.apiClient.mockImplementation((path: string) => {
        if (!path.startsWith('/activities?')) return route(path)
        const cursor = new URLSearchParams(path.slice('/activities?'.length)).get('cursor')
        if (cursor === 'old-second') {
          return Promise.resolve({
            activities: [activity('second', 'Synthetic second page')],
            next_cursor: 'old-third',
            total: 60,
          })
        }
        if (cursor === 'old-third' || cursor === 'fresh-second') {
          return Promise.resolve({
            activities: [activity('last', 'Synthetic last page')],
            next_cursor: null,
            total: 60,
          })
        }
        const nextCursor =
          !remounted || successor === 'unchanged' ? 'old-second' : successor === 'changed' ? 'fresh-second' : null
        return Promise.resolve({
          activities: [activity('first', remounted ? 'Synthetic refreshed page' : 'Synthetic first page')],
          next_cursor: nextCursor,
          total: nextCursor ? 60 : 1,
        })
      })
      const view = renderPage('?q=synthetic')
      await screen.findByText('Synthetic first page')
      fireEvent.click(screen.getByRole('button', { name: new RegExp(i18n.t('activities.pagination.next')) }))
      await screen.findByText('Synthetic second page')
      fireEvent.click(screen.getByRole('button', { name: new RegExp(i18n.t('activities.pagination.next')) }))
      await screen.findByText('Synthetic last page')
      await waitFor(() =>
        expect(JSON.parse(sessionStorage.getItem(CURSOR_KEY)!).cursors).toEqual([null, 'old-second', 'old-third']),
      )
      view.unmount()
      remounted = true
      mocks.apiClient.mockClear()
      renderPage('?q=synthetic')
      await screen.findByText('Synthetic refreshed page')
      const expectedChain =
        successor === 'terminal'
          ? [null]
          : successor === 'changed'
            ? [null, 'fresh-second']
            : [null, 'old-second', 'old-third']
      await waitFor(() => expect(JSON.parse(sessionStorage.getItem(CURSOR_KEY)!).cursors).toEqual(expectedChain))
      const next = screen.getByRole('button', { name: new RegExp(i18n.t('activities.pagination.next')) })
      if (successor === 'terminal') {
        expect(next).toBeDisabled()
        expect(activityRequests()).toHaveLength(1)
      } else {
        fireEvent.click(next)
        await screen.findByText(successor === 'changed' ? 'Synthetic last page' : 'Synthetic second page')
        expect(activityRequests().at(-1)?.get('cursor')).toBe(successor === 'changed' ? 'fresh-second' : 'old-second')
      }
    },
  )

  it.each(['changed', 'terminal', 'unchanged'] as const)(
    'handles a pending restored-chain jump when the first page returns a %s successor',
    async successor => {
      let remounted = false
      let resolveFirst!: (response: ActivitiesResponse) => void
      let resolveThird!: (response: ActivitiesResponse) => void
      const firstPending = new Promise<ActivitiesResponse>(resolve => {
        resolveFirst = resolve
      })
      const thirdPending = new Promise<ActivitiesResponse>(resolve => {
        resolveThird = resolve
      })
      const first = activity('first', 'Synthetic first page')
      const refreshed = activity('refreshed', 'Synthetic refreshed page')
      const second = activity('second', 'Synthetic second page')
      const freshSecond = activity('fresh-second', 'Synthetic fresh second page')
      const third = activity('third', 'Synthetic third page')
      const fourth = activity('fourth', 'Synthetic fourth page')
      const next = () => screen.getByRole('button', { name: new RegExp(i18n.t('activities.pagination.next')) })
      const chain = () => JSON.parse(sessionStorage.getItem(CURSOR_KEY)!).cursors
      mocks.apiClient.mockImplementation((path: string) => {
        if (!path.startsWith('/activities?')) return route(path)
        const cursor = new URLSearchParams(path.slice('/activities?'.length)).get('cursor')
        if (cursor === 'old-second')
          return Promise.resolve({ activities: [second], next_cursor: 'old-third', total: 80 })
        if (cursor === 'old-third') {
          return remounted ? thirdPending : Promise.resolve({ activities: [third], next_cursor: null, total: 80 })
        }
        if (cursor === 'fresh-second')
          return Promise.resolve({ activities: [freshSecond], next_cursor: null, total: 40 })
        if (cursor === 'old-fourth') return Promise.resolve({ activities: [fourth], next_cursor: null, total: 80 })
        return remounted ? firstPending : Promise.resolve({ activities: [first], next_cursor: 'old-second', total: 80 })
      })
      const view = renderPage('?q=synthetic')
      await screen.findByText(first.title!)
      fireEvent.click(next())
      await screen.findByText(second.title!)
      fireEvent.click(next())
      await screen.findByText(third.title!)
      await waitFor(() => expect(chain()).toEqual([null, 'old-second', 'old-third']))
      view.unmount()

      remounted = true
      mocks.apiClient.mockClear()
      renderPage('?q=synthetic')
      const input = screen.getByRole('spinbutton')
      expect(input).toHaveAttribute('max', '3')
      fireEvent.change(input, { target: { value: '4' } })
      fireEvent.keyDown(input, { key: 'Enter' })
      await waitFor(() => expect(activityRequests().map(request => request.get('cursor'))).toEqual([null, 'old-third']))
      expect(input).toBeDisabled()

      const firstSuccessor = successor === 'changed' ? 'fresh-second' : successor === 'terminal' ? null : 'old-second'
      await act(async () => {
        resolveFirst({ activities: [refreshed], next_cursor: firstSuccessor, total: firstSuccessor ? 80 : 1 })
      })
      await screen.findByText(refreshed.title!)
      const authoritativeChain =
        successor === 'changed'
          ? [null, 'fresh-second']
          : successor === 'terminal'
            ? [null]
            : [null, 'old-second', 'old-third']
      await waitFor(() => expect(chain()).toEqual(authoritativeChain))
      await act(async () => {
        resolveThird({ activities: [third], next_cursor: 'old-fourth', total: 80 })
      })
      await waitFor(() => expect(input).toBeEnabled())

      if (successor === 'unchanged') {
        await screen.findByText(fourth.title!)
        expect(input).toHaveValue(4)
        expect(chain()).toEqual([...authoritativeChain, 'old-fourth'])
      } else {
        expect(chain()).toEqual(authoritativeChain)
        expect(input).toHaveValue(1)
        expect(currentParams().get('page')).toBeNull()
        expect(activityRequests().some(request => request.get('cursor') === 'old-fourth')).toBe(false)
        if (successor === 'changed') {
          expect(next()).toBeEnabled()
          fireEvent.click(next())
          await screen.findByText(freshSecond.title!)
          expect(activityRequests().at(-1)?.get('cursor')).toBe('fresh-second')
        } else {
          expect(next()).toBeDisabled()
        }
      }
    },
  )

  it('does not truncate a restored chain while the current page is placeholder data', async () => {
    mockCursorPages()
    const first = renderPage('?q=synthetic')
    await screen.findByText('Synthetic ride one')
    fireEvent.click(screen.getByRole('button', { name: new RegExp(i18n.t('activities.pagination.next')) }))
    await screen.findByText('Synthetic ride three')
    first.unmount()
    let resolvePage!: (response: ActivitiesResponse) => void
    const pending = new Promise<ActivitiesResponse>(resolve => {
      resolvePage = resolve
    })
    mocks.apiClient.mockImplementation((path: string) => {
      if (!path.startsWith('/activities?')) return route(path)
      const cursor = new URLSearchParams(path.slice('/activities?'.length)).get('cursor')
      return cursor === 'remembered-cursor'
        ? pending
        : Promise.resolve({ activities: ACTIVITIES, next_cursor: 'remembered-cursor', total: 40 })
    })
    renderPage('?q=synthetic')
    await screen.findByText('Synthetic ride one')
    fireEvent.click(screen.getByRole('button', { name: new RegExp(i18n.t('activities.pagination.next')) }))
    expect(screen.getByRole('spinbutton')).toHaveValue(2)
    expect(JSON.parse(sessionStorage.getItem(CURSOR_KEY)!).cursors).toEqual([null, 'remembered-cursor'])
    await act(async () => {
      resolvePage({ activities: [activity('end', 'Synthetic resolved page')], next_cursor: null, total: 40 })
    })
    await screen.findByText('Synthetic resolved page')
    await waitFor(() =>
      expect(JSON.parse(sessionStorage.getItem(CURSOR_KEY)!).cursors).toEqual([null, 'remembered-cursor']),
    )
    expect(screen.getByRole('button', { name: new RegExp(i18n.t('activities.pagination.next')) })).toBeDisabled()
  })

  it('does not persist a delayed old-filter jump under the new filter context', async () => {
    let resolveOld!: (response: ActivitiesResponse) => void
    const pending = new Promise<ActivitiesResponse>(resolve => {
      resolveOld = resolve
    })
    mocks.apiClient.mockImplementation((path: string) => {
      if (!path.startsWith('/activities?')) return route(path)
      const params = new URLSearchParams(path.slice('/activities?'.length))
      if (params.get('search') === 'after') {
        return Promise.resolve({
          activities: [activity('after', 'Synthetic after filter')],
          next_cursor: null,
          total: 1,
        })
      }
      if (params.get('cursor') === 'old-second') return pending
      return Promise.resolve({ activities: ACTIVITIES, next_cursor: 'old-second', total: 60 })
    })
    const view = renderPage('?page=3&q=before')
    await waitFor(() => expect(activityRequests().some(request => request.get('cursor') === 'old-second')).toBe(true))
    fireEvent.change(screen.getByPlaceholderText(i18n.t('activities.search.placeholder')), {
      target: { value: 'after' },
    })
    await screen.findByText('Synthetic after filter')
    await act(async () => {
      resolveOld({ activities: [activity('old', 'Synthetic old page')], next_cursor: 'old-third', total: 60 })
    })
    await waitFor(() => {
      expect(screen.getByRole('spinbutton')).toHaveValue(1)
      expect(JSON.parse(sessionStorage.getItem(CURSOR_KEY)!).cursors).toEqual([null])
    })
    view.unmount()
    mocks.apiClient.mockClear()
    renderPage('?page=2&q=after')
    await screen.findByText('Synthetic after filter')
    expect(activityRequests()[0]?.get('cursor')).toBeNull()
    expect(activityRequests().some(request => request.get('cursor')?.startsWith('old-'))).toBe(false)
  })

  it('restores a signed-in user’s own page and last-visit marker independently of another user’s preferences', async () => {
    mockCursorPages()
    saveCursorSession()
    sessionStorage.setItem(LAST_ACTIVITY_KEY, 'act-3')
    const alice = renderPage('?page=2&q=synthetic&gps=true')
    const alicePage = await screen.findByText('Synthetic ride three')
    expect(activityRequests()).toHaveLength(1)
    expect(activityRequests()[0]?.get('cursor')).toBe('remembered-cursor')
    expect(alicePage.closest('tr')).toHaveClass('ring-inset')
    alice.unmount()

    mocks.currentUserId.mockReturnValue('user-2')
    mocks.apiClient.mockClear()
    renderPage('?page=2&q=synthetic&gps=true')
    const bobPage = await screen.findByText('Synthetic ride three')
    expect(activityRequests()[0]?.get('cursor')).toBeNull()
    expect(bobPage.closest('tr')).not.toHaveClass('ring-inset')
    expect(sessionStorage.getItem(LAST_ACTIVITY_KEY)).toBe('act-3')
    expect(sessionStorage.getItem('skadia-last-activity-id:user-2')).toBeNull()
  })

  it('reinitializes the mounted list when its signed-in preference owner changes', async () => {
    mocks.apiClient.mockImplementation((path: string) => {
      if (!path.startsWith('/activities?')) return route(path)
      const cursor = new URLSearchParams(path.slice('/activities?'.length)).get('cursor')
      if (cursor === 'different-cursor') {
        return Promise.resolve({
          activities: [activity('act-4', 'Synthetic other preference page')],
          next_cursor: null,
          total: 40,
        })
      }
      if (cursor === 'remembered-cursor') {
        return Promise.resolve({
          activities: [activity('act-3', 'Synthetic preferred page')],
          next_cursor: null,
          total: 40,
        })
      }
      return Promise.resolve({ activities: ACTIVITIES, next_cursor: 'remembered-cursor', total: 40 })
    })
    saveCursorSession()
    saveCursorSession('skadia-activities-cursors:user-2', 'different-cursor')
    sessionStorage.setItem('skadia-last-activity-id:user-2', 'act-4')
    const view = renderPage('?page=2&q=synthetic&gps=true')
    await screen.findByText('Synthetic preferred page')

    mocks.currentUserId.mockReturnValue('user-2')
    view.rerenderPage()
    const page = await screen.findByText('Synthetic other preference page')
    expect(page.closest('tr')).toHaveClass('ring-inset')
    expect(screen.getByRole('spinbutton')).toHaveValue(2)
    expect(currentParams().get('page')).toBe('2')
  })

  it('ignores legacy unowned preferences without migrating them', async () => {
    mockCursorPages()
    saveCursorSession('skadia-activities-cursors')
    sessionStorage.setItem('skadia-last-activity-id', 'act-3')
    renderPage('?page=2&q=synthetic&gps=true')
    const page = await screen.findByText('Synthetic ride three')
    expect(activityRequests()[0]?.get('cursor')).toBeNull()
    expect(page.closest('tr')).not.toHaveClass('ring-inset')
    expect(sessionStorage.getItem(LAST_ACTIVITY_KEY)).toBeNull()
  })

  it.each(['anon', ''])('keeps preferences in memory without a known signed-in identity (%j)', async id => {
    mocks.currentUserId.mockReturnValue(id)
    mockCursorPages()
    renderPage('?q=synthetic')
    await screen.findByText('Synthetic ride one')
    fireEvent.click(screen.getByRole('button', { name: new RegExp(i18n.t('activities.pagination.next')) }))
    const visited = await screen.findByText('Synthetic ride three')
    fireEvent.click(visited)
    expect(visited.closest('tr')).toHaveClass('ring-inset')
    expect(sessionStorage.length).toBe(0)
  })

  it('rebuilds legacy cursor chains whose list context is unknown', async () => {
    mockCursorPages()
    sessionStorage.setItem(CURSOR_KEY, JSON.stringify([null, 'remembered-cursor']))
    renderPage('?page=2&q=synthetic')
    await screen.findByText('Synthetic ride three')
    expect(activityRequests()[0]?.get('cursor')).toBeNull()
    expect(screen.getByRole('spinbutton')).toHaveValue(2)
  })

  it.each([false, true])('keeps the restored page, cursor chain and last activity (strict=%s)', async strict => {
    mockCursorPages()
    saveCursorSession()
    sessionStorage.setItem(LAST_ACTIVITY_KEY, 'act-3')
    renderPage('?page=2&q=synthetic&gps=true', strict)

    await screen.findByText('Synthetic ride three')
    expect(screen.queryByText('Synthetic ride one')).not.toBeInTheDocument()
    expect(screen.getByRole('spinbutton')).toHaveValue(2)
    expect(currentParams().get('page')).toBe('2')
    expect(currentParams().get('q')).toBe('synthetic')
    expect(currentParams().get('gps')).toBe('true')
    expect(activityRequests()).toHaveLength(1)
    expect(activityRequests()[0]?.get('cursor')).toBe('remembered-cursor')
    expect(activityRequests()[0]?.get('search')).toBe('synthetic')
    expect(activityRequests()[0]?.get('has_gps')).toBe('true')
    expect(JSON.parse(sessionStorage.getItem(CURSOR_KEY)!).cursors).toEqual([null, 'remembered-cursor'])
    expect(sessionStorage.getItem(LAST_ACTIVITY_KEY)).toBe('act-3')
  })

  it.each([false, true])(
    'resets the restored page and selection only when the debounced search changes (strict=%s)',
    async strict => {
      saveCursorSession()
      sessionStorage.setItem(LAST_ACTIVITY_KEY, 'act-1')
      renderPage('?page=2&q=synthetic&gps=true', strict)
      await screen.findByText('Synthetic ride one')
      selectRow('Synthetic ride one')

      const search = screen.getByPlaceholderText(i18n.t('activities.search.placeholder'))
      fireEvent.change(search, { target: { value: 'r' } })
      fireEvent.change(search, { target: { value: 'ride' } })
      expect(screen.getByRole('spinbutton')).toHaveValue(2)
      expect(currentParams().get('page')).toBe('2')
      expect(currentParams().get('q')).toBe('synthetic')
      expect(screen.getByText(i18n.t('activities.selectionBar.selected', { count: 1 }))).toBeInTheDocument()

      await waitFor(() => {
        expect(activityRequests().at(-1)?.get('search')).toBe('ride')
        expect(activityRequests().at(-1)?.get('cursor')).toBeNull()
      })
      expect(activityRequests().some(request => request.get('search') === 'r')).toBe(false)
      expect(screen.getByRole('spinbutton')).toHaveValue(1)
      await waitFor(() => expect(currentParams().get('page')).toBeNull())
      expect(currentParams().get('q')).toBe('ride')
      expect(currentParams().get('gps')).toBe('true')
      expect(screen.queryByText(i18n.t('activities.selectionBar.selected', { count: 1 }))).not.toBeInTheDocument()
      expect(JSON.parse(sessionStorage.getItem(CURSOR_KEY)!).cursors).toEqual([null])
      expect(sessionStorage.getItem(LAST_ACTIVITY_KEY)).toBeNull()
    },
  )

  it('resets the restored page and selection when a non-search filter is removed', async () => {
    saveCursorSession()
    renderPage('?page=2&q=synthetic&gps=true')
    await screen.findByText('Synthetic ride one')
    expect(screen.getByRole('spinbutton')).toHaveValue(2)
    selectRow('Synthetic ride one')

    fireEvent.click(
      screen.getByRole('button', {
        name: i18n.t('activityOperations.filters.removeFilter', {
          label: i18n.t('activityOperations.filters.withGps'),
        }),
      }),
    )
    await waitFor(() => {
      expect(activityRequests().at(-1)?.get('cursor')).toBeNull()
      expect(activityRequests().at(-1)?.get('has_gps')).toBeNull()
    })
    expect(screen.getByRole('spinbutton')).toHaveValue(1)
    expect(currentParams().get('page')).toBeNull()
    expect(currentParams().get('q')).toBe('synthetic')
    expect(screen.queryByText(i18n.t('activities.selectionBar.selected', { count: 1 }))).not.toBeInTheDocument()
    expect(JSON.parse(sessionStorage.getItem(CURSOR_KEY)!).cursors).toEqual([null])
  })

  function enableInfiniteMode() {
    vi.stubGlobal(
      'IntersectionObserver',
      class {
        observe() {}
        disconnect() {}
      },
    )
    fireEvent.click(screen.getByTitle(i18n.t('activities.pageSize.infinite')))
  }

  const firstPageModes = [
    { mode: 'page one', strict: false, infinite: false },
    { mode: 'infinite StrictMode', strict: true, infinite: true },
  ]

  it.each(firstPageModes)(
    'publishes a removed filter without a page transition ($mode)',
    async ({ strict, infinite }) => {
      renderPage('?q=synthetic&gps=true', strict)
      await screen.findByText('Synthetic ride one')
      if (infinite) enableInfiniteMode()
      await waitFor(() => expect(activityRequests().at(-1)?.get('has_gps')).toBe('true'))
      fireEvent.click(
        screen.getByRole('button', {
          name: i18n.t('activityOperations.filters.removeFilter', {
            label: i18n.t('activityOperations.filters.withGps'),
          }),
        }),
      )
      await waitFor(() => {
        expect(activityRequests().at(-1)?.get('has_gps')).toBeNull()
        expect(currentParams().get('gps')).toBeNull()
      })
      expect(currentParams().get('q')).toBe('synthetic')
      expect(currentParams().get('page')).toBeNull()
    },
  )

  it.each(firstPageModes)(
    'publishes debounced search without a page transition ($mode)',
    async ({ strict, infinite }) => {
      renderPage('?q=synthetic&gps=true', strict)
      await screen.findByText('Synthetic ride one')
      if (infinite) enableInfiniteMode()
      fireEvent.change(screen.getByPlaceholderText(i18n.t('activities.search.placeholder')), {
        target: { value: 'ride' },
      })
      expect(currentParams().get('q')).toBe('synthetic')
      await waitFor(() => {
        expect(activityRequests().at(-1)?.get('search')).toBe('ride')
        expect(currentParams().get('q')).toBe('ride')
      })
      expect(currentParams().get('gps')).toBe('true')
      expect(currentParams().get('page')).toBeNull()
    },
  )

  const rawFilters =
    'include_tags=tag-one&exclude_tags=tag-two&include_gear=gear-one&exclude_gear=gear-two&' +
    'include_devices=device-one&exclude_devices=device-two&note=first&note=second'

  function expectRawFilters() {
    const params = currentParams()
    for (const [key, value] of new URLSearchParams(rawFilters)) {
      expect(params.getAll(key)).toContain(value)
    }
    expect(params.getAll('note')).toEqual(['first', 'second'])
  }

  it.each([false, true])('preserves URL-only IDs and repeated parameters when paging (strict=%s)', async strict => {
    mockCursorPages()
    renderPage(`?q=synthetic&gps=true&${rawFilters}`, strict)
    await screen.findByText('Synthetic ride one')
    expectRawFilters()
    expect(activityRequests()[0]?.get('search')).toBe('synthetic')
    expect(activityRequests()[0]?.get('has_gps')).toBe('true')

    fireEvent.click(screen.getByRole('button', { name: new RegExp(i18n.t('activities.pagination.next')) }))
    await screen.findByText('Synthetic ride three')
    expect(currentParams().get('page')).toBe('2')
    expectRawFilters()
    expect(activityRequests().at(-1)?.get('cursor')).toBe('remembered-cursor')
  })

  it.each([false, true])(
    'preserves URL-only values while restoring a shared page without cursors (strict=%s)',
    async strict => {
      mockCursorPages()
      renderPage(`?page=2&q=synthetic&${rawFilters}`, strict)
      await screen.findByText('Synthetic ride three')
      await waitFor(() => expect(currentParams().get('page')).toBe('2'))
      expectRawFilters()
      expect(screen.getByRole('spinbutton')).toHaveValue(2)
      expect(activityRequests()[0]?.get('cursor')).toBeNull()
      expect(activityRequests().at(-1)?.get('cursor')).toBe('remembered-cursor')
    },
  )

  it('restores a later page of a list filtered by a tag from the saved cursors', async () => {
    const search = 'include_tags=00000000-0000-4000-8000-000000000001'
    saveCursorSession(CURSOR_KEY, 'remembered-cursor', search)
    mockCursorPages()
    renderPage(`?page=2&${search}`)
    await screen.findByText('Synthetic ride three')
    expect(activityRequests()).toHaveLength(1)
    expect(activityRequests()[0]?.get('cursor')).toBe('remembered-cursor')
    expect(`include_tags=${activityRequests()[0]?.get('include_tags')}`).toBe(search)
  })

  it('applies the tags, gear and devices of a link to the first request', async () => {
    const ids = [1, 2, 3].map(n => `00000000-0000-4000-8000-00000000000${n}`)
    const link = `include_tags=${ids[0]}&exclude_gear=${ids[1]}&include_devices=${ids[2]}`
    renderPage(`?${link}`)
    await screen.findByText('Synthetic ride one')
    const request = activityRequests()[0]
    for (const [key, value] of new URLSearchParams(link)) {
      expect(request?.get(key)).toBe(value)
      expect(currentParams().get(key)).toBe(value)
    }
  })

  it.each([false, true])('updates only the page after newer incoming navigation (strict=%s)', async strict => {
    mockCursorPages()
    renderPage('?q=synthetic', strict)
    await screen.findByText('Synthetic ride one')
    const requestCount = activityRequests().length
    fireEvent.click(screen.getByRole('button', { name: 'Synthetic navigation' }))
    await waitFor(() => expect(currentParams().get('q')).toBe('other'))
    expect(currentParams().get('page')).toBe('3')
    expect(currentParams().get('include_tags')).toBe('new-tag')
    expect(currentParams().getAll('note')).toEqual(['new', 'again'])
    expect(activityRequests()).toHaveLength(requestCount)
    fireEvent.click(screen.getByRole('button', { name: 'Synthetic back' }))
    await waitFor(() => expect(currentParams().get('q')).toBe('synthetic'))
    expect(currentParams().get('page')).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Synthetic forward' }))
    await waitFor(() => expect(currentParams().get('q')).toBe('other'))
    expect(currentParams().get('page')).toBe('3')
    expect(activityRequests()).toHaveLength(requestCount)

    fireEvent.click(screen.getByRole('button', { name: new RegExp(i18n.t('activities.pagination.next')) }))
    await screen.findByText('Synthetic ride three')
    expect(currentParams().get('page')).toBe('2')
    expect(currentParams().get('q')).toBe('other')
    expect(currentParams().get('include_tags')).toBe('new-tag')
    expect(currentParams().getAll('note')).toEqual(['new', 'again'])
    expect(activityRequests().at(-1)?.get('cursor')).toBe('remembered-cursor')
  })

  it.each([false, true])('keeps removed filters out of the URL after a later page (strict=%s)', async strict => {
    mockCursorPages()
    renderPage('?q=synthetic&gps=true', strict)
    await screen.findByText('Synthetic ride one')
    fireEvent.click(screen.getByRole('button', { name: new RegExp(i18n.t('activities.pagination.next')) }))
    await screen.findByText('Synthetic ride three')
    expect(currentParams().get('page')).toBe('2')
    fireEvent.click(
      screen.getByRole('button', {
        name: i18n.t('activityOperations.filters.removeFilter', {
          label: i18n.t('activityOperations.filters.withGps'),
        }),
      }),
    )
    await screen.findByText('Synthetic ride one')
    await waitFor(() => expect(currentParams().get('gps')).toBeNull())
    expect(currentParams().get('q')).toBe('synthetic')
    expect(currentParams().get('page')).toBeNull()
    expect(activityRequests().at(-1)?.get('has_gps')).toBeNull()
    expect(activityRequests().at(-1)?.get('cursor')).toBeNull()
    expect(screen.getByRole('spinbutton')).toHaveValue(1)
    fireEvent.click(screen.getByRole('button', { name: new RegExp(i18n.t('activities.pagination.next')) }))
    await screen.findByText('Synthetic ride three')
    expect(currentParams().get('gps')).toBeNull()
    expect(currentParams().get('page')).toBe('2')
    expect(activityRequests().at(-1)?.get('has_gps')).toBeNull()
  })

  it('walks to the URL page when the saved cursor chain is missing', async () => {
    mockCursorPages()
    renderPage('?page=2&q=synthetic')
    await screen.findByText('Synthetic ride three')
    expect(screen.getByRole('spinbutton')).toHaveValue(2)
    await waitFor(() => expect(currentParams().get('page')).toBe('2'))
    expect(currentParams().get('q')).toBe('synthetic')
    expect(activityRequests().at(-1)?.get('cursor')).toBe('remembered-cursor')
  })

  it.each([false, true])(
    'clearing a date jump restores the unbounded list and remount (infinite=%s)',
    async infinite => {
      mocks.apiClient.mockImplementation((path: string) => {
        if (path.startsWith('/activities?')) {
          const cursor = new URLSearchParams(path.slice('/activities?'.length)).get('cursor')
          return Promise.resolve({
            activities: cursor ? [activity('act-dated', 'Synthetic dated ride')] : ACTIVITIES,
            next_cursor: null,
            total: cursor ? 1 : 2,
          })
        }
        return route(path)
      })
      const view = renderPage('')
      await screen.findByText('Synthetic ride one')
      if (infinite) enableInfiniteMode()
      const dateInput = screen.getByLabelText(i18n.t('activities.dateJump.label'))
      fireEvent.change(dateInput, { target: { value: '2025-01-02' } })
      await screen.findByText('Synthetic dated ride')
      selectRow('Synthetic dated ride')
      expect(screen.getByTitle(i18n.t('activities.dateJump.reset'))).toBeInTheDocument()

      fireEvent.change(dateInput, { target: { value: '' } })
      await screen.findByText('Synthetic ride one')
      expect(screen.queryByText('Synthetic dated ride')).not.toBeInTheDocument()
      expect(screen.queryByTitle(i18n.t('activities.dateJump.reset'))).not.toBeInTheDocument()
      expect(screen.queryByText(i18n.t('activities.selectionBar.selected', { count: 1 }))).not.toBeInTheDocument()
      if (!infinite) expect(screen.getByRole('spinbutton')).toHaveValue(1)
      view.unmount()
      mocks.apiClient.mockClear()
      renderPage('')
      await screen.findByText('Synthetic ride one')
      expect(activityRequests()[0]?.get('cursor')).toBeNull()
      expect(screen.getByLabelText(i18n.t('activities.dateJump.label'))).toHaveValue('')
    },
  )

  it.each([false, true])('ignores a pending date result after clearing the jump (infinite=%s)', async infinite => {
    let resolveDate!: (value: unknown) => void
    const dateResult = new Promise(resolve => {
      resolveDate = resolve
    })
    mocks.apiClient.mockImplementation((path: string) => {
      if (path.startsWith('/activities?') && new URLSearchParams(path.slice('/activities?'.length)).has('cursor')) {
        return dateResult
      }
      return route(path)
    })
    renderPage('')
    await screen.findByText('Synthetic ride one')
    if (infinite) enableInfiniteMode()
    const dateInput = screen.getByLabelText(i18n.t('activities.dateJump.label'))
    fireEvent.change(dateInput, { target: { value: '2025-01-02' } })
    await waitFor(() => expect(activityRequests().at(-1)?.get('cursor')).toBeTruthy())
    fireEvent.change(dateInput, { target: { value: '' } })
    await waitFor(() => expect(activityRequests().at(-1)?.get('cursor')).toBeNull())
    await act(async () => {
      resolveDate({ activities: [activity('act-dated', 'Synthetic dated ride')], next_cursor: null, total: 1 })
      await dateResult
    })
    await waitFor(() => expect(screen.queryByText('Synthetic dated ride')).not.toBeInTheDocument())
    expect(screen.getByText('Synthetic ride one')).toBeInTheDocument()
    expect(dateInput).toHaveValue('')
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
