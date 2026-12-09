import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import '@testing-library/jest-dom'
import type { ReactNode } from 'react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { RoutePlannerPanelProps } from '../RoutePlannerPanel'
import RoutePlannerPanel from '../RoutePlannerPanel'
import { ModalProvider } from '@/lib/modal'
import { ToastProvider, useToast } from '@/lib/toast'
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
    onRecalculateAll: vi.fn(),
    onMakeSegmentOffroad: vi.fn(),
    onToggleHeatmap: vi.fn(),
    onClearRoute: vi.fn(),
    onSave: vi.fn(),
    onSuggest: vi.fn(),
    onClose: vi.fn(),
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
      editingRouteId: 'route-1',
      editingRouteVersion: 7,
    })

    expect(screen.queryByText('KURS VERÖFFENTLICHEN')).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Als Kurs veröffentlichen' })).not.toBeInTheDocument()
    expect(screen.queryByText('FORK & BEZIEHUNGEN')).not.toBeInTheDocument()
    expect(screen.queryByLabelText('Kompatibilitätsprofil')).not.toBeInTheDocument()
    expect(screen.queryByLabelText('Veröffentlichungsart')).not.toBeInTheDocument()
    expect(screen.queryByLabelText('Fork-Name')).not.toBeInTheDocument()
  })

  it('shows why a segment could not be routed and offers to draw it offroad', () => {
    const onMakeSegmentOffroad = vi.fn()
    const onClearError = vi.fn()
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
    })

    expect(screen.getByRole('alert')).toHaveTextContent('Keine Route gefunden')
    fireEvent.click(screen.getByRole('button', { name: 'Offroad-Segment anlegen' }))
    expect(onMakeSegmentOffroad).toHaveBeenCalledWith({ from: 'a', to: 'b' })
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

  it('invalidates capabilities cache and shows non-permanent info toast on 503 feature_unavailable during profile reset', async () => {
    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    })
    const invalidateSpy = vi.spyOn(queryClient, 'invalidateQueries')

    const props: RoutePlannerPanelProps = {
      waypoints: [],
      segments: [],
      profileConfig: { profile: 'hiking' },
      showHeatmap: false,
      routingEngine: 'badrouter',
      brouterProfile: 'trekking',
      badRouterAvailable: true,
      routeSuggestionAvailable: false,
      onRoutingEngineChange: vi.fn(),
      onBrouterProfileChange: vi.fn(),
      totalDistanceM: 0,
      totalElevationGain: 0,
      totalElevationLoss: 0,
      onProfileChange: vi.fn(),
      onRemoveWaypoint: vi.fn(),
      onReorderWaypoints: vi.fn(),
      onRecalculateAll: vi.fn(),
      onMakeSegmentOffroad: vi.fn(),
      onToggleHeatmap: vi.fn(),
      onClearRoute: vi.fn(),
      onSave: vi.fn(),
      onSuggest: vi.fn(),
      onClose: vi.fn(),
    }

    let capturedToasts: ReturnType<typeof useToast>['toasts'] = []
    function ToastObserver() {
      capturedToasts = useToast().toasts
      return null
    }

    render(
      <ToastProvider>
        <ToastObserver />
        <ModalProvider>
          <QueryClientProvider client={queryClient}>
            <RoutePlannerPanel {...props} />
          </QueryClientProvider>
        </ModalProvider>
      </ToastProvider>,
    )

    // Configure 503 feature_unavailable after mount (ProfileEditor also calls
    // getProfileDefaults on mount) so the explicit user reset triggers it.
    vi.mocked(routesApi.getProfileDefaults).mockRejectedValueOnce({
      status: 503,
      json: { code: 'feature_unavailable' },
    })

    // Open profile management dropdown (Radix DropdownMenu opens on pointerDown/keyDown)
    // and trigger "Auf Standard zurücksetzen".
    const trigger = screen.getByTitle('Profilverwaltung')
    fireEvent.pointerDown(trigger, { button: 0, ctrlKey: false })
    fireEvent.click(await screen.findByText('Auf Standard zurücksetzen'))

    await waitFor(() => {
      expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['capabilities'] })
      expect(capturedToasts).toContainEqual(
        expect.objectContaining({
          type: 'info',
          title: 'BadRouter nicht verfügbar',
          duration: 5000,
        }),
      )
    })
  })
})
