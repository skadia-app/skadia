import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { fetchActivities, fetchLatest, type LatestActivity, type LatestTour, type TourPoint } from '@/api/activities'
import {
  fetchHRVToday,
  fetchReadiness,
  fetchRecentTraining,
  fetchWeightAnalysis,
  fetchYearRidge,
  type HRVToday,
  type RecentTraining,
  type RidgeTour,
  type RidgeYear,
  type YearRidge,
} from '@/api/analytics'
import { fetchAreaMap, type AreaMap } from '@/api/areaMap'
import { ApiError, apiDownload } from '@/api/client'
import { fetchMaintenanceAlerts } from '@/api/gear'
import { fetchTrackPreviews } from '@/api/heatmap'
import { fetchImportQueueCount } from '@/api/importQueue'
import { fetchSummitCollection } from '@/api/summits'
import { i18n } from '@/i18n/i18n'
import DashboardPage from './DashboardPage'

const account = vi.hoisted(() => ({
  locale: 'de',
  units: 'metric',
  timezone: 'Europe/Vienna',
  today: '2026-06-15',
  user: { user_id: 'u1' },
  capabilities: {} as Record<string, boolean>,
  size: { width: 1248, height: 540 },
}))

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => account,
  useCurrentUserId: () => 'u1',
  useAccountToday: () => account.today,
}))
vi.mock('@/api/activities', () => ({ fetchActivities: vi.fn(), fetchLatest: vi.fn() }))
vi.mock('@/api/areaMap', () => ({ fetchAreaMap: vi.fn() }))
vi.mock('@/api/heatmap', () => ({ fetchTrackPreviews: vi.fn() }))
vi.mock('@/api/gear', () => ({ fetchMaintenanceAlerts: vi.fn() }))
vi.mock('@/api/summits', () => ({ fetchSummitCollection: vi.fn() }))
vi.mock('@/hooks/useCapabilities', () => ({ useCapabilities: () => ({ data: account.capabilities }) }))
vi.mock('@/api/importQueue', () => ({ fetchImportQueueCount: vi.fn() }))
vi.mock('@/api/analytics', () => ({
  fetchHRVToday: vi.fn(),
  fetchReadiness: vi.fn(),
  fetchRecentTraining: vi.fn(),
  fetchWeightAnalysis: vi.fn(),
  fetchYearRidge: vi.fn(),
}))
vi.mock('@/api/client', async original => ({ ...(await original<object>()), apiDownload: vi.fn() }))
vi.mock('@/components/dashboard/useElementSize', () => ({ useElementSize: () => account.size }))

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

const none = { distance: false, ascent: false, descent: false }

const tour: LatestTour = {
  ...(activity('t', 'Testrunde') as object as LatestTour),
  moving_time_s: 5400,
  without_lifts: { distance_m: 18000, elevation_gain_m: 800, elevation_loss_m: 790, lifts_deducted: none },
  lines: [
    [
      [11, 47, 0, 600],
      [11.1, 47.05, 9000, 1400],
      [11.2, 47.02, 18000, 900],
    ],
  ],
}

const gym: LatestActivity = {
  ...(activity('g', 'Testtraining', { sport_type: 'training', sub_type: null }) as object as LatestActivity),
  moving_time_s: 3600,
  avg_heart_rate: 121.4,
  max_heart_rate: 165,
  without_lifts: { lifts_deducted: none },
  pulse: [
    [
      [0, 90],
      [1800, 165],
    ],
    [
      [2400, 130],
      [3600, 100],
    ],
  ],
}

const map: AreaMap = {
  width: 100,
  height: 50,
  forest: 'M0 0H9V9Z',
  built_up: '',
  water: '',
  river: '',
  main_road: '',
  road: '',
  places: [{ name: '<b>Testdorf</b>', kind: 'village', x: 20, y: 10 }],
  summits: [{ name: 'Testkopf', elevation_m: 2000, x: 20, y: 16 }],
}

const DAYS = ['09', '10', '11', '12', '13', '14', '15'].map(day => `2026-06-${day}`)
const sums = (activities = 0, time = 0, distance = 0, ascent = 0, descent = 0) => ({
  activities,
  moving_time_s: time,
  distance_m: distance,
  elevation_gain_m: ascent,
  elevation_loss_m: descent,
  lifts_deducted: { distance: false, ascent: false, descent: false },
})
const noTraining: RecentTraining = { days: DAYS.map(date => ({ date, ...sums() })), total: sums() }
const training: RecentTraining = {
  days: DAYS.map((date, i) => ({
    date,
    ...(i === 5 ? sums(1, 5400, 18000, 800, 790) : i === 2 ? sums(1, 1800) : sums()),
  })),
  total: sums(2, 7200, 18000, 800, 790),
}
const hrv = (mean_ms: number | null, extra: Partial<HRVToday> = {}): HRVToday => ({
  mean_ms,
  baseline_ms: null,
  days: DAYS.map((date, i) => ({ date, rmssd_ms: mean_ms === null || i === 2 ? null : 55 + i })),
  limits: null,
  ...extra,
})
const limits = { low_upper_ms: 49, balanced_lower_ms: 55, balanced_upper_ms: 67 }

const list = (...activities: never[]) => ({ activities, next_cursor: null, total: activities.length })
// As the calculation stores it, without `degraded`.
const readiness = (extra = {}) =>
  ({
    refused: false,
    refusal_reason: null,
    score: 78,
    level: 'good',
    factors: [],
    computed_at: new Date().toISOString(),
    ...extra,
  }) as never
/** Each week has a single tour, whose id names year and week. */
const ridgeYear = (year: number, total: RidgeYear['total'], weeks: Record<number, number> = {}): RidgeYear => ({
  year,
  total,
  same_day: total,
  weeks: Object.entries(weeks).map(([week, ascent]) => {
    const id = `${year}-${week}`
    return { week: Number(week), ...sums(1, 3600, 10_000, ascent, ascent), most_ascent: id, most_descent: id }
  }),
})
const ridge = (years: RidgeYear[], today = account.today): YearRidge => ({
  today,
  years,
  tours: years.flatMap(({ year, weeks }) =>
    weeks.map(
      ({ week, most_ascent, most_descent: _, ...values }): RidgeTour => ({
        id: most_ascent,
        title: `Tour ${year}/${week}`,
        title_is_manual: true,
        date: `${year}-06-20`,
        sport_type: 'cycling',
        is_electric: false,
        ...values,
      }),
    ),
  ),
})
const thisYear = sums(61, 131 * 3600, 1_359_000, 54_609, 53_100)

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
  Object.assign(account, {
    locale: 'de',
    units: 'metric',
    today: '2026-06-15',
    capabilities: {},
    size: { width: 1248, height: 540 },
  })
  localStorage.clear()
  vi.stubGlobal('URL', Object.assign(URL, { createObjectURL: vi.fn(() => 'blob:relief'), revokeObjectURL: vi.fn() }))
  vi.mocked(fetchLatest).mockResolvedValue({ tour, activity: null })
  vi.mocked(fetchAreaMap).mockResolvedValue(map)
  vi.mocked(fetchRecentTraining).mockResolvedValue(training)
  vi.mocked(fetchWeightAnalysis).mockResolvedValue(null)
  vi.mocked(fetchActivities).mockImplementation(async (_cursor, _limit, _search, _signal, filters) =>
    filters ? list() : list(activity('t', 'Testrunde'), activity('a', 'Zweite Runde', { moving_time_s: 2400 })),
  )
  vi.mocked(fetchTrackPreviews).mockResolvedValue({ items: [], total: 0 })
  vi.mocked(fetchMaintenanceAlerts).mockResolvedValue([])
  vi.mocked(fetchImportQueueCount).mockResolvedValue(0)
  vi.mocked(fetchReadiness).mockResolvedValue(
    readiness({ refused: true, refusal_reason: 'no_data', score: null, level: null }),
  )
  vi.mocked(fetchHRVToday).mockResolvedValue(hrv(null))
  vi.mocked(fetchYearRidge).mockResolvedValue(ridge([ridgeYear(2026, thisYear)]))
  vi.mocked(fetchSummitCollection).mockResolvedValue([])
  vi.mocked(apiDownload).mockResolvedValue({ blob: new Blob(['x']), headers: new Headers() })
})

afterEach(async () => {
  vi.useRealTimers()
  vi.clearAllMocks()
  await i18n.changeLanguage('de')
})

describe('a new account', () => {
  it('sees the way to an import and nothing else', async () => {
    vi.mocked(fetchLatest).mockResolvedValue({ tour: null, activity: null })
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
    for (const value of ['800 m', '790 m', '18,0 km', '1:30 h', 'gestern']) {
      expect(within(shown).getByText(value)).toBeInTheDocument()
    }
    expect(within(shown).queryByText('ohne Lift')).not.toBeInTheDocument()
    expect(within(shown).getByRole('link', { name: 'Testrunde' })).toHaveAttribute('href', '/activities/t')
    await waitFor(() => expect(container.querySelector('img')).toHaveAttribute('src', 'blob:relief'))
    expect(vi.mocked(apiDownload).mock.calls[0][0]).toMatch(/^\/elevation\/relief\?bbox=/)
  })

  it('says that lift rides are left out only if they are', async () => {
    vi.mocked(fetchLatest).mockResolvedValue({
      tour: { ...tour, without_lifts: { ...tour.without_lifts, lifts_deducted: { ...none, ascent: true } } },
      activity: null,
    })
    renderPage()
    expect(await within(await section('Letzte Tour')).findByText('ohne Lift')).toBeInTheDocument()
  })

  it('moves the point with the keys and tells where it is', async () => {
    renderPage()
    const slider = await screen.findByRole('slider', { name: 'Höhenprofil' })
    expect(slider).toHaveAttribute('aria-valuetext', '600 m bei 0 m')
    fireEvent.keyDown(slider, { key: 'PageUp' })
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
    expect(slider).toHaveAttribute('aria-valuetext', '1.400 m bei 9,0 km')
  })

  it('covers the whole elevation profile including its top marker', async () => {
    renderPage()
    const slider = await screen.findByRole('slider', { name: 'Höhenprofil' })
    // The mocked 540px picture has a 22% profile, 12px bottom inset and 6px marker.
    expect(slider).toHaveStyle({ height: '136.8px' })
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
    fireEvent.pointerMove(frame, { clientX: 600 })
    expect(slider).toHaveAttribute('aria-valuetext', '1.400 m bei 9,0 km')
    fireEvent.pointerLeave(frame)
    expect(slider).toHaveAttribute('aria-valuetext', '600 m bei 0 m')
  })

  it('does not keep a point that an edit took away', async () => {
    renderPage()
    const slider = await screen.findByRole('slider', { name: 'Höhenprofil' })
    fireEvent.keyDown(slider, { key: 'End' })
    vi.mocked(fetchLatest).mockResolvedValue({ tour: { ...tour, lines: [tour.lines[0].slice(0, 2)] }, activity: null })
    await act(() => client.invalidateQueries({ queryKey: ['activities'] }))
    await waitFor(() => expect(slider).toHaveAttribute('aria-valuetext', '600 m bei 0 m'))
  })

  it('leaves out what is unknown and draws no profile without elevations', async () => {
    const { moving_time_s: _, ...rest } = tour
    vi.mocked(fetchLatest).mockResolvedValue({
      tour: {
        ...rest,
        without_lifts: { distance_m: 18000, lifts_deducted: none },
        lines: [tour.lines[0].map(([lng, lat, distance]) => [lng, lat, distance, null])],
      },
      activity: null,
    })
    renderPage()
    const shown = await section('Letzte Tour')
    expect(within(shown).getByText('18,0 km')).toBeInTheDocument()
    expect(within(shown).queryByText(/Aufstieg|Abstieg|im Schnitt/)).not.toBeInTheDocument()
    // The moving time.
    expect(within(shown).queryByText(/ h$/)).not.toBeInTheDocument()
    expect(within(shown).queryByRole('slider')).not.toBeInTheDocument()
  })

  it('draws the map with names as plain text and names what is shown', async () => {
    renderPage()
    const shown = await section('Letzte Tour')
    expect(await within(shown).findByText('<b>Testdorf</b>')).toBeInTheDocument()
    expect(within(shown).getByRole('link', { name: '© OpenStreetMap' })).toHaveAttribute(
      'href',
      'https://www.openstreetmap.org/copyright',
    )
    // Summits belong to the terrain.
    expect(await within(shown).findByText('Testkopf')).toBeInTheDocument()
    fireEvent.click(within(shown).getByRole('button', { name: 'Copernicus' }))
    expect(within(shown).getByText(/do not incur any liability/)).toBeInTheDocument()
  })

  it('shows a flat tour without terrain, with its ascent and the average of the time next to it', async () => {
    vi.mocked(fetchLatest).mockResolvedValue({
      tour: {
        ...tour,
        // With the breaks, as many devices record it.
        avg_speed_ms: 2.5,
        without_lifts: { distance_m: 18000, elevation_gain_m: 90, elevation_loss_m: 88, lifts_deducted: none },
        lines: [tour.lines[0].map(([lng, lat, distance], i) => [lng, lat, distance, 50 + i * 40])],
      },
      activity: null,
    })
    renderPage()
    const shown = await section('Letzte Tour')
    expect(await within(shown).findByText('<b>Testdorf</b>')).toBeInTheDocument()
    // 18 km in 1:30 h.
    expect(within(shown).getByText('12,0 km/h')).toBeInTheDocument()
    expect(within(shown).getByText('90 m')).toBeInTheDocument()
    expect(within(shown).queryByText(/Abstieg/)).not.toBeInTheDocument()
    expect(within(shown).queryByText('Testkopf')).not.toBeInTheDocument()
    expect(apiDownload).not.toHaveBeenCalled()
  })

  it('says that a lift is left out of the ascent of a flat tour, and tells no speed without its distance', async () => {
    const flat = (lifts: object) => ({
      tour: {
        ...tour,
        without_lifts: { distance_m: 18000, elevation_gain_m: 90, lifts_deducted: { ...none, ...lifts } },
        lines: [tour.lines[0].map(([lng, lat, distance]): TourPoint => [lng, lat, distance, 50])],
      },
      activity: null,
    })
    vi.mocked(fetchLatest).mockResolvedValue(flat({ ascent: true }))
    renderPage()
    const shown = await section('Letzte Tour')
    expect(within(shown).getByText('ohne Lift')).toBeInTheDocument()
    expect(within(shown).getByText('12,0 km/h')).toBeInTheDocument()
    vi.mocked(fetchLatest).mockResolvedValue(flat({ distance: true }))
    await act(() => client.invalidateQueries({ queryKey: ['activities', 'latest-tour'] }))
    await waitFor(() => expect(within(shown).queryByText('12,0 km/h')).not.toBeInTheDocument())
    expect(within(shown).getByText('ohne Lift')).toBeInTheDocument()
  })

  it('shows the heart rate of an activity without a track', async () => {
    vi.mocked(fetchLatest).mockResolvedValue({ tour: null, activity: gym })
    renderPage()
    const shown = await section('Letzte Aktivität')
    for (const value of ['1:00 h', '121 bpm', '165 bpm']) expect(within(shown).getByText(value)).toBeInTheDocument()
    const slider = within(shown).getByRole('slider', { name: 'Pulsverlauf' })
    expect(slider).toHaveAttribute('aria-valuetext', '90 bpm nach 0 Min.')
    fireEvent.keyDown(slider, { key: 'End' })
    expect(slider).toHaveAttribute('aria-valuetext', '100 bpm nach 60 Min.')
    expect(fetchAreaMap).not.toHaveBeenCalled()
  })

  it('shows only the title without a curve', async () => {
    vi.mocked(fetchLatest).mockResolvedValue({ tour: null, activity: { ...gym, pulse: null } })
    renderPage()
    const shown = await section('Letzte Aktivität')
    expect(within(shown).getByRole('link', { name: 'Testtraining' })).toBeInTheDocument()
    expect(within(shown).queryByRole('slider')).not.toBeInTheDocument()
  })

  it('stands on plain ground without a picture and does not ask again', async () => {
    vi.mocked(apiDownload).mockRejectedValue(new ApiError(404, 'none', { code: 'no_relief' }))
    vi.mocked(fetchAreaMap).mockRejectedValue(new ApiError(404, 'none', { code: 'no_map' }))
    const { container } = renderPage()
    await section('Letzte Tour')
    await waitFor(() => expect(apiDownload).toHaveBeenCalledTimes(1))
    expect(fetchAreaMap).toHaveBeenCalledTimes(1)
    expect(container.querySelector('img')).not.toBeInTheDocument()
    expect(screen.queryByText(/OpenStreetMap|Copernicus/)).not.toBeInTheDocument()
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
          without_lifts: {
            distance_m: 5000,
            elevation_gain_m: 300,
            elevation_loss_m: 0,
            lifts_deducted: { ...none, ascent: true },
          },
        }),
      ],
      total: 1,
    })
    renderPage()
    const shown = await section('Zuletzt')
    const item = await within(shown).findByRole('link', { name: /Zweite Runde/ })
    expect(item).toHaveTextContent(/gestern, 0:40 h$/)
    await waitFor(() => expect(item.querySelector('path')).toBeInTheDocument())
    fireEvent.click(within(await section('Training in 7 Tagen')).getByRole('button', { name: /Aufstieg/ }))
    expect(item).toHaveTextContent('300 m ohne Lift')
    // The ride on the lift left the distance as it was.
    fireEvent.click(within(await section('Training in 7 Tagen')).getByRole('button', { name: /Strecke/ }))
    expect(item).toHaveTextContent(/5,0 km$/)
    // Without a descent the duration stands there.
    fireEvent.click(within(await section('Training in 7 Tagen')).getByRole('button', { name: /Abstieg/ }))
    expect(item).toHaveTextContent(/gestern, 0:40 h$/)
    expect(item.querySelector('path')).toHaveAttribute('d', expect.stringMatching(/^M/))
    expect(within(shown).queryByText('Testrunde')).not.toBeInTheDocument()
    expect(fetchTrackPreviews).toHaveBeenCalledWith(['a'], { includeLine: true, includeNet: true })
    expect(within(shown).getByRole('link', { name: 'Alle Aktivitäten' })).toHaveAttribute('href', '/activities')
  })

  it('are the newest four if the tour cannot be loaded', async () => {
    vi.mocked(fetchLatest).mockRejectedValue(new Error('no'))
    vi.mocked(fetchActivities).mockResolvedValue(
      list(...['Eins', 'Zwei', 'Drei', 'Vier', 'Fünf', 'Sechs'].map(title => activity(title, title))),
    )
    renderPage()
    const shown = await section('Zuletzt')
    expect(within(shown).getAllByRole('listitem')).toHaveLength(4)
    expect(screen.getByText(/letzte Aktivität konnte nicht/)).toBeInTheDocument()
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

describe('readiness', () => {
  const valid = { computed_at: '2026-06-15T05:00:00Z' }

  it('shows the value of today with its parts', async () => {
    const factor = (key: string, value: number | null) => ({ key, value, missing: value === null })
    vi.mocked(fetchReadiness).mockResolvedValue(
      readiness({ ...valid, factors: [factor('sleep', 84), factor('recovery_time', 35), factor('hrv_status', null)] }),
    )
    renderPage()
    const shown = await section('Bereitschaft')
    expect(within(shown).getByText('78')).toBeInTheDocument()
    expect(within(shown).getByText('gut')).toBeInTheDocument()
    expect(
      within(shown)
        .getAllByRole('term')
        .map(term => term.textContent),
    ).toEqual(['Schlaf', 'Erholung'])
    expect(within(shown).getByRole('link')).toHaveAttribute('href', '/analytics/insights')
  })

  it.each([
    [{ computed_at: '2026-06-14T20:00:00Z' }, /Noch kein Wert|gerade berechnet/],
    [{ ...valid, degraded: 'service_unavailable' }, /gerade berechnet/],
    [{ refused: true, refusal_reason: 'service_unavailable', score: null, level: null }, /gerade berechnet/],
  ])('of %o has a place only if the account had one before', async (extra, text) => {
    vi.mocked(fetchReadiness).mockResolvedValue(readiness(extra))
    const { unmount } = renderPage()
    await section('Letzte Tour')
    await waitFor(() => expect(client.isFetching()).toBe(0))
    expect(screen.queryByRole('region', { name: 'Bereitschaft' })).not.toBeInTheDocument()
    unmount()

    localStorage.setItem('skadia-dashboard-layout:u1', '{"readiness":true}')
    renderPage()
    expect(await within(await section('Bereitschaft')).findByText(text)).toBeInTheDocument()
  })

  it('is forgotten without data', async () => {
    localStorage.setItem('skadia-dashboard-layout:u1', '{"readiness":true}')
    renderPage()
    await waitFor(() =>
      expect(JSON.parse(localStorage.getItem('skadia-dashboard-layout:u1')!)).toEqual({
        picture: true,
        readiness: false,
        hrv: false,
        tasks: 0,
        weight: false,
        training: true,
        flat: false,
      }),
    )
    expect(screen.queryByRole('region', { name: 'Bereitschaft' })).not.toBeInTheDocument()
  })

  it('counts half past twelve at night as today', async () => {
    vi.mocked(fetchReadiness).mockResolvedValue(readiness({ computed_at: '2026-06-14T22:30:00Z' }))
    renderPage()
    expect(await within(await section('Bereitschaft')).findByText('78')).toBeInTheDocument()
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
    expect(await screen.findByText('81')).toBeInTheDocument()
    await act(() => vi.advanceTimersByTimeAsync(200_000))
    expect(fetchReadiness).toHaveBeenCalledTimes(2)
  })
})

describe('HRV', () => {
  it('stands on the scale of the device', async () => {
    vi.mocked(fetchHRVToday).mockResolvedValue(hrv(60.8, { baseline_ms: 50, limits }))
    renderPage()
    const shown = await section('HRV')
    expect(shown).toHaveTextContent('61ms')
    expect(within(shown).getByText('ausgeglichen')).toBeInTheDocument()
    expect(within(shown).getByText('6 Nächte, normal 55 bis 67 ms')).toBeInTheDocument()
    const days = within(shown).getAllByRole('listitem')
    expect(days[2]).toHaveTextContent('Do –')
    expect(days[6]).toHaveTextContent('Mo 61 ms')
    const slider = within(shown).getByRole('slider', { name: 'HRV-Verlauf' })
    fireEvent.keyDown(slider, { key: 'End' })
    expect(slider).toHaveAttribute('aria-valuetext', '61 ms, Mo., 15. Juni')
  })

  it('shows one or two nights without judging them', async () => {
    const days = DAYS.map((date, i) => ({ date, rmssd_ms: i === 0 ? 40 : i === 1 ? 44 : null }))
    vi.mocked(fetchHRVToday).mockResolvedValue(hrv(42, { baseline_ms: 60, limits, days }))
    renderPage()
    const shown = await section('HRV')
    expect(shown).toHaveTextContent('42ms')
    expect(within(shown).getByText('2 Nächte')).toBeInTheDocument()
    expect(within(shown).queryByText('niedrig')).not.toBeInTheDocument()

    vi.mocked(fetchHRVToday).mockResolvedValue(hrv(42, { baseline_ms: 60, days }))
    await act(() => client.invalidateQueries({ queryKey: ['analytics', 'hrv-today'] }))
    await waitFor(() => expect(fetchHRVToday).toHaveBeenCalledTimes(2))
    expect(within(shown).getByText('2 Nächte')).toBeInTheDocument()
  })

  it.each([
    [58.3, 54.9, '6 Nächte, 3 ms höher als sonst bei dir'],
    [50.2, 54.9, '6 Nächte, 5 ms niedriger als sonst bei dir'],
    [50.2, 49.8, '6 Nächte, so hoch wie sonst bei dir'],
    [50.2, null, '6 Nächte'],
  ])('without limits compares %d with %d and does not judge', async (mean, baseline_ms, text) => {
    vi.mocked(fetchHRVToday).mockResolvedValue(hrv(mean, { baseline_ms }))
    renderPage()
    const shown = await section('HRV')
    expect(within(shown).getByText(text)).toBeInTheDocument()
    expect(within(shown).queryByText(/(ausgeglichen|niedrig)$/)).not.toBeInTheDocument()
  })
})

describe('weight', () => {
  const point = (date: string, weight_kg: number) => ({ date, weight_kg, body_fat_pct: null })
  const weights = (...points: ReturnType<typeof point>[]) =>
    vi.mocked(fetchWeightAnalysis).mockResolvedValue({ points, current_kg: 0, change_30d: 0 })

  it('takes the last value of a day and the real number of days', async () => {
    weights(point('2026-06-01', 81), point('2026-06-01', 80), point('2026-06-13', 79.2))
    renderPage()
    const shown = await section('Gewicht')
    expect(within(shown).getByText('79,2 kg')).toBeInTheDocument()
    expect(shown).toHaveTextContent('−0,8 kg in 12 Tagen')
    const slider = within(shown).getByRole('slider', { name: 'Gewichtsverlauf' })
    expect(slider).toHaveAttribute('aria-valuetext', '80,0 kg, Mo., 1. Juni')
    fireEvent.keyDown(slider, { key: 'ArrowRight' })
    expect(slider).toHaveAttribute('aria-valuetext', '79,2 kg, Sa., 13. Juni')
    expect(fetchWeightAnalysis).toHaveBeenCalledWith('from=2026-05-16&to=2026-06-15')
  })

  it('uses the units of the account', async () => {
    Object.assign(account, { units: 'imperial' })
    weights(point('2026-06-01', 80), point('2026-06-13', 79.2))
    renderPage()
    const shown = await section('Gewicht')
    expect(within(shown).getByText('174,6 lb')).toBeInTheDocument()
    expect(shown).toHaveTextContent('−1,8 lb in 12 Tagen')
    expect(within(shown).getByRole('slider')).toHaveAttribute('aria-valuetext', '176,4 lb, Mo., 1. Juni')
  })

  it('has no change with values of a single day', async () => {
    weights(point('2026-06-13', 80), point('2026-06-13', 79.2))
    renderPage()
    const shown = await section('Gewicht')
    expect(within(shown).getByText('79,2 kg')).toBeInTheDocument()
    expect(shown).not.toHaveTextContent('Tag')
  })
})

describe('training', () => {
  it('shows each day and switches all totals at once', async () => {
    const { unmount } = renderPage()
    const shown = await section('Training in 7 Tagen')
    const days = () =>
      within(shown)
        .getAllByRole('listitem')
        .map(day => day.textContent)
    expect(days()[5]).toContain('1:30 h')
    expect(days()[6]).toBe('Heute –')
    fireEvent.click(within(await section('Jahr 2026')).getByRole('button', { name: /Strecke/ }))
    expect(within(shown).getByRole('button', { name: /Strecke/ })).toHaveAttribute('aria-pressed', 'true')
    expect(days()[5]).toContain('18,0 km')
    unmount()
    renderPage()
    expect(within(await section('Training in 7 Tagen')).getByRole('button', { name: /Strecke/ })).toHaveAttribute(
      'aria-pressed',
      'true',
    )
  })

  it('says so if these days have nothing of the chosen kind', async () => {
    vi.mocked(fetchRecentTraining).mockResolvedValue({ ...noTraining, total: sums(1, 1800) })
    localStorage.setItem('skadia-dashboard-measure', 'ascent')
    renderPage()
    const shown = within(await section('Training in 7 Tagen'))
    expect(await shown.findByText(/Kein Aufstieg/)).toBeInTheDocument()
    // The days stay, so that the section keeps its height.
    expect(shown.getAllByRole('listitem')).toHaveLength(7)
  })

  it('is one sentence above the further activities without any training', async () => {
    vi.mocked(fetchRecentTraining).mockResolvedValue(noTraining)
    renderPage()
    expect(await screen.findByText('Kein Training in den letzten 7 Tagen.')).toBeInTheDocument()
    expect(await section('Zuletzt')).toHaveTextContent('Kein Training in den letzten 7 Tagen.')
    expect(screen.queryByRole('region', { name: 'Training in 7 Tagen' })).not.toBeInTheDocument()
  })

  it('has no switch if there is only time, and keeps the choice', async () => {
    localStorage.setItem('skadia-dashboard-measure', 'distance')
    vi.mocked(fetchRecentTraining).mockResolvedValue({ ...noTraining, total: sums(1, 1800) })
    vi.mocked(fetchYearRidge).mockResolvedValue(ridge([ridgeYear(2026, sums(61, 131 * 3600))]))
    renderPage()
    expect(within(await section('Jahr 2026')).getAllByText('131 h')).not.toHaveLength(0)
    await waitFor(() => expect(screen.queryByRole('group')).not.toBeInTheDocument())
    expect(localStorage.getItem('skadia-dashboard-measure')).toBe('distance')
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

  it('are in the order of their urgency and open in place', async () => {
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
    const more = await within(open).findByRole('button', { name: 'Alle 7' })
    const links = () =>
      within(open)
        .getAllByRole('link')
        .map(link => link.getAttribute('href'))
    const all = [
      '/gear/g1?tab=components&component=c4',
      '/gear/g1?tab=components&component=c3',
      '/imports?view=review',
      '/activities?lift_review=pending',
      '/activities?value_review=open',
      '/gear/g1?tab=components&component=c1',
      '/gear/g1?tab=components&component=c2',
    ]
    expect(links()).toEqual(all.slice(0, 4))
    fireEvent.click(more)
    expect(links()).toEqual(all)
    expect(open).toHaveTextContent('1 Import wartet auf deine Entscheidung')
    expect(open).toHaveTextContent('3 Aktivitäten mit unbestätigten Liftfahrten')
    expect(open).toHaveTextContent('kann ihr Anstieg als eigener mitzählen')
    expect(open).toHaveTextContent('1 Aktivität mit auffälligen Werten')
  })

  it('lead to the gear if the server names no more alerts', async () => {
    vi.mocked(fetchMaintenanceAlerts).mockResolvedValue(
      Array.from({ length: 20 }, (_, i) => alert(`c${i}`, `Teil ${i}`, { is_overdue: true })),
    )
    renderPage()
    const open = await section('Offen')
    fireEvent.click(within(open).getByRole('button', { name: 'Alle' }))
    expect(within(open).getAllByRole('link').at(-1)).toHaveAttribute('href', '/gear')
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
  const show = (...years: RidgeYear[]) => vi.mocked(fetchYearRidge).mockResolvedValue(ridge(years))
  const lifts = (total: RidgeYear['total'], deducted: object) => ({
    ...total,
    lifts_deducted: { ...total.lifts_deducted, ...deducted },
  })
  const week = (shown: HTMLElement) => within(shown).getByRole('heading', { level: 3 })

  it('compares with the same day, the whole year before and the strongest year', async () => {
    show(
      ridgeYear(2026, thisYear),
      { ...ridgeYear(2025, sums(189, 9000, 90_000, 86_000, 85_000)), same_day: sums(80, 9000, 9000, 30_000, 29_000) },
      ridgeYear(2022, sums(200, 9000, 90_000, 104_000, 103_000)),
    )
    renderPage()
    const shown = await section('Jahr 2026')
    const ascent = within(shown).getByRole('button', { name: /54\.609 m/ })
    expect(ascent).toHaveTextContent('Aufstieg2025 bis zum selben Tag: 30.000 m')
    expect(within(shown).getByRole('button', { name: /^131 h/ })).toHaveAttribute('aria-pressed', 'true')
    fireEvent.click(ascent)
    expect(shown).toHaveTextContent('2025 insgesamt: 86.000 m. Stärkstes Jahr: 2022 mit 104.000 m.')
    // Years without activities stand between the others.
    expect(within(shown).getByText('2023: 0 m')).toBeInTheDocument()
  })

  it('names the year before once if it was the strongest', async () => {
    show(ridgeYear(2026, sums(1, 3600)), ridgeYear(2025, sums(9, 7200)))
    renderPage()
    const shown = await section('Jahr 2026')
    expect(shown).toHaveTextContent('Stärkstes Jahr: 2025 mit 2 h.')
    expect(shown).not.toHaveTextContent('insgesamt')
  })

  it('compares a single year with nothing', async () => {
    renderPage()
    const shown = await section('Jahr 2026')
    expect(shown).not.toHaveTextContent('2025')
    expect(shown).not.toHaveTextContent('Stärkstes')
  })

  it('shows the last year with an activity as long as the present one is empty', async () => {
    account.today = '2026-01-01'
    show(ridgeYear(2023, thisYear, { 52: 700 }), ridgeYear(2022, thisYear))
    renderPage()
    const shown = await section('Jahr 2023')
    expect(within(shown).getByText('2022: 54.609 m')).toBeInTheDocument()
    expect(shown).not.toHaveTextContent('selben Tag')
    expect(week(shown)).toHaveTextContent('Woche ab 24. Dezember')
    expect(within(shown).getByRole('link')).toHaveAttribute('href', '/activities/2023-52')
  })

  it('is missing if no activity counts', async () => {
    show()
    renderPage()
    await section('Letzte Tour')
    await waitFor(() => expect(client.isFetching()).toBe(0))
    expect(screen.queryByRole('region', { name: /Jahr/ })).not.toBeInTheDocument()
  })

  it('says so and loads again after an error, such as from an older server', async () => {
    vi.mocked(fetchYearRidge).mockRejectedValueOnce(new Error('no'))
    renderPage()
    const message = await screen.findByText(/Jahreswerte konnten nicht geladen/)
    expect(screen.queryByRole('region', { name: /Jahr/ })).not.toBeInTheDocument()
    fireEvent.click(within(message).getByRole('button'))
    expect(await section('Jahr 2026')).toBeInTheDocument()
  })

  it('tells where lifts are left out', async () => {
    const before = ridgeYear(2025, lifts(thisYear, { ascent: true, distance: true }))
    show(ridgeYear(2026, thisYear), before)
    const { unmount } = renderPage()
    const shown = await section('Jahr 2026')
    expect(within(shown).getByText('Aufstieg ohne Lift')).toBeInTheDocument()
    expect(within(shown).getByText('Strecke ohne Lift')).toBeInTheDocument()
    expect(within(shown).getByText('Abstieg')).toBeInTheDocument()
    unmount()

    // Only an older year: the totals above are not marked, but those of the years are.
    show(ridgeYear(2026, thisYear), { ...before, year: 2023 })
    localStorage.setItem('skadia-dashboard-measure', 'ascent')
    renderPage()
    const other = await section('Jahr 2026')
    expect(within(other).getByText('Aufstieg')).toBeInTheDocument()
    expect(other).toHaveTextContent('Alle Jahre ohne Lift.')
    fireEvent.click(within(other).getByRole('button', { name: /Abstieg/ }))
    expect(other).not.toHaveTextContent('ohne Lift')
  })

  it('shows six years and short months on a phone', async () => {
    account.size = { width: 350, height: 300 }
    show(...Array.from({ length: 12 }, (_, i) => ridgeYear(2026 - i, thisYear)))
    renderPage()
    const shown = await section('Jahr 2026')
    expect(within(shown).getByText('2021: 131 h')).toBeInTheDocument()
    expect(within(shown).queryByText('2020: 131 h')).not.toBeInTheDocument()
    expect(within(shown).getAllByText('J')).toHaveLength(3)
  })

  it('shows the chosen week of the newest three years with their biggest tours', async () => {
    localStorage.setItem('skadia-dashboard-measure', 'ascent')
    const years = [2026, 2025, 2024, 2023].map(year => ridgeYear(year, thisYear, { 24: year, 25: 100 }))
    years[1].weeks[0] = { ...years[1].weeks[0], activities: 2, most_descent: '2024-24' }
    years[1].weeks[0] = { ...years[1].weeks[0], ...lifts(years[1].weeks[0], { ascent: true }) }
    show(...years)
    renderPage()
    const shown = await section('Jahr 2026')
    const slider = within(shown).getByRole('slider', { name: 'Wochen des Jahres' })
    const links = () =>
      within(shown)
        .getAllByRole('link')
        .map(link => [link.getAttribute('href'), link.textContent])
    // The present week comes first.
    expect(week(shown)).toHaveTextContent('Woche ab 11. Juni')
    expect(links()).toEqual([
      ['/activities/2026-24', '2026: 2.026 mTour 2026/24'],
      ['/activities/2025-24', '2025: 2.025 m ohne LiftMeister Aufstieg: Tour 2025/24'],
      ['/activities/2024-24', '2024: 2.024 mTour 2024/24'],
    ])
    expect(slider).toHaveAttribute(
      'aria-valuetext',
      'Woche ab 11. Juni, 2026: 2.026 m, 2025: 2.025 m ohne Lift, 2024: 2.024 m',
    )
    fireEvent.keyDown(slider, { key: 'ArrowRight' })
    expect(week(shown)).toHaveTextContent('Woche ab 18. Juni')
    expect(slider).toHaveAttribute('aria-valuenow', '25')
    // The choice stays, so that the links below can be reached.
    fireEvent.blur(slider)
    expect(week(shown)).toHaveTextContent('Woche ab 18. Juni')
    fireEvent.keyDown(slider, { key: 'End' })
    expect(shown).toHaveTextContent('In dieser Woche gibt es in keinem Jahr eine Aktivität.')
    fireEvent.keyDown(slider, { key: 'Home' })
    expect(slider).toHaveAttribute('aria-valuenow', '1')
  })

  it('takes the biggest tour by descent if that is shown', async () => {
    const year = ridgeYear(2026, thisYear, { 23: 900, 24: 800 })
    year.weeks[1].most_descent = '2026-23'
    show(year)
    localStorage.setItem('skadia-dashboard-measure', 'descent')
    renderPage()
    expect(within(await section('Jahr 2026')).getByRole('link')).toHaveAttribute('href', '/activities/2026-23')
  })

  it('names by what the biggest tour of a week was chosen', async () => {
    const year = ridgeYear(2026, thisYear, { 23: 0, 24: 800 })
    year.weeks = year.weeks.map(week => ({ ...week, activities: 2 }))
    show(year)
    renderPage()
    const shown = await section('Jahr 2026')
    const link = () => within(shown).getByRole('link')
    // Time and distance do not choose another tour than ascent.
    expect(link()).toHaveTextContent('Meister Aufstieg: Tour 2026/24')
    fireEvent.click(within(shown).getByRole('button', { name: /Abstieg/ }))
    expect(link()).toHaveTextContent('Meister Abstieg: Tour 2026/24')
    fireEvent.keyDown(within(shown).getByRole('slider'), { key: 'ArrowLeft' })
    expect(link()).toHaveTextContent('Größte Tour: Tour 2026/23')
  })

  it('offers what only an earlier year has', async () => {
    vi.mocked(fetchRecentTraining).mockResolvedValue({ ...noTraining, total: sums(1, 1800) })
    show(ridgeYear(2026, sums(5, 18_000)), ridgeYear(2025, sums(5, 18_000, 90_000, 1200, 0), { 24: 1200 }))
    renderPage()
    const shown = await section('Jahr 2026')
    expect(within(shown).getAllByRole('button')).toHaveLength(3)
    expect(within(shown).getByRole('button', { name: /Strecke/ })).toBeInTheDocument()
    fireEvent.click(within(shown).getByRole('button', { name: /Aufstieg/ }))
    expect(shown).toHaveTextContent('Stärkstes Jahr: 2025 mit 1.200 m.')
  })
})

describe('first summits', () => {
  const summit = (osm_id: number, name: string, first_visit_day: string | undefined, extra = {}) =>
    ({
      osm_type: 'N',
      osm_id,
      name,
      category: 'summit',
      unnamed: false,
      elevation_m: 2000,
      first_visit: `${first_visit_day}T12:00:00Z`,
      first_visit_day,
      ...extra,
    }) as never
  const region = () => screen.queryByRole('region', { name: 'Zum ersten Mal oben, 2026' })

  it('are those of the year with a name, the newest first', async () => {
    account.capabilities = { geo_poi_enrichment: true }
    vi.mocked(fetchSummitCollection).mockResolvedValue([
      summit(1, 'Erster', '2026-01-01', { first_visit: '2025-12-31T23:30:00Z' }),
      summit(2, 'Zweiter', '2026-05-02', { elevation_m: null }),
      summit(3, 'Vorjahr', '2025-12-31'),
      summit(4, 'Ein Pass', '2026-05-01', { category: 'pass' }),
      summit(5, 'Ohne Namen', '2026-05-01', { unnamed: true }),
      summit(6, 'Alter Server', undefined),
    ])
    renderPage()
    const shown = await section('Zum ersten Mal oben, 2026')
    expect(
      within(shown)
        .getAllByRole('listitem')
        .map(item => item.textContent),
    ).toEqual(['Zweiter2. Mai', 'Erster2.000 m, 1. Jan.'])
    expect(within(shown).queryByRole('link')).not.toBeInTheDocument()
  })

  it('lead to the collection if there are more than five', async () => {
    account.capabilities = { geo_poi_enrichment: true }
    vi.mocked(fetchSummitCollection).mockResolvedValue(
      Array.from({ length: 6 }, (_, i) => summit(i, `Gipfel ${i}`, `2026-05-0${i + 1}`)),
    )
    renderPage()
    const shown = await section('Zum ersten Mal oben, 2026')
    expect(within(shown).getAllByRole('listitem')).toHaveLength(5)
    expect(within(shown).getByRole('link', { name: 'Weitere' })).toHaveAttribute('href', '/summits')
  })

  it('are missing without a new one or without the data, and say when they could not be loaded', async () => {
    const { unmount } = renderPage()
    await section('Jahr 2026')
    expect(fetchSummitCollection).not.toHaveBeenCalled()
    expect(region()).not.toBeInTheDocument()
    unmount()
    account.capabilities = { geo_poi_enrichment: true }
    vi.mocked(fetchSummitCollection).mockRejectedValue(new Error('no'))
    renderPage()
    expect(await screen.findByText(/Gipfel konnten nicht geladen/)).toBeInTheDocument()
    expect(region()).not.toBeInTheDocument()
  })
})

describe('earlier years', () => {
  it('show the biggest tours of this time, whatever week is chosen', async () => {
    localStorage.setItem('skadia-dashboard-measure', 'ascent')
    vi.mocked(fetchYearRidge).mockResolvedValue(
      ridge([ridgeYear(2026, thisYear, { 24: 500 }), ridgeYear(2025, thisYear, { 23: 600, 40: 900 })]),
    )
    renderPage()
    const shown = await section('Um diese Zeit in früheren Jahren')
    fireEvent.keyDown(screen.getByRole('slider', { name: 'Wochen des Jahres' }), { key: 'End' })
    const tours = within(shown).getAllByRole('link')
    expect(tours).toHaveLength(1)
    expect(tours[0]).toHaveAttribute('href', '/activities/2025-23')
    expect(tours[0]).toHaveTextContent('Tour 2025/2320. Juni 2025, 600 m')
    await waitFor(() => expect(fetchTrackPreviews).toHaveBeenCalledWith(['2025-23'], { includeLine: true }))
  })

  it('are missing without a tour', async () => {
    renderPage()
    await section('Jahr 2026')
    expect(screen.queryByRole('region', { name: /früheren Jahren/ })).not.toBeInTheDocument()
  })
})

describe('arrangement', () => {
  const columns = (three: boolean) =>
    vi.stubGlobal('matchMedia', (query: string) => ({
      matches: three && query === '(min-width: 80rem)',
      addEventListener() {},
      removeEventListener() {},
    }))
  afterEach(() => void vi.unstubAllGlobals())

  const order = () => screen.getAllByRole('region').map(region => region.querySelector('h2')?.textContent)

  it('moves training to the side without readiness and HRV', async () => {
    columns(true)
    renderPage()
    await section('Training in 7 Tagen')
    await section('Zuletzt')
    const names = order()
    expect(names.indexOf('Training in 7 Tagen')).toBeLessThan(names.indexOf('Zuletzt'))
    expect(screen.getByRole('region', { name: 'Zuletzt' })).toHaveClass('xl:col-span-3')
    expect(screen.getByRole('region', { name: 'Training in 7 Tagen' }).parentElement).not.toHaveClass('xl:row-span-2')
  })

  const alone = (name: string) => screen.getByRole('region', { name }).parentElement

  it('goes on at the side with HRV alone, and gives the list both columns without training', async () => {
    columns(true)
    vi.mocked(fetchHRVToday).mockResolvedValue({ mean_ms: 61, baseline_ms: 57 } as HRVToday)
    vi.mocked(fetchWeightAnalysis).mockResolvedValue({ points: [{ date: '2026-06-14', weight_kg: 70 }] } as never)
    vi.mocked(fetchImportQueueCount).mockResolvedValue(2)
    vi.mocked(fetchRecentTraining).mockResolvedValue(noTraining)
    vi.mocked(fetchMaintenanceAlerts).mockResolvedValue(
      [1, 2, 3, 4, 5].map(i => ({
        interval_id: `i${i}`,
        gear_id: 'g',
        gear_name: 'Testrad',
        interval_name: 'Prüfen',
        interval_type: 'distance_m',
        is_overdue: true,
        current_value: 2,
        threshold_value: 1,
      })) as never,
    )
    renderPage()
    for (const name of ['HRV', 'Offen', 'Zuletzt']) await section(name)
    await waitFor(() => expect(alone('HRV')).toHaveClass('xl:row-span-2'))
    expect(order().slice(0, 5)).toEqual(['Testrunde', 'HRV', 'Gewicht', 'Offen', 'Zuletzt'])
    expect(alone('Offen')).toBe(alone('HRV'))
    expect(screen.getByRole('region', { name: 'HRV' })).not.toHaveClass('xl:flex-1')
    expect(screen.getByRole('region', { name: 'Zuletzt' })).toHaveClass('xl:col-span-2')
    // The side is not high enough for a high picture.
    expect(alone('Zuletzt')?.className).toContain('460px')
  })

  it('places a side with little in it below the picture', async () => {
    columns(true)
    vi.mocked(fetchHRVToday).mockResolvedValue({ mean_ms: 61, baseline_ms: 57 } as HRVToday)
    vi.mocked(fetchRecentTraining).mockResolvedValue(noTraining)
    renderPage()
    await section('HRV')
    await waitFor(() => expect(screen.getByRole('region', { name: 'Letzte Tour' })).toHaveClass('xl:col-span-3'))
    expect(screen.getByRole('region', { name: 'Zuletzt' })).toHaveClass('xl:col-span-2')
    expect(alone('HRV')).not.toHaveClass('xl:row-span-2')
  })

  it('has the same order on the page as on the screen below three columns', async () => {
    columns(false)
    vi.mocked(fetchHRVToday).mockResolvedValue({ mean_ms: 61, baseline_ms: 57 } as HRVToday)
    vi.mocked(fetchWeightAnalysis).mockRejectedValue(new Error('no'))
    vi.mocked(fetchMaintenanceAlerts).mockRejectedValue(new Error('no'))
    renderPage()
    for (const name of ['HRV', 'Gewicht', 'Training in 7 Tagen', 'Zuletzt', 'Offen']) await section(name)
    expect(order().slice(0, 6)).toEqual(['Testrunde', 'HRV', 'Gewicht', 'Training in 7 Tagen', 'Zuletzt', 'Offen'])
  })

  it('gets along with the answers of an older server', async () => {
    const { lifts_deducted: _, ...rest } = tour.without_lifts
    const net = { ...rest, deducted: true }
    vi.mocked(fetchLatest).mockResolvedValue({ tour: { ...tour, without_lifts: net } })
    vi.mocked(fetchTrackPreviews).mockResolvedValue({ items: [activity('a', 'A', { without_lifts: net })], total: 1 })
    localStorage.setItem('skadia-dashboard-measure', 'distance')
    vi.mocked(fetchHRVToday).mockResolvedValue({ mean_ms: 61, baseline_ms: 57 } as HRVToday)
    renderPage()
    expect(await section('HRV')).toHaveTextContent('61ms')
    expect(await section('Letzte Tour')).toHaveTextContent('18,0 km')
    // It tells that lift rides are left out, but not from which value.
    expect(within(await section('Letzte Tour')).getByText('ohne Lift')).toBeInTheDocument()
    await waitFor(async () => expect(await section('Zuletzt')).toHaveTextContent('18,0 km, ohne Lift'))
    expect(screen.queryByText(/konnte nicht/)).not.toBeInTheDocument()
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
