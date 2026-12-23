import { render, screen } from '@testing-library/react'
import { expect, it, vi } from 'vitest'
import type { RouteSegment } from '@/api/routes'
import '@/i18n/i18n'
import { PlannerProfile } from './PlannerPanels'

vi.mock('@/components/route-planner/RouteProfileChart', () => ({ default: () => <div>chart</div> }))
vi.mock('@/components/route-planner/RouteSurfacesBar', () => ({ default: () => <div>surfaces</div> }))

type Props = Parameters<typeof PlannerProfile>[0]

const segment = (geometry?: GeoJSON.LineString) =>
  ({ from_waypoint: 'a', to_waypoint: 'b', mode: 'routed', geometry }) as RouteSegment

const line: GeoJSON.LineString = {
  type: 'LineString',
  coordinates: [
    [11, 47],
    [11.1, 47.1],
  ],
}

const panel = (segments: RouteSegment[]) => (
  <PlannerProfile
    {...({
      planner: { segments, elevationProfile: null, totals: { distance_m: 1000 } },
      plannerActive: true,
      highlight: { sticky: null },
    } as unknown as Props)}
  />
)

it('shows the surfaces of a route without elevations, but nothing without a line', () => {
  const { rerender } = render(panel([segment(line)]))
  expect(screen.getByText('surfaces')).toBeInTheDocument()
  rerender(panel([segment()]))
  expect(screen.queryByText('surfaces')).not.toBeInTheDocument()
})
