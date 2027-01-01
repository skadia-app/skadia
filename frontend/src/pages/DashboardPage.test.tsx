import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { fetchActivities, fetchLatest, type LatestActivity, type LatestTour } from '@/api/activities'
import {
  fetchHRVToday,
  fetchLifetimeStats,
  fetchReadiness,
  fetchRecentTraining,
  fetchWeightAnalysis,
  fetchYearlyOverview,
  type HRVToday,
  type RecentTraining,
} from '@/api/analytics'
import { fetchAreaMap, type AreaMap } from '@/api/areaMap'
import { ApiError, apiDownload } from '@/api/client'
import { fetchMaintenanceAlerts } from '@/api/gear'
import { fetchTrackPreviews } from '@/api/heatmap'
import { fetchImportQueueCount } from '@/api/importQueue'
import { i18n } from '@/i18n/i18n'
import DashboardPage from './DashboardPage'

const account = vi.hoisted(() => ({
  locale: 'de',
  units: 'metric',
  timezone: 'Europe/Vienna',
  today: '2026-06-15',
  user: { user_id: 'u1' },
}))

vi.mock('@/providers/UserProvider', () => ({ useUser: () => account, useAccountToday: () => account.today }))
vi.mock('@/api/activities', () => ({ fetchActivities: vi.fn(), fetchLatest: vi.fn() }))
vi.mock('@/api/areaMap', () => ({ fetchAreaMap: vi.fn() }))
vi.mock('@/api/heatmap', () => ({ fetchTrackPreviews: vi.fn() }))
vi.mock('@/api/gear', () => ({ fetchMaintenanceAlerts: vi.fn() }))
vi.mock('@/api/importQueue', () => ({ fetchImportQueueCount: vi.fn() }))
vi.mock('@/api/analytics', () => ({
  fetchHRVToday: vi.fn(),
  fetchReadiness: vi.fn(),
  fetchRecentTraining: vi.fn(),
  fetchWeightAnalysis: vi.fn(),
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

  it('shows a flat tour without terrain and with its average speed', async () => {
    vi.mocked(fetchLatest).mockResolvedValue({
      tour: {
        ...tour,
        avg_speed_ms: 5,
        without_lifts: { distance_m: 18000, elevation_gain_m: 90, elevation_loss_m: 88, lifts_deducted: none },
        lines: [tour.lines[0].map(([lng, lat, distance], i) => [lng, lat, distance, 50 + i * 40])],
      },
      activity: null,
    })
    renderPage()
    const shown = await section('Letzte Tour')
    expect(await within(shown).findByText('<b>Testdorf</b>')).toBeInTheDocument()
    expect(within(shown).getByText('18,0 km/h')).toBeInTheDocument()
    expect(within(shown).queryByText(/Aufstieg/)).not.toBeInTheDocument()
    expect(within(shown).queryByText('Testkopf')).not.toBeInTheDocument()
    expect(apiDownload).not.toHaveBeenCalled()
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
        open: false,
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
    expect(await within(await section('Training in 7 Tagen')).findByText(/Kein Aufstieg/)).toBeInTheDocument()
  })

  it('has one sentence without any training', async () => {
    vi.mocked(fetchRecentTraining).mockResolvedValue(noTraining)
    renderPage()
    const shown = await section('Training in 7 Tagen')
    expect(within(shown).getByText('Kein Training in diesen Tagen.')).toBeInTheDocument()
    expect(within(shown).queryByRole('button')).not.toBeInTheDocument()
  })

  it('has no switch if there is only time, and keeps the choice', async () => {
    localStorage.setItem('skadia-dashboard-measure', 'distance')
    vi.mocked(fetchRecentTraining).mockResolvedValue({ ...noTraining, total: sums(1, 1800) })
    vi.mocked(fetchLifetimeStats).mockResolvedValue(
      stats({ total_distance_m: 0, total_elevation_m: 0, total_elevation_loss_m: 0 }),
    )
    renderPage()
    expect(within(await section('Jahr 2026')).getByText('131 h')).toBeInTheDocument()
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
  it('compares with the same day a year before', async () => {
    vi.mocked(fetchLifetimeStats).mockImplementation(async params =>
      params.startsWith('from=2026')
        ? stats()
        : stats({ total_activities: 189, total_elevation_m: 30_000, total_elevation_loss_m: 29_000 }),
    )
    renderPage()
    const shown = await section('Jahr 2026')
    expect(within(shown).getByRole('button', { name: /54\.609 m/ })).toHaveTextContent(
      'Aufstieg2025 bis zum selben Tag: 30.000 m',
    )
    expect(within(shown).getByRole('button', { name: /^131 h/ })).toHaveAttribute('aria-pressed', 'true')
    expect(fetchLifetimeStats).toHaveBeenCalledWith('from=2026-01-01&to=2026-06-15')
    expect(fetchLifetimeStats).toHaveBeenCalledWith('from=2025-01-01&to=2025-06-15')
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
    expect(within(await section('Jahr 2023')).getByText('2022: 54.609 m')).toBeInTheDocument()
    expect(fetchLifetimeStats).toHaveBeenCalledWith('from=2022-01-01&to=2022-12-31')
  })

  it('is missing if no activity counts', async () => {
    vi.mocked(fetchLifetimeStats).mockResolvedValue(stats({ total_activities: 0 }))
    renderPage()
    await section('Letzte Tour')
    await waitFor(() => expect(client.isFetching()).toBe(0))
    expect(screen.queryByRole('region', { name: /Jahr/ })).not.toBeInTheDocument()
  })

  it('says so as well if only the total of the year before leaves out lifts', async () => {
    vi.mocked(fetchLifetimeStats).mockImplementation(async params =>
      params.startsWith('from=2026')
        ? stats()
        : stats({ lifts_deducted: { distance: true, ascent: true, descent: false } }),
    )
    renderPage()
    const shown = await section('Jahr 2026')
    expect(within(shown).getByText('Aufstieg ohne Lift')).toBeInTheDocument()
    expect(within(shown).getByText('Strecke ohne Lift')).toBeInTheDocument()
    expect(within(shown).getByText('Abstieg')).toBeInTheDocument()
  })

  it('does not compare with an empty year and tells for each total whether lifts are left out', async () => {
    vi.mocked(fetchLifetimeStats).mockImplementation(async params =>
      params.startsWith('from=2026')
        ? stats({ lifts_deducted: { distance: false, ascent: true, descent: false } })
        : stats({ total_activities: 0 }),
    )
    renderPage()
    const shown = await section('Jahr 2026')
    expect(within(shown).getByText('Aufstieg ohne Lift')).toBeInTheDocument()
    expect(within(shown).getByText('Strecke')).toBeInTheDocument()
    expect(shown).not.toHaveTextContent('2025')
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
    expect(screen.getByRole('region', { name: 'Zuletzt' })).toHaveClass('xl:col-span-2')
    expect(screen.getByRole('region', { name: 'Training in 7 Tagen' }).parentElement).toHaveClass('xl:row-span-2')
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
