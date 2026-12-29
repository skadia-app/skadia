import { lngNear } from '@/lib/catmull-rom'
import { drawingBounds } from '@/lib/geoUtils'
import { getSourceColor } from '@/lib/comparisonColors'
import type { GpxPosition, GpxPreview } from './preview'

export const gpxPatterns = [
  [1, 0],
  [4, 2],
  [1, 2],
]

export function gpxStroke(id: number) {
  const pattern = id % gpxPatterns.length
  return { color: getSourceColor(id), pattern, dash: gpxPatterns[pattern] }
}

/** One continuous world copy for rendering, bounds and chart hover. The
 * validated coordinates remain untouched for saving or editing. */
export function gpxDrawing(preview: GpxPreview) {
  const origin = preview.lines[0]?.coordinates[0][0] ?? preview.waypoints[0]?.coordinates[0] ?? 0
  const lines = preview.lines.map(line => {
    let near = origin
    const coordinates = line.coordinates.map(([lng, lat]): GpxPosition => {
      near = lngNear(lng, near)
      return [near, lat]
    })
    return {
      id: line.id,
      coordinates,
      ...gpxStroke(line.id),
      chartLine: { coords: coordinates, distancesM: line.profile.map(point => point.dist_m) },
    }
  })
  const waypoints = preview.waypoints.map(({ name, coordinates: [lng, lat] }) => ({
    name,
    coordinates: [lngNear(lng, origin), lat] as GpxPosition,
  }))
  const fit = lines.length ? lines.flatMap(line => line.coordinates) : waypoints.map(w => w.coordinates)
  return { lines, waypoints, bounds: drawingBounds(fit) }
}
