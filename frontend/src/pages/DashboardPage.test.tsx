import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { fetchActivities, fetchLatestTour, type LatestTour } from '@/api/activities'
import { fetchHRVToday, fetchLifetimeStats, fetchReadiness, fetchYearlyOverview } from '@/api/analytics'
import { ApiError, apiDownload } from '@/api/client'
import { fetchMaintenanceAlerts } from '@/api/gear'
import { fetchTrackPreviews } from '@/api/heatmap'
import { fetchImportQueueCount } from '@/api/importQueue'
import { i18n } from '@/i18n/i18n'
import DashboardPage from './DashboardPage'

const account = vi.hoisted(() => ({ locale: 'de', units: 'metric', timezone: 'Europe/Vienna', today: '2026-06-15' }))

vi.mock('@/providers/UserProvider', () => ({ useUser: () => account, useAccountToday: () => account.today }))
vi.mock('@/api/activities', () => ({ fetchActivities: vi.fn(), fetchLatestTour: vi.fn() }))
vi.mock('@/api/heatmap', () => ({ fetchTrackPreviews: vi.fn() }))
vi.mock('@/api/gear', () => ({ fetchMaintenanceAlerts: vi.fn() }))
vi.mock('@/api/importQueue', () => ({ fetchImportQueueCount: vi.fn() }))
vi.mock('@/api/analytics', () => ({
  fetchHRVToday: vi.fn(),
  fetchReadiness: vi.fn(),
  fetchLifetimeStats: vi.fn(),
  fetchYearlyOverview: vi.fn(),
}))
vi.mock('@/api/client', async original => ({ ...(await original<object>()), apiDownload: vi.fn() }))
vi.mock('@/components/dashboard/useElementSize', () => ({ useElementSize: () => ({ width: 1248, height: 540 }) }))

const activity = (id: string, title: string, extra = {}) =>
  ({
    id,
    title,
    title_is_manual: true,
    started_at: '2026-06-14T08:00:00Z',
    timezone: 'Europe/Vienna',
    sport_type: 'cycling',
    sub_type: 'mountain',
    is_electric: false,
    ...extra,
  }) as never

const tour: LatestTour = {
  ...(activity('t', 'Testrunde') as object as LatestTour),
  moving_time_s: 5400,
  max_elevation_m: 1400,
  without_lifts: { distance_m: 18000, elevation_gain_m: 800, elevation_loss_m: 790, deducted: false },
  lines: [
    [
      [11, 47, 0, 600],
      [11.1, 47.05, 9000, 1400],
      [11.2, 47.02, 18000, 900],
    ],
  ],
}

const list = (...activities: never[]) => ({ activities, next_cursor: null, total: activities.length })
// As the calculation stores it, without `degraded`.
const readiness = (extra = {}) =>
  ({
    refused: false,
    refusal_reason: null,
    score: 78,
    level: 'good',
    computed_at: new Date().toISOString(),
    ...extra,
  }) as never
const stats = (extra = {}) =>
  ({
    total_activities: 61,
    total_distance_m: 1_359_000,
    total_elevation_m: 54_609,
    total_elevation_loss_m: 53_100,
    total_moving_time_s: 131 * 3600,
    lifts_deducted: { distance: false, ascent: false, descent: false },
    ...extra,
  }) as never

let client: QueryClient
function renderPage() {
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <DashboardPage />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}
const section = (name: string) => screen.findByRole('region', { name })

beforeEach(() => {
  Object.assign(account, { locale: 'de', units: 'metric', today: '2026-06-15' })
  localStorage.clear()
  vi.stubGlobal('URL', Object.assign(URL, { createObjectURL: vi.fn(() => 'blob:relief'), revokeObjectURL: vi.fn() }))
  vi.mocked(fetchLatestTour).mockResolvedValue(tour)
  vi.mocked(fetchActivities).mockImplementation(async (_cursor, _limit, _search, _signal, filters) =>
    filters ? list() : list(activity('t', 'Testrunde'), activity('a', 'Zweite Runde')),
  )
  vi.mocked(fetchTrackPreviews).mockResolvedValue({ items: [], total: 0 })
  vi.mocked(fetchMaintenanceAlerts).mockResolvedValue([])
  vi.mocked(fetchImportQueueCount).mockResolvedValue(0)
  vi.mocked(fetchReadiness).mockResolvedValue(
    readiness({ refused: true, refusal_reason: 'no_data', score: null, level: null }),
  )
  vi.mocked(fetchHRVToday).mockResolvedValue({ mean_ms: null, baseline_ms: null })
  vi.mocked(fetchLifetimeStats).mockResolvedValue(stats())
  vi.mocked(fetchYearlyOverview).mockResolvedValue([])
  vi.mocked(apiDownload).mockResolvedValue({ blob: new Blob(['x']), headers: new Headers() })
})

afterEach(async () => {
  vi.useRealTimers()
  vi.clearAllMocks()
  await i18n.changeLanguage('de')
})

describe('a new account', () => {
  it('sees the way to an import and nothing else', async () => {
    vi.mocked(fetchLatestTour).mockResolvedValue(null)
    vi.mocked(fetchActivities).mockResolvedValue(list())
    vi.mocked(fetchImportQueueCount).mockResolvedValue(2)
    renderPage()
    expect(await screen.findByRole('link', { name: 'Aktivitäten importieren' })).toHaveAttribute(
      'href',
      '/imports?view=import',
    )
    expect(screen.getAllByRole('heading')).toHaveLength(1)
    expect(screen.queryByRole('region')).not.toBeInTheDocument()
  })
})

describe('latest tour', () => {
  it('shows the track on the terrain with its values', async () => {
    const { container } = renderPage()
    const shown = await section('Letzte Tour')
    for (const value of ['800 m', '790 m', '18,0 km', '1:30 h', '1.400 m']) {
      expect(within(shown).getByText(value)).toBeInTheDocument()
    }
    expect(within(shown).getByText('14. Juni')).toBeInTheDocument()
    expect(within(shown).queryByText('ohne Lift')).not.toBeInTheDocument()
    for (const link of within(shown).getAllByRole('link')) expect(link).toHaveAttribute('href', '/activities/t')
    await waitFor(() => expect(container.querySelector('img')).toHaveAttribute('src', 'blob:relief'))
    expect(vi.mocked(apiDownload).mock.calls[0][0]).toMatch(/^\/elevation\/relief\?bbox=/)
  })

  it('says that lift rides are left out only if they are', async () => {
    vi.mocked(fetchLatestTour).mockResolvedValue({
      ...tour,
      without_lifts: { ...tour.without_lifts, deducted: true },
    })
    renderPage()
    expect(await within(await section('Letzte Tour')).findByText('ohne Lift')).toBeInTheDocument()
  })

  it('moves the point with the keys and tells where it is', async () => {
    renderPage()
    const slider = await screen.findByRole('slider', { name: 'Höhenprofil' })
    expect(slider).toHaveAttribute('aria-valuetext', '1.400 m bei 9,0 km')
    fireEvent.keyDown(slider, { key: 'Home' })
    expect(slider).toHaveAttribute('aria-valuetext', '600 m bei 0 m')
    fireEvent.keyDown(slider, { key: 'End' })
    expect(slider).toHaveAttribute('aria-valuetext', '900 m bei 18,0 km')
  })

  it('moves the point even if the next one is far away', async () => {
    renderPage()
    const slider = await screen.findByRole('slider', { name: 'Höhenprofil' })
    fireEvent.keyDown(slider, { key: 'ArrowRight' })
    expect(slider).toHaveAttribute('aria-valuetext', '900 m bei 18,0 km')
  })

  it('covers the whole elevation profile including its top marker', async () => {
    renderPage()
    const slider = await screen.findByRole('slider', { name: 'Höhenprofil' })
    // The mocked 540px picture has a 24% profile, 10px bottom inset and 6px marker.
    expect(slider).toHaveStyle({ height: '145.6px' })
  })

  it('moves the point with the pointer, and a tap in the profile is enough', async () => {
    const { container } = renderPage()
    const slider = await screen.findByRole('slider', { name: 'Höhenprofil' })
    vi.spyOn(slider, 'getBoundingClientRect').mockReturnValue({ left: 100, width: 1000 } as DOMRect)
    fireEvent.pointerDown(slider, { clientX: 1090 })
    expect(slider).toHaveAttribute('aria-valuetext', '900 m bei 18,0 km')
    const frame = container.querySelector('svg')!.parentElement!
    vi.spyOn(frame, 'getBoundingClientRect').mockReturnValue({ left: 100, width: 1000 } as DOMRect)
    fireEvent.pointerMove(frame, { clientX: 110 })
    expect(slider).toHaveAttribute('aria-valuetext', '600 m bei 0 m')
    fireEvent.pointerLeave(frame)
    expect(slider).toHaveAttribute('aria-valuetext', '1.400 m bei 9,0 km')
  })

  it('does not keep a point that an edit took away', async () => {
    renderPage()
    const slider = await screen.findByRole('slider', { name: 'Höhenprofil' })
    fireEvent.keyDown(slider, { key: 'End' })
    vi.mocked(fetchLatestTour).mockResolvedValue({ ...tour, lines: [tour.lines[0].slice(0, 2)] })
    await act(() => client.invalidateQueries({ queryKey: ['activities'] }))
    await waitFor(() => expect(slider).toHaveAttribute('aria-valuetext', '1.400 m bei 9,0 km'))
  })

  it('leaves out what is unknown and draws no profile without elevations', async () => {
    const { max_elevation_m: _, moving_time_s: __, ...rest } = tour
    vi.mocked(fetchLatestTour).mockResolvedValue({
      ...rest,
      without_lifts: { distance_m: 18000, deducted: false },
      lines: [tour.lines[0].map(([lng, lat, distance]) => [lng, lat, distance, null])],
    })
    renderPage()
    const shown = await section('Letzte Tour')
    expect(within(shown).getByText('18,0 km')).toBeInTheDocument()
    expect(within(shown).queryByText(/höchster Punkt|Aufstieg|Abstieg/)).not.toBeInTheDocument()
    // The moving time.
    expect(within(shown).queryByText(/ h$/)).not.toBeInTheDocument()
    expect(within(shown).queryByRole('slider')).not.toBeInTheDocument()
  })

  it('stands on plain ground without a picture and does not ask again', async () => {
    vi.mocked(apiDownload).mockRejectedValue(new ApiError(404, 'none', { code: 'no_relief' }))
    const { container } = renderPage()
    await section('Letzte Tour')
    await waitFor(() => expect(apiDownload).toHaveBeenCalledTimes(1))
    expect(container.querySelector('img')).not.toBeInTheDocument()
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })

  it('asks once more after the time a busy server names', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    vi.mocked(apiDownload).mockRejectedValue(new ApiError(503, 'busy', { code: 'relief_busy', retry_after: 3 }))
    renderPage()
    await waitFor(() => expect(apiDownload).toHaveBeenCalledTimes(1))
    await act(() => vi.advanceTimersByTimeAsync(2500))
    expect(apiDownload).toHaveBeenCalledTimes(1)
    await act(() => vi.advanceTimersByTimeAsync(1000))
    expect(apiDownload).toHaveBeenCalledTimes(2)
    await act(() => vi.advanceTimersByTimeAsync(20_000))
    expect(apiDownload).toHaveBeenCalledTimes(2)
  })
})

describe('recent activities', () => {
  it('do not repeat the tour above and show shapes, or the sport without a track', async () => {
    vi.mocked(fetchTrackPreviews).mockResolvedValue({
      items: [
        activity('a', 'Zweite Runde', {
          track_geojson: '{"type":"LineString","coordinates":[[11,47],[11.1,47.1]]}',
          without_lifts: { distance_m: 5000, elevation_gain_m: 300, elevation_loss_m: 0, deducted: true },
        }),
      ],
      total: 1,
    })
    renderPage()
    const shown = await section('Zuletzt')
    const item = await within(shown).findByRole('link', { name: /Zweite Runde/ })
    await waitFor(() => expect(item).toHaveTextContent('300 m Aufstieg'))
    expect(item).toHaveTextContent('5,0 km')
    expect(item).toHaveTextContent('ohne Lift')
    expect(item).not.toHaveTextContent('Abstieg')
    expect(item.querySelector('path')).toHaveAttribute('d', expect.stringMatching(/^M/))
    expect(within(shown).queryByText('Testrunde')).not.toBeInTheDocument()
    expect(fetchTrackPreviews).toHaveBeenCalledWith(['a'], { includeLine: true, includeNet: true })
    expect(within(shown).getByRole('link', { name: 'Alle' })).toHaveAttribute('href', '/activities')
  })

  it('are the newest five if the tour cannot be loaded', async () => {
    vi.mocked(fetchLatestTour).mockRejectedValue(new Error('no'))
    vi.mocked(fetchActivities).mockResolvedValue(
      list(...['Eins', 'Zwei', 'Drei', 'Vier', 'Fünf', 'Sechs'].map(title => activity(title, title))),
    )
    renderPage()
    const shown = await section('Zuletzt')
    expect(within(shown).getAllByRole('listitem')).toHaveLength(5)
    expect(screen.getByText(/letzte Tour konnte nicht/)).toBeInTheDocument()
  })

  it('load again after an error while the other parts stay', async () => {
    const answer = vi.mocked(fetchActivities).getMockImplementation()!
    vi.mocked(fetchActivities).mockImplementation((...args) =>
      args[4] ? answer(...args) : Promise.reject(new Error()),
    )
    renderPage()
    const message = await screen.findByText(/letzten Aktivitäten konnten nicht geladen/)
    expect(await section('Letzte Tour')).toBeInTheDocument()
    vi.mocked(fetchActivities).mockImplementation(answer)
    fireEvent.click(within(message).getByRole('button', { name: 'Erneut laden' }))
    expect(await section('Zuletzt')).toBeInTheDocument()
  })
})

describe('today', () => {
  it('is missing without a current value', async () => {
    vi.mocked(fetchReadiness).mockResolvedValue(readiness({ computed_at: '2026-06-14T20:00:00Z' }))
    renderPage()
    await section('Letzte Tour')
    await waitFor(() => expect(client.isFetching()).toBe(0))
    expect(screen.queryByRole('region', { name: 'Heute' })).not.toBeInTheDocument()
  })

  it.each([
    [{ degraded: 'service_unavailable' }, false],
    [{ refused: true, refusal_reason: 'service_unavailable', score: null, level: null }, false],
    // Half past twelve at night in Vienna.
    [{ computed_at: '2026-06-14T22:30:00Z' }, true],
  ])('shows the readiness of %o: %s', async (extra, shown) => {
    vi.mocked(fetchReadiness).mockResolvedValue(readiness({ computed_at: '2026-06-15T05:00:00Z', ...extra }))
    vi.mocked(fetchHRVToday).mockResolvedValue({ mean_ms: 50, baseline_ms: null })
    renderPage()
    const today = await section('Heute')
    await waitFor(() => expect(client.isFetching()).toBe(0))
    expect(within(today).queryByText('78, gut') !== null).toBe(shown)
  })

  it.each([
    [58.3, 54.9, '3 ms höher als sonst bei dir'],
    [50.2, 54.9, '5 ms niedriger als sonst bei dir'],
    [50.2, 49.8, 'So hoch wie sonst bei dir'],
  ])('compares an HRV of %d with %d', async (mean_ms, baseline_ms, text) => {
    vi.mocked(fetchHRVToday).mockResolvedValue({ mean_ms, baseline_ms })
    renderPage()
    expect(await within(await section('Heute')).findByText(text)).toBeInTheDocument()
  })

  it('shows the HRV without a comparison if the usual value is unknown', async () => {
    vi.mocked(fetchHRVToday).mockResolvedValue({ mean_ms: 58.3, baseline_ms: null })
    renderPage()
    const today = await section('Heute')
    expect(within(today).getByText('58 ms')).toBeInTheDocument()
    expect(within(today).queryByText(/sonst bei dir/)).not.toBeInTheDocument()
  })

  it('asks again three times while the readiness is calculated', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true, now: new Date('2026-06-15T08:00:00Z') })
    vi.mocked(fetchReadiness).mockResolvedValue(readiness({ refused: true, refusal_reason: 'service_unavailable' }))
    renderPage()
    await waitFor(() => expect(fetchReadiness).toHaveBeenCalledTimes(1))
    for (const [seconds, calls] of [
      [21, 2],
      [40, 3],
      [60, 4],
      [600, 4],
    ]) {
      await act(() => vi.advanceTimersByTimeAsync(seconds * 1000))
      expect(fetchReadiness).toHaveBeenCalledTimes(calls)
    }
  })

  it('stops asking once the value is there', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true, now: new Date('2026-06-15T08:00:00Z') })
    vi.mocked(fetchReadiness)
      .mockResolvedValueOnce(readiness({ computed_at: '2026-06-15T01:00:00Z' }))
      .mockResolvedValue(readiness({ score: 81, computed_at: '2026-06-15T08:00:10Z' }))
    renderPage()
    await act(() => vi.advanceTimersByTimeAsync(21_000))
    expect(await screen.findByText('81, gut')).toBeInTheDocument()
    await act(() => vi.advanceTimersByTimeAsync(200_000))
    expect(fetchReadiness).toHaveBeenCalledTimes(2)
  })
})

describe('open points', () => {
  const alert = (id: string, name: string, extra = {}) => ({
    interval_id: id,
    gear_id: 'g1',
    gear_name: 'Testrad',
    component_id: id,
    component_name: name,
    interval_name: 'Prüfen',
    interval_type: 'distance_m',
    is_overdue: false,
    current_value: 450_000,
    threshold_value: 500_000,
    ...extra,
  })

  it('are missing if nothing waits', async () => {
    renderPage()
    await section('Letzte Tour')
    await waitFor(() => expect(client.isFetching()).toBe(0))
    expect(screen.queryByRole('region', { name: 'Offen' })).not.toBeInTheDocument()
  })

  it('name the three most urgent maintenance tasks and lead to all others', async () => {
    vi.mocked(fetchMaintenanceAlerts).mockResolvedValue([
      alert('c1', 'Bald eins'),
      alert('c2', 'Bald zwei'),
      alert('c3', 'Unklar', { unconfirmed: true }),
      alert('c4', 'Überfällig', { is_overdue: true, current_value: 600_000 }),
    ])
    vi.mocked(fetchImportQueueCount).mockResolvedValue(1)
    vi.mocked(fetchActivities).mockImplementation(async (_cursor, _limit, _search, _signal, filters) => ({
      ...list(activity('a', 'Zweite Runde')),
      total: filters?.liftReview ? 3 : filters?.valueReview ? 1 : 9,
    }))
    renderPage()
    const open = await section('Offen')
    await waitFor(() => expect(within(open).getAllByRole('link')).toHaveLength(7))
    const links = within(open).getAllByRole('link')
    expect(links.map(link => link.getAttribute('href'))).toEqual([
      '/gear/g1?tab=components&component=c4',
      '/gear/g1?tab=components&component=c3',
      '/gear/g1?tab=components&component=c1',
      '/gear',
      '/imports?view=review',
      '/activities?lift_review=pending',
      '/activities?value_review=open',
    ])
    expect(links[4]).toHaveTextContent('1 Import wartet auf deine Entscheidung')
    expect(links[5]).toHaveTextContent('3 Aktivitäten mit unbestätigten Liftfahrten')
    expect(links[5]).toHaveTextContent('kann ihr Anstieg als eigener mitzählen')
    expect(links[6]).toHaveTextContent('1 Aktivität mit auffälligen Werten')
  })

  it('name a source that cannot be loaded and keep the others', async () => {
    vi.mocked(fetchMaintenanceAlerts).mockRejectedValue(new Error('no'))
    vi.mocked(fetchImportQueueCount).mockResolvedValue(2)
    renderPage()
    const open = await section('Offen')
    expect(await within(open).findByText(/Wartungshinweise konnten nicht geladen/)).toBeInTheDocument()
    expect(within(open).getByText('2 Importe warten auf deine Entscheidung')).toBeInTheDocument()
  })
})

describe('year', () => {
  it('compares with the same day a year before and switches to the descent', async () => {
    vi.mocked(fetchLifetimeStats).mockImplementation(async params =>
      params.startsWith('from=2026')
        ? stats()
        : stats({ total_activities: 189, total_elevation_m: 30_000, total_elevation_loss_m: 29_000 }),
    )
    const { unmount } = renderPage()
    expect(await screen.findByRole('heading', { name: '54.609 m Aufstieg im Jahr 2026' })).toBeInTheDocument()
    expect(screen.getByText('2025 waren es bis zum selben Tag 30.000 m.')).toBeInTheDocument()
    expect(screen.getByText('131 Stunden')).toBeInTheDocument()
    expect(fetchLifetimeStats).toHaveBeenCalledWith('from=2026-01-01&to=2026-06-15')
    expect(fetchLifetimeStats).toHaveBeenCalledWith('from=2025-01-01&to=2025-06-15')

    fireEvent.click(screen.getByRole('button', { name: 'Abstieg' }))
    expect(screen.getByRole('heading', { name: '53.100 m Abstieg im Jahr 2026' })).toBeInTheDocument()
    unmount()
    renderPage()
    expect(await screen.findByRole('heading', { name: '53.100 m Abstieg im Jahr 2026' })).toBeInTheDocument()
  })

  it('compares 29 February with the 28th', async () => {
    account.today = '2028-02-29'
    renderPage()
    await waitFor(() => expect(fetchLifetimeStats).toHaveBeenCalledWith('from=2027-01-01&to=2027-02-28'))
  })

  it('shows the last year with an activity as long as the present one is empty', async () => {
    account.today = '2026-01-01'
    vi.mocked(fetchLifetimeStats).mockImplementation(async params =>
      stats({ total_activities: params.startsWith('from=2026') ? 0 : 12 }),
    )
    vi.mocked(fetchYearlyOverview).mockResolvedValue([
      { year: 2021, count: 4 },
      { year: 2023, count: 12 },
      { year: 2024, count: 0 },
    ] as never)
    renderPage()
    expect(await screen.findByRole('heading', { name: '54.609 m Aufstieg im Jahr 2023' })).toBeInTheDocument()
    expect(screen.getByText('2022 waren es 54.609 m.')).toBeInTheDocument()
    expect(fetchLifetimeStats).toHaveBeenCalledWith('from=2022-01-01&to=2022-12-31')
  })

  it('is missing if no activity counts', async () => {
    vi.mocked(fetchLifetimeStats).mockResolvedValue(stats({ total_activities: 0 }))
    renderPage()
    await section('Letzte Tour')
    await waitFor(() => expect(client.isFetching()).toBe(0))
    expect(screen.queryByRole('heading', { name: /Aufstieg im/ })).not.toBeInTheDocument()
  })

  it('says so as well if only the total of the year before leaves out lifts', async () => {
    vi.mocked(fetchLifetimeStats).mockImplementation(async params =>
      params.startsWith('from=2026')
        ? stats()
        : stats({ lifts_deducted: { distance: true, ascent: true, descent: false } }),
    )
    renderPage()
    expect(await screen.findByText('Ohne Lift gezählt.', { exact: false })).toBeInTheDocument()
    expect(screen.getByText('Distanz ohne Lift')).toBeInTheDocument()
  })

  it('does not compare with an empty year and tells for each total whether lifts are left out', async () => {
    vi.mocked(fetchLifetimeStats).mockImplementation(async params =>
      params.startsWith('from=2026')
        ? stats({ lifts_deducted: { distance: false, ascent: true, descent: false } })
        : stats({ total_activities: 0 }),
    )
    renderPage()
    expect(await screen.findByText('Ohne Lift gezählt.')).toBeInTheDocument()
    expect(screen.queryByText(/2025/)).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Abstieg' }))
    expect(screen.queryByText('Ohne Lift gezählt.')).not.toBeInTheDocument()
  })
})

describe('language and units', () => {
  it('follow the account', async () => {
    Object.assign(account, { locale: 'en', units: 'imperial' })
    await i18n.changeLanguage('en')
    renderPage()
    const shown = await section('Latest trip')
    expect(within(shown).getByText('11.2 mi')).toBeInTheDocument()
    expect(within(shown).getByText('2,625 ft')).toBeInTheDocument()
  })
})
