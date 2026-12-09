import { fireEvent, render, screen } from '@testing-library/react'
import '@testing-library/jest-dom'
import { describe, expect, it, vi } from 'vitest'
import type { RouteWaypoint } from '@/api/routes'
import type { RouteCalculationError, RoutingFailureStatus } from '@/hooks/useRoutePlanner'
import RouteFailureNotice from '../RouteFailureNotice'

const waypoints: RouteWaypoint[] = [
  { id: 'a', latlng: [47.0, 11.0], type: 'start' },
  { id: 'b', latlng: [47.1, 11.1], type: 'via' },
  { id: 'c', latlng: [47.2, 11.2], type: 'end' },
]

function routingError(
  status: RoutingFailureStatus,
  overrides: Partial<Extract<RouteCalculationError, { kind: 'routing' }>> = {},
): RouteCalculationError {
  return {
    kind: 'routing',
    status,
    source: 'segment',
    fromWaypointId: 'a',
    toWaypointId: 'b',
    noDataWaypointIds: [],
    noDataPoints: [],
    ...overrides,
  }
}

function renderNotice(error: RouteCalculationError) {
  const onMakeSegmentOffroad = vi.fn()
  const onDismiss = vi.fn()
  const view = render(
    <RouteFailureNotice
      error={error}
      waypoints={waypoints}
      onMakeSegmentOffroad={onMakeSegmentOffroad}
      onDismiss={onDismiss}
    />,
  )
  return { ...view, onMakeSegmentOffroad, onDismiss }
}

describe('RouteFailureNotice', () => {
  it.each([
    ['no_route', 'Keine Route gefunden'],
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

  it('shows a message error as its title', () => {
    renderNotice({ kind: 'message', message: 'Etwas ist schiefgegangen' })
    expect(screen.getByRole('alert')).toHaveTextContent('Etwas ist schiefgegangen')
  })

  it('shows nothing when the router is unavailable (a toast says so)', () => {
    const { container } = renderNotice({ kind: 'unavailable' })
    expect(container).toBeEmptyDOMElement()
  })
})
