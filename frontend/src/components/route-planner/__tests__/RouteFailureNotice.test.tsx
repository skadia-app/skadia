import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import '@testing-library/jest-dom'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { RouteSegment, RouteWaypoint } from '@/api/routes'
import { GEODATA_ADMIN_PATH } from '@/components/geodata/AvailableRegions'
import type { RouteCalculationError, RoutingFailureStatus } from '@/hooks/useRoutePlanner'
import RouteFailureNotice from '../RouteFailureNotice'

const mockUser = vi.hoisted(() => ({ isAdmin: false }))

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => mockUser,
}))

const mockSettings = vi.hoisted(() => ({ maxSqDeg: '25', getAdminSettings: vi.fn() }))

vi.mock('@/api/adminSettings', () => ({
  getAdminSettings: mockSettings.getAdminSettings,
}))

const waypoints: RouteWaypoint[] = [
  { id: 'a', latlng: [47.0, 11.0], type: 'start' },
  { id: 'b', latlng: [47.1, 11.1], type: 'via' },
  { id: 'c', latlng: [47.2, 11.2], type: 'end' },
]

function routingError(
  status: RoutingFailureStatus,
  overrides: Partial<Extract<RouteCalculationError, { kind: 'routing' }>> = {},
): RouteCalculationError {
  const error: Extract<RouteCalculationError, { kind: 'routing' }> = {
    kind: 'routing',
    status,
    engine: 'badrouter',
    source: 'segment',
    fromWaypointId: 'a',
    toWaypointId: 'b',
    noDataWaypointIds: [],
    noDataPoints: [],
    segments: [],
    ...overrides,
  }
  if (error.segments.length === 0) {
    error.segments = [
      {
        fromWaypointId: error.fromWaypointId,
        toWaypointId: error.toWaypointId,
        noDataWaypointIds: error.noDataWaypointIds,
        noDataPoints: error.noDataPoints,
      },
    ]
  }
  return error
}

function renderNotice(
  error: RouteCalculationError,
  props: { badRouterAvailable?: boolean; onRetry?: () => void; segments?: RouteSegment[] } = {},
) {
  const onMakeSegmentOffroad = vi.fn()
  const onDismiss = vi.fn()
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const view = render(
    <QueryClientProvider client={qc}>
      <MemoryRouter>
        <RouteFailureNotice
          error={error}
          waypoints={waypoints}
          segments={[]}
          onMakeSegmentOffroad={onMakeSegmentOffroad}
          onDismiss={onDismiss}
          {...props}
        />
      </MemoryRouter>
    </QueryClientProvider>,
  )
  return { ...view, onMakeSegmentOffroad, onDismiss }
}

describe('RouteFailureNotice', () => {
  beforeEach(() => {
    mockUser.isAdmin = false
    mockSettings.maxSqDeg = '25'
    mockSettings.getAdminSettings.mockReset()
    mockSettings.getAdminSettings.mockImplementation(async () => ({
      geodata: { max_bbox_sq_deg: { value: mockSettings.maxSqDeg, source: 'default' } },
    }))
  })

  it.each([
    ['no_route', 'Keine Route gefunden'],
    ['no_data', 'Für dieses Gebiet fehlen die Routing-Daten für BadRouter'],
    ['brouter_unavailable', 'Routing-Dienst nicht erreichbar'],
    ['timeout', 'Berechnung hat zu lange gedauert'],
    ['error', 'Route konnte nicht berechnet werden'],
  ] as const)('names the reason for %s', (status, title) => {
    renderNotice(routingError(status))
    expect(screen.getByRole('alert')).toHaveTextContent(title)
  })

  it('offers to draw the failed segment offroad', () => {
    const { onMakeSegmentOffroad } = renderNotice(routingError('no_route', { fromWaypointId: 'b', toWaypointId: 'c' }))
    fireEvent.click(screen.getByRole('button', { name: 'Offroad-Segment anlegen' }))
    expect(onMakeSegmentOffroad).toHaveBeenCalledWith({ from: 'b', to: 'c' })
  })

  it('does not offer offroad when the waypoints are no longer neighbours', () => {
    renderNotice(routingError('no_route', { fromWaypointId: 'a', toWaypointId: 'c' }))
    expect(screen.queryByRole('button', { name: 'Offroad-Segment anlegen' })).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Schließen' })).toBeInTheDocument()
  })

  it('does not offer offroad when the segment is still drawn', () => {
    const drawn = { from_waypoint: 'a', to_waypoint: 'b', mode: 'offroad' } as RouteSegment
    renderNotice(routingError('no_route'), { segments: [drawn], onRetry: vi.fn() })
    expect(screen.getAllByRole('button').map(button => button.textContent)).toEqual(['Erneut versuchen', 'Schließen'])
  })

  it('says that a saved line stays and offers no offroad segment', () => {
    renderNotice(routingError('no_route', { source: 'saved_route', fromWaypointId: 'a', toWaypointId: 'b' }))
    expect(screen.getByText('Die gespeicherte Strecke wird unverändert angezeigt.')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Offroad-Segment anlegen' })).not.toBeInTheDocument()
  })

  it('dismisses', () => {
    const { onDismiss } = renderNotice(routingError('timeout'))
    fireEvent.click(screen.getByRole('button', { name: 'Abbrechen' }))
    expect(onDismiss).toHaveBeenCalled()
  })

  describe('no routing data', () => {
    const noData = (overrides: Partial<Extract<RouteCalculationError, { kind: 'routing' }>> = {}) =>
      routingError('no_data', { noDataWaypointIds: ['b'], noDataPoints: [[47.1, 11.1]], ...overrides })

    it('tells other users that the administrators can add the data, without a link', () => {
      renderNotice(noData())
      expect(screen.getByRole('alert')).toHaveTextContent(
        'Die Verwaltung dieses Servers kann Routing-Daten für das Gebiet hinzufügen.',
      )
      expect(screen.queryByRole('link')).not.toBeInTheDocument()
    })

    it('links admins to the Daten tab with the rectangle around the points', () => {
      mockUser.isAdmin = true
      renderNotice(noData())
      const link = screen.getByRole('link', { name: 'Admin › Geodaten' })
      expect(link).toHaveAttribute(
        'href',
        `${GEODATA_ADMIN_PATH}&add=bbox&bbox=10.9,46.9,11.3,47.3&features=routing_badrouter`,
      )
      expect(screen.getByRole('alert')).toHaveTextContent(
        'mit der Funktion „Routenplanung mit Vorschlägen (BadRouter)“',
      )
    })

    it('names the router and its feature for BRouter', () => {
      mockUser.isAdmin = true
      renderNotice(noData({ engine: 'brouter' }))
      expect(screen.getByRole('alert')).toHaveTextContent('Für dieses Gebiet fehlen die Routing-Daten für BRouter')
      expect(screen.getByRole('alert')).toHaveTextContent('mit der Funktion „Routenplanung (BRouter)“')
      expect(screen.getByRole('link', { name: 'Admin › Geodaten' }).getAttribute('href')).toMatch(
        /&features=routing_brouter$/,
      )
    })

    it('covers every named point within the limit, also on a saved line', async () => {
      mockUser.isAdmin = true
      renderNotice(
        noData({
          source: 'saved_route',
          noDataPoints: [
            [47.1, 11.1],
            [47.5, 11.8],
          ],
        }),
      )
      await waitFor(() =>
        expect(screen.getByRole('link', { name: 'Admin › Geodaten' })).toHaveAttribute(
          'href',
          `${GEODATA_ADMIN_PATH}&add=bbox&bbox=10.9,46.9,12,47.7&features=routing_badrouter`,
        ),
      )
    })

    it('keeps the rectangle within the area limit around the first point', async () => {
      mockUser.isAdmin = true
      mockSettings.maxSqDeg = '1'
      renderNotice(
        noData({
          source: 'saved_route',
          noDataPoints: [
            [47.1, 11.1],
            [40.0, -3.0],
          ],
        }),
      )
      await waitFor(() => expect(mockSettings.getAdminSettings).toHaveBeenCalled())
      await waitFor(() =>
        expect(screen.getByRole('link', { name: 'Admin › Geodaten' })).toHaveAttribute(
          'href',
          `${GEODATA_ADMIN_PATH}&add=bbox&bbox=10.9,46.9,11.3,47.3&features=routing_badrouter`,
        ),
      )
    })

    it('does not load the area limit for other users', () => {
      renderNotice(noData())
      expect(mockSettings.getAdminSettings).not.toHaveBeenCalled()
    })

    it('still offers the offroad segment', () => {
      const { onMakeSegmentOffroad } = renderNotice(noData())
      fireEvent.click(screen.getByRole('button', { name: 'Offroad-Segment anlegen' }))
      expect(onMakeSegmentOffroad).toHaveBeenCalledWith({ from: 'a', to: 'b' })
    })

    it('opens the Daten tab in a new tab, so the planning stays', () => {
      mockUser.isAdmin = true
      renderNotice(noData())
      const link = screen.getByRole('link', { name: 'Admin › Geodaten' })
      expect(link).toHaveAttribute('target', '_blank')
      expect(link).toHaveAttribute('rel', 'noopener noreferrer')
      expect(screen.getByRole('alert')).toHaveTextContent(
        'Der Link öffnet einen neuen Tab, deine Planung bleibt hier erhalten.',
      )
    })

    it('links admins to the Daten tab itself when no point is named, without the text for other users', () => {
      mockUser.isAdmin = true
      renderNotice(noData({ noDataWaypointIds: [], noDataPoints: [] }))
      const link = screen.getByRole('link', { name: 'Admin › Geodaten' })
      expect(link).toHaveAttribute('href', GEODATA_ADMIN_PATH)
      expect(link).toHaveAttribute('target', '_blank')
      const alert = screen.getByRole('alert')
      expect(alert).toHaveTextContent('Für dieses Gebiet fehlen die Routing-Daten für BadRouter')
      expect(alert).toHaveTextContent(
        'Lege unter Admin › Geodaten ein Gebiet mit der Funktion „Routenplanung mit Vorschlägen (BadRouter)“ an, das deine Wegpunkte enthält.',
      )
      expect(alert).not.toHaveTextContent('Die Verwaltung dieses Servers')
    })
  })

  it('suggests the other router only when the planner offers two', () => {
    const unreachable = routingError('brouter_unavailable', { engine: 'brouter' })
    const { unmount } = renderNotice(unreachable, { badRouterAvailable: true })
    expect(screen.getByRole('alert')).toHaveTextContent('Versuche es später noch einmal oder wähle den anderen Router.')
    unmount()
    renderNotice(unreachable, { badRouterAvailable: false })
    expect(screen.getByRole('alert')).toHaveTextContent('Versuche es später noch einmal.')
    expect(screen.getByRole('alert')).not.toHaveTextContent('anderen Router')
  })

  it('addresses the user in one form', () => {
    renderNotice(routingError('timeout'))
    expect(screen.getByRole('alert')).toHaveTextContent(
      'Setze die Wegpunkte näher zusammen oder versuche es noch einmal.',
    )
  })

  it('shows no link to admins for other failures', () => {
    mockUser.isAdmin = true
    renderNotice(routingError('no_route', { noDataPoints: [[47.1, 11.1]] }))
    expect(screen.queryByRole('link')).not.toBeInTheDocument()
  })

  it('shows a message error as its title', () => {
    renderNotice({ kind: 'message', message: 'Etwas ist schiefgegangen' })
    expect(screen.getByRole('alert')).toHaveTextContent('Etwas ist schiefgegangen')
  })

  it('says that the server has no such router', () => {
    renderNotice(routingError('unavailable'))
    expect(screen.getByRole('alert')).toHaveTextContent('BadRouter ist nicht verfügbar')
  })

  it('offers to calculate failed segments again, but not a saved line', () => {
    const onRetry = vi.fn()
    const { unmount } = renderNotice(routingError('timeout'), { onRetry })
    fireEvent.click(screen.getByRole('button', { name: 'Erneut versuchen' }))
    expect(onRetry).toHaveBeenCalledOnce()
    unmount()

    renderNotice(routingError('timeout', { source: 'saved_route' }), { onRetry })
    expect(screen.queryByRole('button', { name: 'Erneut versuchen' })).not.toBeInTheDocument()
  })
})
