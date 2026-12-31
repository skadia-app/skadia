import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import type { ComponentProps, ReactNode } from 'react'
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import type { Activity } from '@/api/types'
import type { Capabilities } from '@/api/routes'
import { valueCheckQueryKey } from '@/lib/valueCheckQueryKeys'
import { ToastProvider } from '@/lib/toast'
import { ToastContainer } from '@/components/Toast'

const activityDetailMocks = vi.hoisted(() => ({
  chartProps: vi.fn(),
  mapProps: vi.fn(),
  broken: '' as '' | 'chart' | 'map',
  realLiftSection: false,
  toggleResolved: vi.fn(),
  toggleRejected: vi.fn(),
  capabilities: {
    features: {
      geo_poi_enrichment: { configured: true, available: true },
      surface_enrichment: { configured: true, available: true },
      osm_lift_snap: { configured: true, available: true },
    },
  } as Capabilities,
}))

vi.mock('@/lib/auth', () => ({
  apiFetch: vi.fn(),
}))

vi.mock('@/api/activities', () => ({
  fetchActivity: vi.fn(),
  fetchActivityStreams: vi.fn(),
  fetchActivitySensors: vi.fn(),
  fetchActivityLaps: vi.fn(),
  fetchActivitySplits: vi.fn(),
  fetchActivityLengths: vi.fn(),
  fetchActivityClimbPro: vi.fn(),
  getZoneDistribution: vi.fn(),
  fetchActivitySets: vi.fn(),
  fetchActivityJumps: vi.fn(),
  fetchActivityEvents: vi.fn(),
  fetchDiveInfo: vi.fn(),
  fetchChildActivities: vi.fn(),
}))

vi.mock('@/api/workouts', () => ({ fetchWorkout: vi.fn() }))
vi.mock('@/api/recordingGroups', () => ({ fetchRecordingGroup: vi.fn() }))
vi.mock('@/api/settings', () => ({ getWeatherSettings: vi.fn() }))
vi.mock('@/api/tags', () => ({ fetchTags: vi.fn() }))
vi.mock('@/api/activityPhotos', () => ({ uploadActivityPhoto: vi.fn() }))
vi.mock('@/api/enrichment', () => ({
  fetchGeoTags: vi.fn(),
  fetchStops: vi.fn(),
  fetchActivityClimbs: vi.fn(async () => []),
}))
vi.mock('@/api/bestEfforts', () => ({ fetchActivityBestEfforts: vi.fn() }))
vi.mock('@/api/trackSummary', () => ({ useActivityTrackSummary: vi.fn(), useActivityTrackSummaries: vi.fn(() => []) }))
vi.mock('@/hooks/useCapabilities', () => ({
  useCapabilities: () => ({
    data: activityDetailMocks.capabilities,
  }),
}))

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => ({ locale: 'de', units: 'metric' }),
  useCurrentUserId: () => 'user-1',
}))

vi.mock('@/hooks/useStickyHighlight', () => ({
  useStickyHighlight: () => ({
    sticky: null,
    effective: null,
    setHover: vi.fn(),
    handleClick: vi.fn(),
  }),
}))

vi.mock('@/components/LiftSection', async () => {
  const React = await vi.importActual<typeof import('react')>('react')
  const actual = await vi.importActual<typeof import('@/components/LiftSection')>('@/components/LiftSection')
  return {
    default: (props: ComponentProps<typeof actual.default>) =>
      activityDetailMocks.realLiftSection
        ? React.createElement(actual.default, props)
        : React.createElement(
            'button',
            {
              type: 'button',
              onClick: () => {
                void props
                  .onToggleExclude(true)
                  .then(activityDetailMocks.toggleResolved, activityDetailMocks.toggleRejected)
              },
            },
            'toggle lift exclusion',
          ),
  }
})

vi.mock('@/components/lift/LiftReviewModal', () => ({ default: () => null }))
vi.mock('@/components/ActivityLocationTagSection', () => ({ default: () => null }))
vi.mock('@/components/ActivityCharts', () => ({
  default: (props: ComponentProps<typeof import('@/components/ActivityCharts').default>) => {
    if (activityDetailMocks.broken === 'chart') throw new Error('chart failed')
    activityDetailMocks.chartProps(props)
    return (
      <>
        <output>
          {props.activityId}-{props.highlightRange ? 'highlighted' : 'clear'}
        </output>
        <button onClick={() => props.onSpeedModeChange?.('pace')}>pace mode</button>
        <button onClick={() => props.onSpeedModeChange?.('speed')}>speed mode</button>
        <button onClick={() => props.onHover?.(0)}>hover chart</button>
      </>
    )
  },
}))
vi.mock('@/components/MapFullscreen', () => ({ default: () => null }))
vi.mock('@/components/WeatherBadge', () => ({ default: () => null }))
vi.mock('@/components/GeoTagsList', () => ({ default: () => null }))
vi.mock('@/components/ActivityPhotoSection', () => ({ default: () => null }))
vi.mock('@/components/LapTable', () => ({ default: () => null }))
vi.mock('@/components/SplitTable', () => ({
  default: ({ sportType, subType }: ComponentProps<typeof import('@/components/SplitTable').default>) => (
    <output data-testid="measurement-table">
      splits:{sportType}:{subType ?? ''}
    </output>
  ),
}))
vi.mock('@/components/SwimLengthTable', () => ({
  default: () => <output data-testid="measurement-table">lengths</output>,
}))
vi.mock('@/components/ClimbProChart', () => ({ default: () => null }))
vi.mock('@/components/IntervalSection', () => ({ default: () => null }))
vi.mock('@/components/StopsSection', () => ({ default: () => null }))
vi.mock('@/components/SurfacesSection', () => ({ default: () => <div data-testid="surfaces" /> }))
vi.mock('@/components/EnrichmentStatusSection', () => ({
  default: ({
    hiddenModules,
    onToggleModule,
  }: ComponentProps<typeof import('@/components/EnrichmentStatusSection').default>) => (
    <button onClick={() => onToggleModule('surfaces')}>
      {hiddenModules.has('surfaces') ? 'show surfaces' : 'hide surfaces'}
    </button>
  ),
}))
vi.mock('@/components/ActivitySegments', () => ({ default: () => null }))
vi.mock('@/components/DetectedLapsTable', () => ({ default: () => null }))
vi.mock('@/components/analytics/RouteSimilarityCard', () => ({ default: () => null }))
vi.mock('@/components/RunningFormCard', () => ({ RunningFormCard: () => null }))
vi.mock('@/components/activity/MultisportSection', () => ({ default: () => null }))
vi.mock('@/components/activity/MultisportMap', () => ({ MultisportMap: () => null }))
vi.mock('@/components/activity/MultisportEnrichments', () => ({ default: () => null }))
vi.mock('@/components/activity/PiPMap', () => ({
  PiPMap: () => {
    if (activityDetailMocks.broken === 'map') throw new Error('map failed')
    return null
  },
}))
vi.mock('@/components/activity/ChartTabs', () => ({
  ChartTabs: ({ children }: { children: (tab: string) => ReactNode }) => children('overview'),
}))
vi.mock('@/components/activity/StatsGrid', () => ({ StatsGrid: () => null }))
vi.mock('@/components/activity/RunningDynamicsStats', () => ({ RunningDynamicsStats: () => null }))
vi.mock('@/components/activity/DiveStats', () => ({ DiveStats: () => null }))
vi.mock('@/components/activity/DiveGasTable', () => ({ DiveGasTable: () => null }))
vi.mock('@/components/activity/DataCorrectionsDialog', () => ({ DataCorrectionsDialog: () => null }))
vi.mock('@/components/activity/VisibilitySettings', () => ({ VisibilitySettings: () => null }))
vi.mock('@/components/activity/SunInfo', () => ({ SunInfo: () => null }))
vi.mock('@/components/activity/LocationLine', () => ({ LocationLine: () => null }))
vi.mock('@/components/activity/StrengthSetsTable', () => ({ StrengthSetsTable: () => null }))
vi.mock('@/components/activity/WorkoutOverview', () => ({ WorkoutOverview: () => null }))
vi.mock('@/components/activity/BallSportStats', () => ({ BallSportStats: () => null }))
vi.mock('@/components/activity/JumpSection', () => ({ JumpSection: () => null }))
vi.mock('@/components/activity/RadarSummary', () => ({ RadarSummary: () => null }))
vi.mock('@/components/activity/RadarDensityChart', () => ({ RadarDensityChart: () => null }))
vi.mock('@/components/activity/SensorList', () => ({ SensorList: () => null }))
vi.mock('@/components/activity/TrackMap', () => ({
  default: (props: ComponentProps<typeof import('@/components/activity/TrackMap').default>) => {
    if (activityDetailMocks.broken === 'map') throw new Error('map failed')
    activityDetailMocks.mapProps(props)
    return null
  },
}))
vi.mock('@/api/gear', () => ({ fetchGear: vi.fn(async () => []) }))
vi.mock('@/components/activity/ZoneDistributionChart', () => ({ default: () => null }))
vi.mock('@/components/activity/HealthContextCards', () => ({ HealthContextCards: () => null }))
vi.mock('@/components/track-summary/StatsRow', () => ({ default: () => null }))
vi.mock('@/components/track-summary/TrackSummary', async () => {
  const React = await vi.importActual<typeof import('react')>('react')
  return {
    default: ({ summary, children }: { summary?: unknown; children?: ReactNode }) =>
      React.createElement('div', null, summary === undefined ? 'track summary loading' : children),
    buildStatsRowProps: vi.fn(() => ({})),
  }
})

import {
  fetchActivity,
  fetchActivityStreams,
  fetchActivitySensors,
  fetchActivityLaps,
  fetchActivitySplits,
  fetchActivityLengths,
  fetchActivityClimbPro,
  getZoneDistribution,
  fetchActivitySets,
  fetchActivityJumps,
  fetchActivityEvents,
  fetchDiveInfo,
  fetchChildActivities,
} from '@/api/activities'
import { uploadActivityPhoto } from '@/api/activityPhotos'
import { fetchWorkout } from '@/api/workouts'
import { fetchRecordingGroup } from '@/api/recordingGroups'
import { getWeatherSettings } from '@/api/settings'
import { fetchGear } from '@/api/gear'
import { fetchTags } from '@/api/tags'
import { fetchGeoTags, fetchStops } from '@/api/enrichment'
import { fetchActivityBestEfforts } from '@/api/bestEfforts'
import { useActivityTrackSummary } from '@/api/trackSummary'
import { apiFetch } from '@/lib/auth'
import ActivityDetailPage from './ActivityDetailPage'
import { i18n } from '@/i18n/i18n'

const mockFetchActivity = fetchActivity as ReturnType<typeof vi.fn>
const mockFetchActivityStreams = fetchActivityStreams as ReturnType<typeof vi.fn>
const mockFetchActivitySensors = fetchActivitySensors as ReturnType<typeof vi.fn>
const mockFetchActivityLaps = fetchActivityLaps as ReturnType<typeof vi.fn>
const mockFetchActivitySplits = fetchActivitySplits as ReturnType<typeof vi.fn>
const mockFetchActivityLengths = fetchActivityLengths as ReturnType<typeof vi.fn>
const mockFetchActivityClimbPro = fetchActivityClimbPro as ReturnType<typeof vi.fn>
const mockGetZoneDistribution = getZoneDistribution as ReturnType<typeof vi.fn>
const mockFetchActivitySets = fetchActivitySets as ReturnType<typeof vi.fn>
const mockFetchActivityJumps = fetchActivityJumps as ReturnType<typeof vi.fn>
const mockFetchActivityEvents = fetchActivityEvents as ReturnType<typeof vi.fn>
const mockFetchDiveInfo = fetchDiveInfo as ReturnType<typeof vi.fn>
const mockFetchChildActivities = fetchChildActivities as ReturnType<typeof vi.fn>
const mockFetchWorkout = fetchWorkout as ReturnType<typeof vi.fn>
const mockFetchRecordingGroup = fetchRecordingGroup as ReturnType<typeof vi.fn>
const mockGetWeatherSettings = getWeatherSettings as ReturnType<typeof vi.fn>
const mockFetchTags = fetchTags as ReturnType<typeof vi.fn>
const mockFetchGeoTags = fetchGeoTags as ReturnType<typeof vi.fn>
const mockFetchStops = fetchStops as ReturnType<typeof vi.fn>
const mockFetchActivityBestEfforts = fetchActivityBestEfforts as ReturnType<typeof vi.fn>
const mockUseActivityTrackSummary = useActivityTrackSummary as ReturnType<typeof vi.fn>
const mockApiFetch = apiFetch as ReturnType<typeof vi.fn>

function makeActivity(): Activity {
  return {
    id: 'act-1',
    user_id: 'user-1',
    title: 'Lift Test',
    sport_type: 'cycling',
    sub_type: null,
    started_at: '2026-05-12T08:00:00Z',
    elapsed_time_s: 3600,
    distance_m: null,
    elevation_gain_m: null,
    elevation_loss_m: null,
    has_gps: false,
    is_electric: false,
    is_commute: false,
    is_indoor: false,
    is_virtual: false,
    tags: [],
    visibility: 'private',
    enrichment_status: 'pending',
    needs_classification: false,
    created_at: '2026-05-12T08:00:00Z',
    updated_at: '2026-05-12T08:00:00Z',
    lift_count: 1,
    lift_distance_m: 1000,
    lift_ascent_m: 0,
    lift_descent_m: 200,
    lift_duration_s: 300,
    exclude_lift_subtraction: false,
  }
}

function Address() {
  return <output data-testid="address">{useLocation().pathname}</output>
}

function wrapper(queryClient: QueryClient, id = 'act-1') {
  return ({ children }: { children: ReactNode }) => (
    <ToastProvider>
      <QueryClientProvider client={queryClient}>
        <MemoryRouter initialEntries={[`/activities/${id}`]}>
          <Address />
          <Routes>
            <Route path="/activities/:id" element={children} />
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>
      <ToastContainer />
    </ToastProvider>
  )
}

describe('ActivityDetailPage', () => {
  afterEach(() => {
    activityDetailMocks.broken = ''
    vi.restoreAllMocks()
  })

  beforeEach(async () => {
    activityDetailMocks.realLiftSection = false
    await i18n.changeLanguage('de')
    vi.clearAllMocks()
    localStorage.clear()
    activityDetailMocks.capabilities = {
      features: {
        geo_poi_enrichment: { configured: true, available: true },
        surface_enrichment: { configured: true, available: true },
        osm_lift_snap: { configured: true, available: true },
      },
    }
    global.IntersectionObserver = class {
      constructor(_callback: IntersectionObserverCallback, _options?: IntersectionObserverInit) {}
      observe() {}
      disconnect() {}
      unobserve() {}
    } as unknown as typeof IntersectionObserver

    mockFetchActivity.mockResolvedValue(makeActivity())
    mockFetchActivityStreams.mockResolvedValue([])
    mockFetchActivitySensors.mockResolvedValue([])
    mockFetchActivityLaps.mockResolvedValue([])
    mockFetchActivitySplits.mockResolvedValue({ splits: [], summaries: [] })
    mockFetchActivityLengths.mockResolvedValue([])
    mockFetchActivityClimbPro.mockResolvedValue([])
    mockGetZoneDistribution.mockResolvedValue({ hr_zones: [], power_zones: [] })
    mockFetchActivitySets.mockResolvedValue([])
    mockFetchActivityJumps.mockResolvedValue([])
    mockFetchActivityEvents.mockResolvedValue([])
    mockFetchDiveInfo.mockResolvedValue(null)
    mockFetchChildActivities.mockResolvedValue([])
    mockFetchWorkout.mockResolvedValue(null)
    mockFetchRecordingGroup.mockResolvedValue(null)
    mockGetWeatherSettings.mockResolvedValue({ display_fields: [] })
    mockFetchTags.mockResolvedValue([])
    mockFetchGeoTags.mockResolvedValue([])
    mockFetchStops.mockResolvedValue([])
    mockFetchActivityBestEfforts.mockResolvedValue({ best_efforts: [], near_misses: [] })
    mockUseActivityTrackSummary.mockReturnValue({ data: null, isError: false, isLoading: false })
    mockApiFetch.mockImplementation(async (url: string, init?: RequestInit) => {
      if (url === '/api/v1/activities/act-1' && init?.method === 'PATCH') {
        return new Response('patch failed', {
          status: 500,
          headers: { 'Content-Type': 'text/plain' },
        })
      }
      if (url.includes('/lifts/candidates')) {
        return new Response('[]', {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        })
      }
      return new Response('{}', {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      })
    })
  })

  it.each([{ id: 'different' }, { user_id: 'another' }])('rejects mismatched recording details %o', async mismatch => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } })
    client.setQueryData(['activity', 'act-1'], { ...makeActivity(), ...mismatch, recording_group_id: 'group-1' })
    render(<ActivityDetailPage />, { wrapper: wrapper(client) })
    expect(screen.queryByText(i18n.t('activityDetail.overview.metrics'))).toBeNull()
    expect(mockFetchRecordingGroup).not.toHaveBeenCalled()
  })

  it.each([{ id: 'different' }, { user_id: 'another' }, { members: [{ activity_id: 'act-2' }] }])(
    'rejects unrelated groups before sibling prefetch %o',
    mismatch => {
      const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } })
      client.setQueryData(['activity', 'act-1'], { ...makeActivity(), recording_group_id: 'group-1' })
      client.setQueryData(['recording-group', 'group-1'], {
        id: 'group-1',
        user_id: 'user-1',
        members: [{ activity_id: 'act-1' }, { activity_id: 'act-2', source_device: 'Other' }],
        ...mismatch,
      })
      render(<ActivityDetailPage />, { wrapper: wrapper(client) })
      expect(screen.queryByRole('button', { name: 'Other' })).toBeNull()
      expect(mockFetchActivity).not.toHaveBeenCalledWith('act-2')
      expect(mockFetchActivityStreams).not.toHaveBeenCalledWith('act-2')
    },
  )

  it('observes the canonical correction keys and only prefetches siblings on an uppercase route', () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const id = 'abcdef00-0000-4000-8000-000000000001'
    const sibling = 'abcdef00-0000-4000-8000-000000000002'
    client.setQueryData(['activity', id], { ...makeActivity(), id, recording_group_id: 'pair' })
    client.setQueryData(['activity-streams', id], [])
    client.setQueryData(['recording-group', 'pair'], {
      id: 'pair',
      user_id: 'user-1',
      members: [{ activity_id: id, source_device: 'Watch' }, { activity_id: sibling }],
    })
    render(<ActivityDetailPage />, { wrapper: wrapper(client, id.toUpperCase()) })
    expect(screen.getByRole('button', { name: 'Watch' })).toHaveAttribute('aria-current', 'page')
    for (const key of [['activity', id], valueCheckQueryKey(id)]) {
      expect(client.getQueryCache().find({ queryKey: key })?.isActive()).toBe(true)
      expect(client.getQueryState([key[0], id.toUpperCase()])).toBeUndefined()
    }
    expect(mockFetchActivity.mock.calls).toEqual([[sibling]])
    expect(mockFetchActivityStreams.mock.calls).toEqual([[sibling]])
  })

  it('follows the tag of another recording back to the one it was opened with', async () => {
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } })
    const others = { 'act-1': 'act-2', 'act-2': 'act-1' }
    queryClient.setQueryData(['recording-group', 'group-1'], {
      id: 'group-1',
      user_id: 'user-1',
      members: Object.keys(others).map(activity_id => ({ activity_id, source_device: activity_id })),
    })
    for (const [id, other] of Object.entries(others)) {
      queryClient.setQueryData(['activity', id], {
        ...makeActivity(),
        id,
        recording_group_id: 'group-1',
        group_tags: [{ tag_id: 'tag', name: `only at ${other}`, activity_id: other, source: 'recording' }],
      })
      queryClient.setQueryData(['activity-streams', id], [])
    }
    render(<ActivityDetailPage />, { wrapper: wrapper(queryClient) })
    fireEvent.click(screen.getByRole('button', { name: 'act-2' }))
    fireEvent.click(await screen.findByRole('link', { name: /only at act-1/ }))
    expect(await screen.findByRole('link', { name: /only at act-2/ })).toBeInTheDocument()
    expect(screen.queryByRole('link', { name: /only at act-1/ })).not.toBeInTheDocument()
  })

  it('keeps stale account lists mounted but discards the recording editors on a cached tab switch', () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } })
    const ids = ['act-1', 'act-2']
    client.setQueryData(['recording-group', 'pair'], {
      id: 'pair',
      user_id: 'user-1',
      members: ids.map(activity_id => ({ activity_id, source_device: activity_id })),
    })
    for (const id of ids) {
      client.setQueryData(['activity', id], { ...makeActivity(), id, recording_group_id: 'pair' })
      client.setQueryData(['activity-streams', id], [])
    }
    client.setQueryData(['tags'], [])
    client.setQueryData(['gear-list'], [])
    render(<ActivityDetailPage />, { wrapper: wrapper(client) })
    fireEvent.click(screen.getByRole('button', { name: 'Ausrüstung hinzufügen' }))
    fireEvent.click(screen.getByTitle(i18n.t('tagsBadges.add')))
    const search = screen.getByPlaceholderText(i18n.t('tagsBadges.searchPlaceholder'))
    fireEvent.change(search, { target: { value: 'Draft' } })
    expect(screen.getByRole('combobox', { name: 'Ausrüstung wählen' })).toBeInTheDocument()
    const clock = vi.spyOn(Date, 'now').mockReturnValue(Date.now() + 61_000)
    try {
      fireEvent.click(screen.getByRole('button', { name: 'act-2' }))
      expect(screen.queryByRole('combobox', { name: 'Ausrüstung wählen' })).toBeNull()
      fireEvent.click(screen.getByTitle(i18n.t('tagsBadges.add')))
      expect(screen.getByPlaceholderText(i18n.t('tagsBadges.searchPlaceholder'))).toHaveValue('')
      expect(fetchGear).not.toHaveBeenCalled()
      expect(mockFetchTags).not.toHaveBeenCalled()
    } finally {
      clock.mockRestore()
    }
  })

  it('clears the pinned climb when switching between cached recordings', () => {
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } })
    const ids = ['act-1', 'act-2']
    queryClient.setQueryData(['recording-group', 'group-1'], {
      id: 'group-1',
      user_id: 'user-1',
      members: ids.map(activity_id => ({ activity_id, source_device: activity_id })),
    })
    for (const id of ids) {
      queryClient.setQueryData(['activity', id], {
        ...makeActivity(),
        id,
        has_gps: true,
        recording_group_id: 'group-1',
      })
      queryClient.setQueryData(['activity-streams', id], [{ time: '2026-01-01T10:00:00Z', altitude_m: 50 }])
      queryClient.setQueryData(
        ['activity-climbs', id, 1, 300, 1000, false],
        [
          {
            id: 'climb-1',
            climb_number: 1,
            start_distance_m: 1000,
            end_distance_m: 1600,
            length_m: 600,
            elevation_gain_m: 42,
            avg_gradient_pct: 7,
            max_gradient_pct: 11,
            category: '4',
          },
        ],
      )
    }
    render(<ActivityDetailPage />, { wrapper: wrapper(queryClient) })
    fireEvent.click(screen.getByText('7,0%'))
    expect(screen.getByText('act-1-highlighted')).toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: 'act-1' }))
    expect(screen.getByText('act-1-highlighted')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'act-2' }))
    expect(screen.getByText('act-2-clear')).toBeInTheDocument()
    expect(screen.getByTestId('address')).toHaveTextContent('/activities/act-2')
    fireEvent.click(screen.getByText('7,0%'))
    expect(screen.getByText('act-2-highlighted')).toBeInTheDocument()
  })

  it('does not invalidate the activity after exclude-lift PATCH fails', async () => {
    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    })
    const invalidateSpy = vi.spyOn(queryClient, 'invalidateQueries')

    render(<ActivityDetailPage />, { wrapper: wrapper(queryClient) })

    fireEvent.click(await screen.findByRole('button', { name: 'toggle lift exclusion' }))

    await waitFor(() => {
      expect(activityDetailMocks.toggleRejected).toHaveBeenCalled()
    })
    expect(activityDetailMocks.toggleResolved).not.toHaveBeenCalled()
    expect(invalidateSpy.mock.calls).not.toContainEqual([{ queryKey: ['activity', 'act-1'] }])
  })

  it('keeps no list of legs when the request for them fails', async () => {
    mockFetchActivity.mockResolvedValue({ ...makeActivity(), sport_type: 'multisport', lift_count: 0 })
    mockFetchChildActivities.mockRejectedValue(new Error('legs request failed'))
    mockApiFetch.mockImplementation(async (url: string) =>
      url.endsWith('/children')
        ? new Response('{"status":500,"detail":"failed to get child activities"}', {
            status: 500,
            headers: { 'Content-Type': 'application/problem+json' },
          })
        : new Response(url.includes('/lifts/candidates') ? '[]' : '{}', {
            status: 200,
            headers: { 'Content-Type': 'application/json' },
          }),
    )
    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    })

    render(<ActivityDetailPage />, { wrapper: wrapper(queryClient) })

    const legs = () => queryClient.getQueryState(['activity-children', 'act-1'])
    await waitFor(() => expect(legs()?.status).toBe('error'))
    expect(legs()?.data).toBeUndefined()
  })

  it.each([
    ['multisport', mockFetchChildActivities, 'The disciplines could not be loaded.'],
    ['diving', mockFetchDiveInfo, 'The dive details could not be loaded.'],
    ['cycling', mockGetZoneDistribution, 'The heart rate and power zones could not be loaded.'],
    ['cycling', mockFetchActivityBestEfforts, 'The best efforts could not be loaded.'],
  ] as const)(
    'shows an optional section error without losing the %s activity',
    async (sport, failedRequest, message) => {
      await i18n.changeLanguage('en')
      mockFetchActivity.mockResolvedValue({ ...makeActivity(), sport_type: sport, lift_count: 0 })
      failedRequest.mockRejectedValue(new Error('Request failed'))
      const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })

      render(<ActivityDetailPage />, { wrapper: wrapper(queryClient) })

      expect(await screen.findByRole('alert')).toHaveTextContent(message)
      expect(queryClient.getQueryData<Activity>(['activity', 'act-1'])?.title).toBe('Lift Test')
      expect(screen.getByRole('link', { name: /all activities/i })).toBeInTheDocument()
    },
  )

  it.each(['multisport', 'diving'])(
    'does not report successfully loaded empty optional sections for %s',
    async sport => {
      mockFetchActivity.mockResolvedValue({ ...makeActivity(), sport_type: sport, lift_count: 0 })
      const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })

      render(<ActivityDetailPage />, { wrapper: wrapper(queryClient) })

      await waitFor(() => expect(queryClient.isFetching()).toBe(0))
      expect(queryClient.getQueryData(['activity', 'act-1'])).toBeDefined()
      expect(screen.queryByRole('alert')).not.toBeInTheDocument()
    },
  )

  it('does not leave TrackSummary in loading state when geodata capabilities are unavailable', async () => {
    activityDetailMocks.capabilities = {
      features: {
        geo_poi_enrichment: { configured: false, available: false, reason: 'core_profile' },
        surface_enrichment: { configured: false, available: false, reason: 'core_profile' },
        osm_lift_snap: { configured: false, available: false, reason: 'core_profile' },
      },
    }
    mockUseActivityTrackSummary.mockReturnValue({ data: undefined, isError: false, isLoading: false })
    mockFetchActivity.mockResolvedValue({ ...makeActivity(), has_gps: true, lift_count: 0 })

    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    })

    render(<ActivityDetailPage />, { wrapper: wrapper(queryClient) })

    await waitFor(() => expect(mockUseActivityTrackSummary).toHaveBeenCalled())
    expect(screen.queryByText('track summary loading')).toBeNull()
  })

  it('retains chart hover and restores per-activity modules when switching cached recordings', () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } })
    const ids = ['act-1', 'act-2']
    client.setQueryData(['recording-group', 'group-1'], {
      id: 'group-1',
      user_id: 'user-1',
      members: ids.map(activity_id => ({ activity_id, source_device: activity_id })),
    })
    for (const id of ids) {
      client.setQueryData(['activity', id], { ...makeActivity(), id, has_gps: true, recording_group_id: 'group-1' })
      client.setQueryData(['activity-streams', id], [{ time: '2026-01-01T10:00:00Z', altitude_m: 50 }])
    }
    localStorage.setItem('skadia-hidden-modules-act-2', '["surfaces"]')
    render(<ActivityDetailPage />, { wrapper: wrapper(client) })
    fireEvent.click(screen.getByRole('button', { name: 'pace mode' }))
    expect(localStorage.getItem('skadia-speed-format:bike')).toBe('pace')
    fireEvent.click(screen.getByRole('button', { name: 'hover chart' }))
    expect(activityDetailMocks.mapProps.mock.lastCall?.[0].hoverIndex).toBe(0)
    expect(screen.getByRole('button', { name: 'hide surfaces' })).toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: 'act-2' }))
    expect(activityDetailMocks.mapProps.mock.lastCall?.[0].hoverIndex).toBe(0)
    expect(activityDetailMocks.chartProps.mock.lastCall?.[0].speedMode).toBe('pace')
    fireEvent.click(screen.getByRole('button', { name: 'show surfaces' }))
    expect(localStorage.getItem('skadia-hidden-modules-act-2')).toBe('[]')
    expect(localStorage.getItem('skadia-hidden-modules-act-1')).toBeNull()
  })

  it.each(['chart', 'map'] as const)('keeps the rest of the page when the %s cannot be drawn', part => {
    vi.spyOn(console, 'error').mockImplementation(() => {})
    activityDetailMocks.broken = part
    const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } })
    client.setQueryData(['activity', 'act-1'], { ...makeActivity(), has_gps: true })
    client.setQueryData(['activity-streams', 'act-1'], [{ time: '2026-01-01T10:00:00Z', altitude_m: 50 }])
    render(<ActivityDetailPage />, { wrapper: wrapper(client) })

    // One notice, also for the map: the small map stays silently away.
    expect(screen.getByRole('alert')).toHaveTextContent('Fehler beim Laden dieser Ansicht')
    // The other of the two parts, the track sections and the sections below are still there.
    expect((part === 'chart' ? activityDetailMocks.mapProps : activityDetailMocks.chartProps).mock.calls).not.toEqual(
      [],
    )
    expect(screen.getByTestId('surfaces')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'toggle lift exclusion' })).toBeInTheDocument()
  })

  it('shows the failed lift candidates of an activity without confirmed rides', async () => {
    activityDetailMocks.realLiftSection = true
    mockFetchActivity.mockResolvedValue({ ...makeActivity(), lift_count: 0 })
    let requests = 0
    mockApiFetch.mockImplementation(async (url: string) => {
      if (!url.includes('/lifts/candidates')) return new Response('{}', { status: 200 })
      requests++
      // Latency, so that each state reaches the screen.
      await new Promise(resolve => setTimeout(resolve, 5))
      return new Response('broken', { status: 500, headers: { 'Content-Type': 'text/plain' } })
    })
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(<ActivityDetailPage />, { wrapper: wrapper(client) })

    expect(await screen.findByText(i18n.t('liftSection.loadFailed'))).toBeInTheDocument()
    for (let round = 0; round < 8; round++) await act(() => new Promise(resolve => setTimeout(resolve, 20)))
    expect(screen.getByText(i18n.t('liftSection.loadFailed'))).toBeInTheDocument()
    // The page and the section each ask once; neither keeps asking.
    expect(requests).toBeLessThanOrEqual(2)
  })

  it('keeps the lift section while the activity only has rejected lifts', async () => {
    activityDetailMocks.realLiftSection = true
    mockFetchActivity.mockResolvedValue({ ...makeActivity(), lift_count: 0 })
    mockApiFetch.mockImplementation(async (url: string) => {
      if (!url.includes('/lifts/candidates')) return new Response('{}', { status: 200 })
      const rejected = {
        id: 'lift-1',
        activity_id: 'act-1',
        started_at: '2026-01-01T10:00:00Z',
        ended_at: '2026-01-01T10:05:00Z',
        duration_s: 300,
        ascent_m: 200,
        source: 'heuristic',
        confidence: 'high',
        confirmed: false,
        rejected_by_user: true,
      }
      return new Response(JSON.stringify(url.includes('include_rejected=true') ? [rejected] : []))
    })
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(<ActivityDetailPage />, { wrapper: wrapper(client) })

    expect(await screen.findByText(i18n.t('liftSection.rejectedCount', { count: 1 }))).toBeInTheDocument()
    expect(screen.getByRole('button', { name: i18n.t('liftSection.review') })).toBeInTheDocument()
  })

  it('refreshes speed mode for a sport edit of the same activity', async () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } })
    const activity = makeActivity()
    client.setQueryData(['activity', 'act-1'], activity)
    client.setQueryData(['activity-streams', 'act-1'], [{ time: '2026-01-01T10:00:00Z', altitude_m: 50 }])
    const bikeKey = 'skadia-speed-format:bike'
    const footKey = 'skadia-speed-format:foot'
    localStorage.setItem(bikeKey, 'pace')
    localStorage.setItem(footKey, 'speed')
    render(<ActivityDetailPage />, { wrapper: wrapper(client) })
    const chart = () => activityDetailMocks.chartProps.mock.lastCall?.[0]
    const changeSport = async (sport_type: string) => {
      act(() => {
        client.setQueryData(['activity', 'act-1'], { ...activity, sport_type })
      })
      await waitFor(() => expect(chart()?.sportType).toBe(sport_type))
    }
    expect(chart()?.speedMode).toBe('pace')
    await changeSport('running')
    await waitFor(() => expect(chart()?.speedMode).toBe('speed'))
    fireEvent.click(screen.getByRole('button', { name: 'pace mode' }))
    expect(localStorage.getItem(footKey)).toBe('pace')
    expect(localStorage.getItem(bikeKey)).toBe('pace')

    await changeSport('cycling')
    expect(chart()?.speedMode).toBe('pace')
    fireEvent.click(screen.getByRole('button', { name: 'speed mode' }))
    expect(localStorage.getItem(bikeKey)).toBe('speed')
    expect(localStorage.getItem(footKey)).toBe('pace')

    localStorage.removeItem(footKey)
    await changeSport('running')
    await waitFor(() => expect(chart()?.speedMode).toBe('pace'))
    expect(localStorage.getItem(footKey)).toBeNull()
  })

  it('shows the photo overlay after a non-file drag and keeps it visible across nested file drags', () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } })
    client.setQueryData(['activity', 'act-1'], makeActivity())
    render(<ActivityDetailPage />, { wrapper: wrapper(client) })
    const label = i18n.t('activityDetail.dropPhotos')
    const linkDrag = { types: ['text/plain', 'text/uri-list'] }
    fireEvent.dragEnter(window, { dataTransfer: linkDrag })
    fireEvent.dragLeave(window, { dataTransfer: linkDrag })
    expect(screen.queryByText(label)).not.toBeInTheDocument()

    const fileDrag = { types: ['Files'], files: [new File(['image'], 'example.jpg', { type: 'image/jpeg' })] }
    const child = screen.getByRole('button', { name: 'toggle lift exclusion' })
    fireEvent.dragEnter(window, { dataTransfer: fileDrag })
    expect(screen.getByText(label)).toBeInTheDocument()
    fireEvent.dragEnter(child, { dataTransfer: fileDrag })
    fireEvent.dragLeave(child)
    expect(screen.getByText(label)).toBeInTheDocument()
    fireEvent.dragLeave(window)
    expect(screen.queryByText(label)).not.toBeInTheDocument()
  })

  it('uploads dropped photos once and clears the drop overlay after a nested handled drop', async () => {
    vi.mocked(uploadActivityPhoto).mockResolvedValue({ status: 'duplicate' })
    const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } })
    client.setQueryData(['activity', 'act-1'], makeActivity())
    const invalidated = vi.spyOn(client, 'invalidateQueries')
    const { unmount } = render(<ActivityDetailPage />, { wrapper: wrapper(client) })
    const image = new File(['image'], 'example.jpg', { type: 'image/jpeg' })
    const dataTransfer = { types: ['Files'], files: [image] }
    fireEvent.dragEnter(window, { dataTransfer })
    expect(screen.getByText(i18n.t('activityDetail.dropPhotos'))).toBeInTheDocument()
    fireEvent.drop(window, { dataTransfer })
    expect(screen.queryByText(i18n.t('activityDetail.dropPhotos'))).not.toBeInTheDocument()
    await waitFor(() => expect(uploadActivityPhoto).toHaveBeenCalledTimes(1))
    expect(uploadActivityPhoto).toHaveBeenCalledWith('act-1', image)
    await waitFor(() => expect(invalidated).toHaveBeenCalledWith({ queryKey: ['activity-photos', 'act-1'] }))
    expect(await screen.findByText(i18n.t('activityPhotos.toasts.duplicatesTitle', { count: 1 }))).toBeInTheDocument()

    const child = screen.getByRole('button', { name: 'toggle lift exclusion' })
    child.addEventListener('drop', event => event.stopPropagation(), { once: true })
    fireEvent.dragEnter(window, { dataTransfer })
    fireEvent.drop(child, { dataTransfer })
    expect(screen.queryByText(i18n.t('activityDetail.dropPhotos'))).not.toBeInTheDocument()
    expect(uploadActivityPhoto).toHaveBeenCalledTimes(1)
    unmount()
    fireEvent.drop(window, { dataTransfer })
    expect(uploadActivityPhoto).toHaveBeenCalledTimes(1)
  })

  it('combines multisport streams in chronological order with distance offsets and transition markers', async () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } })
    client.setQueryData(['activity', 'act-1'], { ...makeActivity(), sport_type: 'multisport' })
    const legs = [
      { ...makeActivity(), id: 'bike', sport_type: 'cycling', started_at: '2026-01-01T10:05:00Z' },
      { ...makeActivity(), id: 'empty', sport_type: 'transition', started_at: '2026-01-01T10:04:00Z' },
      { ...makeActivity(), id: 'run', sport_type: 'running', started_at: '2026-01-01T10:00:00Z' },
    ]
    const bike = [{ time: '2026-01-01T10:05:00Z', distance_m: 50 }, { time: '2026-01-01T10:06:00Z' }]
    const run = [
      { time: '2026-01-01T10:00:00Z', distance_m: 0 },
      { time: '2026-01-01T10:03:00Z', distance_m: 500 },
    ]
    client.setQueryData(['activity-children', 'act-1'], legs)
    mockFetchActivityStreams.mockImplementation(async (id: string) => (id === 'bike' ? bike : id === 'run' ? run : []))
    render(<ActivityDetailPage />, { wrapper: wrapper(client) })
    await waitFor(() => expect(activityDetailMocks.chartProps).toHaveBeenCalled())
    expect(activityDetailMocks.chartProps.mock.lastCall?.[0]).toMatchObject({
      streams: [...run, { ...bike[0], distance_m: 550 }, bike[1]],
      splitMarkers: [{ elapsedMin: 5, distanceKm: 0.5, label: '🏃→🚴' }],
      defaultXMode: 'time',
    })
    expect(bike[0].distance_m).toBe(50)
    expect(client.getQueryData(['multisport-streams', 'act-1', ['bike', 'empty', 'run']])).toEqual([bike, [], run])
  })

  it('shows track summary water and settlement markers in distance order', () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } })
    client.setQueryData(['activity', 'act-1'], { ...makeActivity(), has_gps: true })
    client.setQueryData(['activity-streams', 'act-1'], [{ time: '2026-01-01T10:00:00Z', lat: 1, lng: 2 }])
    const item = { id: 'a', name: 'Example', lat: 3, lng: 4, ele_m: 5, dist_m: 20, track_pos: null }
    mockUseActivityTrackSummary.mockReturnValue({
      isError: false,
      isLoading: false,
      data: {
        waters: [{ ...item, kind: 'flowing' }],
        settlements: [
          { ...item, id: 'b', lat: null, lng: null, track_pos: 0, dist_m: 10 },
          { ...item, id: 'c', lat: null, lng: null },
        ],
      },
    })
    render(<ActivityDetailPage />, { wrapper: wrapper(client) })
    expect(activityDetailMocks.mapProps.mock.lastCall?.[0].highlightedPois).toEqual([
      {
        id: 'summary-settlement-b',
        category: 'settlement',
        name: 'Example',
        lat: 1,
        lng: 2,
        trackPos: 0,
        distM: 10,
        eleM: 5,
      },
      {
        id: 'summary-water-a',
        category: 'flowing_water',
        name: 'Example',
        lat: 3,
        lng: 4,
        trackPos: null,
        distM: 20,
        eleM: 5,
      },
    ])
  })

  it.each([
    ['rock_climbing', ['splits:rock_climbing:bouldering', 'lengths']],
    ['swimming', ['lengths', 'splits:swimming:']],
  ] as const)('preserves measurement table order and climbing subtype for %s', (sport_type, expected) => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } })
    client.setQueryData(['activity', 'act-1'], {
      ...makeActivity(),
      sport_type,
      sub_type: sport_type === 'rock_climbing' ? 'bouldering' : 'lap_swimming',
    })
    client.setQueryData(['activity-splits', 'act-1'], { splits: [{ id: 'split-1' }], summaries: [] })
    client.setQueryData(['activity-lengths', 'act-1'], [{ id: 'length-1' }])
    render(<ActivityDetailPage />, { wrapper: wrapper(client) })
    expect(screen.getAllByTestId('measurement-table').map(table => table.textContent)).toEqual(expected)
  })

  it('localizes the activity loading state in English', async () => {
    await i18n.changeLanguage('en')
    mockFetchActivity.mockImplementation(() => new Promise(() => {}))

    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    })

    render(<ActivityDetailPage />, { wrapper: wrapper(queryClient) })

    expect(screen.getByText('Loading activity...')).toBeInTheDocument()
    expect(screen.queryByText('Lade Aktivität...')).not.toBeInTheDocument()
  })
})
