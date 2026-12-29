import { useMemo } from 'react'
import { gpxDrawing } from '@/lib/gpx/drawing'
import type { GpxSelection } from '@/lib/gpx/selection'
import { RouteSketch } from '@/components/route-planner/RouteSketch'
import RouteProfileChart from '@/components/route-planner/RouteProfileChart'

export function GpxSketch({ selection }: { selection: GpxSelection }) {
  const drawing = useMemo(() => gpxDrawing(selection.preview), [selection.preview])
  const lines = drawing.lines
    .filter(line => selection.visible.has(line.id))
    .map(line => ({
      coordinates: line.coordinates,
      color: line.color,
      dash: line.dash.map(width => width * 2).join(' '),
      emphasized: selection.focused === line.id,
    }))
  return (
    <RouteSketch
      lines={lines}
      waypoints={selection.showWaypoints ? drawing.waypoints : []}
      width={320}
      height={160}
      padding={10}
      strokeWidth={2}
    />
  )
}

export function GpxProfile({
  selection,
  noElevation,
  onHoverFraction,
}: {
  selection: GpxSelection
  noElevation: string
  onHoverFraction?: (fraction: number | null) => void
}) {
  const line = selection.focused === null ? null : selection.preview.lines[selection.focused]
  if (!line) return null
  if (!line.profile.some(p => p.ele_m !== null)) return <p>{noElevation}</p>
  return (
    <RouteProfileChart
      fileHeights
      key={line.id}
      profile={line.profile}
      totalDistanceM={line.distanceM}
      routeStats={null}
      scalePin={null}
      onTogglePin={() => {}}
      onHoverFraction={onHoverFraction}
    />
  )
}
