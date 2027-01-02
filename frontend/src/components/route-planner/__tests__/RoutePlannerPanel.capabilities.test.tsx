import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import '@testing-library/jest-dom'
import type { ReactNode } from 'react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { RoutePlannerPanelProps } from '../RoutePlannerPanel'
import RoutePlannerPanel from '../RoutePlannerPanel'
import { ModalProvider } from '@/lib/modal'
import { i18n } from '@/i18n/i18n'
import { ToastProvider } from '@/lib/toast'
import { createProfile, fetchAllProfiles } from '@/api/routingProfiles'
import * as routesApi from '@/api/routes'

const mockUserPrefs = vi.hoisted((): { locale: string; units: 'metric' | 'imperial' } => ({
  locale: 'de',
  units: 'metric',
}))

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => mockUserPrefs,
}))

vi.mock('@/api/routes', () => ({
  getProfileDefaults: vi.fn().mockResolvedValue({ profile: 'hiking' }),
  forkRoute: vi.fn().mockResolvedValue({ route_id: 'route-fork', relationship_id: 'rel-fork' }),
  createRouteRelationship: vi.fn().mockResolvedValue({ relationship_id: 'rel-route' }),
  createRouteCourseRelationship: vi.fn().mockResolvedValue({ relationship_id: 'rel-course' }),
  createRouteSnapshot: vi.fn().mockResolvedValue({
    snapshot_id: 'snap-1',
    snapshot_hash: 'hash-1',
    geometry_hash: 'geom-1',
    source_route_version: 7,
  }),
  publishRouteCourse: vi.fn().mockResolvedValue({
    publication_id: 'pub-1',
    course_segment_id: 'seg-1',
    course_segment_version_id: 'ver-1',
  }),
  createRoutePublicationPrivacyReview: vi.fn().mockResolvedValue({
    route_snapshot_id: 'snap-1',
    audience_class: 'shared',
    review_hash: 'review-1',
  }),
}))

vi.mock('@/api/routingProfiles', () => ({
  fetchAllProfiles: vi.fn().mockResolvedValue({ profiles: [] }),
  createProfile: vi.fn().mockResolvedValue({}),
  deleteProfile: vi.fn().mockResolvedValue({}),
  importProfiles: vi.fn().mockResolvedValue({ imported: 0 }),
  exportProfileUrl: vi.fn(() => '/api/v1/routing/profiles/profile-1/export'),
}))

vi.mock('@/api/accessScopes', () => ({
  listObjectAccessScopes: vi.fn().mockResolvedValue({
    scopes: [
      {
        id: 'scope-1',
        owner_kind: 'user',
        scope_kind: 'manual',
        label: 'Freunde',
        created_at: '2026-05-22T00:00:00Z',
      },
    ],
  }),
}))

vi.mock('@/api/client', () => ({
  apiDownload: vi.fn(),
}))

function renderPanel(overrides: Partial<RoutePlannerPanelProps> = {}) {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })

  const props: RoutePlannerPanelProps = {
    waypoints: [],
    segments: [],
    profileConfig: { profile: 'hiking' },
    showHeatmap: false,
    routingEngine: 'badrouter',
    brouterProfile: 'trekking',
    badRouterAvailable: false,
    routeSuggestionAvailable: false,
    onRoutingEngineChange: vi.fn(),
    onBrouterProfileChange: vi.fn(),
    totalDistanceM: 0,
    totalElevationGain: 0,
    totalElevationLoss: 0,
    onProfileChange: vi.fn(),
    onRemoveWaypoint: vi.fn(),
    onReorderWaypoints: vi.fn(),
    onRetryFailedLegs: vi.fn(),
    onMakeSegmentOffroad: vi.fn(),
    onToggleHeatmap: vi.fn(),
    onClearRoute: vi.fn(),
    onSave: vi.fn(),
    onSuggest: vi.fn(),
    onClose: vi.fn(),
    canSave: true,
    ...overrides,
  }

  function Wrapper({ children }: { children: ReactNode }) {
    return (
      <ToastProvider>
        <ModalProvider>
          <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
        </ModalProvider>
      </ToastProvider>
    )
  }

  return render(<RoutePlannerPanel {...props} />, { wrapper: Wrapper })
}

describe('ferry on the route', () => {
  const leg = (crossing: string) =>
    ({
      id: 'leg',
      mode: 'routed',
      distance_m: 5400,
      sub_segments: [
        { from_idx: 0, to_idx: 1, from_dist_m: 0, to_dist_m: 200, highway: 'path', surface: '' },
        { from_idx: 1, to_idx: 2, from_dist_m: 200, to_dist_m: 5400, highway: crossing, surface: '' },
      ],
    }) as unknown as RoutePlannerPanelProps['segments'][number]
  const route = (crossing: string, time_override = false) =>
    ({
      waypoints: [
        { id: 'a', latlng: [47, 11], type: 'start' },
        { id: 'b', latlng: [47, 11.1], type: 'end' },
      ],
      segments: [leg(crossing)],
      totalDistanceM: 5400,
      estimatedTimeMin: 3,
      editingRoute: { name: 'Test', time_override },
    }) as Partial<RoutePlannerPanelProps>
  const note = /Fähre 5,2 km: Die geschätzte Zeit enthält weder Wartezeit noch Überfahrt/

  it('says next to the time that the crossing is missing', () => {
    renderPanel(route('ferry'))
    expect(screen.getByText('Geschätzte Zeit').parentElement?.nextElementSibling).toHaveTextContent(note)
  })

  it.each([
    ['without a ferry', route('cycleway')],
    ['with a time of the user', route('ferry', true)],
  ])('says nothing %s', (_, props) => {
    renderPanel(props)
    expect(screen.getByText('Geschätzte Zeit')).toBeInTheDocument()
    expect(screen.queryByText(note)).not.toBeInTheDocument()
  })
})

describe('RoutePlannerPanel capability gates', () => {
  beforeEach(() => {
    mockUserPrefs.locale = 'de'
    mockUserPrefs.units = 'metric'
  })

  it('hides BadRouter-only controls and falls back to BRouter surface in Core', async () => {
    renderPanel()

    expect(screen.queryByRole('button', { name: 'BadRouter' })).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'BRouter' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /Route vorschlagen/ })).not.toBeInTheDocument()
    expect(screen.queryByTitle('Profilverwaltung')).not.toBeInTheDocument()

    await waitFor(() => {
      expect(routesApi.getProfileDefaults).not.toHaveBeenCalled()
    })
  })

  it('does not expose raw course publication or relationship controls in the normal planner panel', () => {
    renderPanel({
      waypoints: [
        { id: 'a', latlng: [0, 0], type: 'start' },
        { id: 'b', latlng: [1, 1], type: 'end' },
      ],
      segments: [
        {
          from_waypoint: 'a',
          to_waypoint: 'b',
          mode: 'routed',
          control_points: [],
          smooth: false,
          distance_m: 1000,
          elevation_gain: 10,
          elevation_loss: 0,
          geometry: {
            type: 'LineString',
            coordinates: [
              [0, 0],
              [1, 1],
            ],
          },
        },
      ],
      totalDistanceM: 1000,
      editingRoute: { id: 'route-1', name: 'Seerunde', version: 7 } as RoutePlannerPanelProps['editingRoute'],
    })

    expect(screen.queryByText('KURS VERÖFFENTLICHEN')).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Als Kurs veröffentlichen' })).not.toBeInTheDocument()
    expect(screen.queryByText('FORK & BEZIEHUNGEN')).not.toBeInTheDocument()
    expect(screen.queryByLabelText('Kompatibilitätsprofil')).not.toBeInTheDocument()
    expect(screen.queryByLabelText('Veröffentlichungsart')).not.toBeInTheDocument()
    expect(screen.queryByLabelText('Fork-Name')).not.toBeInTheDocument()
  })

  it('does not save while the route is being calculated', () => {
    const waypoints = [
      { id: 'a', latlng: [0, 0], type: 'start' },
      { id: 'b', latlng: [1, 1], type: 'end' },
    ] as RoutePlannerPanelProps['waypoints']
    const { unmount } = renderPanel({ waypoints, canSave: false })
    expect(screen.getByRole('button', { name: 'Speichern' })).toBeDisabled()
    unmount()
    renderPanel({ waypoints })
    expect(screen.getByRole('button', { name: 'Speichern' })).toBeEnabled()
  })

  it('shows why a segment could not be routed and offers to draw it offroad', () => {
    const onMakeSegmentOffroad = vi.fn()
    const onClearError = vi.fn()
    const onRetryFailedLegs = vi.fn()
    renderPanel({
      waypoints: [
        { id: 'a', latlng: [0, 0], type: 'start' },
        { id: 'b', latlng: [1, 1], type: 'end' },
      ],
      calculationError: {
        kind: 'routing',
        status: 'no_route',
        engine: 'badrouter',
        source: 'segment',
        fromWaypointId: 'a',
        toWaypointId: 'b',
        noDataWaypointIds: [],
        noDataPoints: [],
        segments: [{ fromWaypointId: 'a', toWaypointId: 'b', noDataWaypointIds: [], noDataPoints: [] }],
      },
      onMakeSegmentOffroad,
      onClearError,
      onRetryFailedLegs,
    })

    expect(screen.getByRole('alert')).toHaveTextContent('Keine Route gefunden')
    fireEvent.click(screen.getByRole('button', { name: 'Offroad-Segment anlegen' }))
    expect(onMakeSegmentOffroad).toHaveBeenCalledWith({ from: 'a', to: 'b' })
    fireEvent.click(screen.getByRole('button', { name: 'Erneut versuchen' }))
    expect(onRetryFailedLegs).toHaveBeenCalledOnce()
    fireEvent.click(screen.getByRole('button', { name: 'Abbrechen' }))
    expect(onClearError).toHaveBeenCalled()
  })

  it('marks the waypoints without routing data', () => {
    renderPanel({
      waypoints: [
        { id: 'a', latlng: [0, 0], type: 'start' },
        { id: 'b', latlng: [1, 1], type: 'end' },
      ],
      calculationError: {
        kind: 'routing',
        status: 'no_data',
        engine: 'badrouter',
        source: 'segment',
        fromWaypointId: 'a',
        toWaypointId: 'b',
        noDataWaypointIds: ['b'],
        noDataPoints: [[1, 1]],
        segments: [{ fromWaypointId: 'a', toWaypointId: 'b', noDataWaypointIds: ['b'], noDataPoints: [[1, 1]] }],
      },
    })

    expect(screen.getByRole('alert')).toHaveTextContent('Für dieses Gebiet fehlen die Routing-Daten für BadRouter')
    const marks = screen.getAllByText('Keine Routing-Daten')
    expect(marks).toHaveLength(1)
    expect(screen.getByText('1.0000, 1.0000').parentElement?.parentElement).toContainElement(marks[0])
  })

  it('formats route distances and elevation with the selected unit system', () => {
    mockUserPrefs.locale = 'en'
    mockUserPrefs.units = 'imperial'

    renderPanel({
      waypoints: [
        { id: 'a', latlng: [0, 0], type: 'start' },
        { id: 'b', latlng: [1, 1], type: 'end' },
      ],
      segments: [
        {
          from_waypoint: 'a',
          to_waypoint: 'b',
          mode: 'routed',
          control_points: [],
          smooth: false,
          distance_m: 1609.344,
          elevation_gain: 100,
          elevation_loss: 10,
          geometry: {
            type: 'LineString',
            coordinates: [
              [0, 0],
              [1, 1],
            ],
          },
        },
      ],
      totalDistanceM: 1609.344,
      totalElevationGain: 100,
      totalElevationLoss: 10,
    })

    expect(screen.getAllByText('1.0 mi').length).toBeGreaterThan(0)
    expect(screen.getAllByText(/328 ft/).length).toBeGreaterThan(0)
  })

  async function openProfileMenu() {
    fireEvent.pointerDown(screen.getByTitle('Profilverwaltung'), { button: 0, ctrlKey: false })
    return screen.findByText('Auf Standard zurücksetzen')
  }

  it('marks only the chosen custom profile with a shared base', async () => {
    vi.mocked(fetchAllProfiles).mockResolvedValueOnce({
      profiles: ['one', 'two'].map(id => ({
        id,
        name: id,
        source: 'user',
        engine: 'badrouter',
        base_profile: 'mtb',
        editable: true,
        config: { profile: 'road' },
        sport_types: ['cycling'],
      })),
    })
    const onProfileChange = vi.fn()
    const config = { profile: 'mtb', profile_id: 'one', max_mtb_scale: 1 }
    renderPanel({ badRouterAvailable: true, profileConfig: config, onProfileChange })
    expect(await screen.findByTitle('one')).toHaveAttribute('aria-pressed', 'true')
    expect(screen.getByTitle('one')).toHaveTextContent('angepasst')
    const second = screen.getByTitle('two')
    expect(second).toHaveAttribute('aria-pressed', 'false')
    fireEvent.click(second)
    expect(onProfileChange).toHaveBeenCalledWith(expect.objectContaining({ profile: 'mtb', profile_id: 'two' }))
  })

  it('resets a profile to its name', async () => {
    const onProfileChange = vi.fn()
    renderPanel({ badRouterAvailable: true, profileConfig: { profile: 'mtb', uphill_cost: 3 }, onProfileChange })

    fireEvent.click(await openProfileMenu())
    expect(onProfileChange).toHaveBeenCalledExactlyOnceWith({ profile: 'mtb' })
  })

  it('reports the snap distance once its slider is let go', async () => {
    const onProfileChange = vi.fn()
    renderPanel({ badRouterAvailable: true, onProfileChange })
    const label = screen.getByText(i18n.t('routePlanner.panel.offroadThreshold'))
    const slider = label.closest('.space-y-1')!.querySelector('input')!
    fireEvent.change(slider, { target: { value: '200' } })
    fireEvent.change(slider, { target: { value: '300' } })
    expect(onProfileChange).not.toHaveBeenCalled()
    fireEvent.pointerUp(slider)
    expect(onProfileChange).toHaveBeenCalledExactlyOnceWith({ profile: 'hiking', snap_threshold_m: 300 })
  })

  it('saves a profile with all values once the defaults are loaded', async () => {
    const defaults = { profile: 'hiking', uphill_cost: 7, turn_cost: 20 } as routesApi.ProfileDefaultsResponse
    const base = {
      engine: 'badrouter' as const,
      base_profile: 'hiking',
      config: null,
      sport_types: ['hiking'],
    }
    vi.mocked(fetchAllProfiles).mockResolvedValueOnce({
      profiles: [
        { ...base, id: 'custom', name: 'hiking', source: 'user', editable: true, predicates: [{ sport: 'walking' }] },
        {
          ...base,
          id: 'system',
          name: 'Wandern',
          source: 'system',
          editable: false,
          predicates: [{ sport: 'hiking' }],
        },
      ],
    })
    let arrive!: () => void
    vi.mocked(routesApi.getProfileDefaults).mockReturnValueOnce(
      new Promise(resolve => {
        arrive = () => resolve(defaults)
      }),
    )
    renderPanel({ badRouterAvailable: true, profileConfig: { profile: 'hiking', uphill_cost: 3 } })
    await screen.findByTitle('hiking')
    await openProfileMenu()
    const save = screen.getByRole('menuitem', { name: /Profil speichern/ })
    expect(save).toHaveAttribute('aria-disabled', 'true')

    arrive()
    await waitFor(() => expect(save).not.toHaveAttribute('aria-disabled'))
    fireEvent.click(save)
    fireEvent.change(await screen.findByPlaceholderText(i18n.t('routePlanner.panel.profileNamePlaceholder')), {
      target: { value: 'Testprofil' },
    })
    fireEvent.click(screen.getByRole('button', { name: 'OK' }))

    await waitFor(() => expect(createProfile).toHaveBeenCalled())
    expect(vi.mocked(createProfile).mock.lastCall![0]).toMatchObject({
      name: 'Testprofil',
      predicates: [{ sport: 'hiking' }],
      base_profile: 'hiking',
      config: { uphill_cost: 3, turn_cost: 20 },
    })
  })
})
