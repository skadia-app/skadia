import { drawingLine, lngNear } from '@/lib/catmull-rom'
import { drawingBounds } from '@/lib/geoUtils'

interface SketchProps {
  lines: { coordinates: GeoJSON.Position[]; color: string; dash?: string; emphasized?: boolean }[]
  waypoints?: { coordinates: GeoJSON.Position; name: string }[]
  width: number
  height: number
  padding: number
  strokeWidth: number
  endpoints?: boolean
  sampleSize?: number
}

/** All paths share a projection, but no stroke crosses between paths. */
export function RouteSketch({
  lines,
  waypoints = [],
  width,
  height,
  padding,
  strokeWidth,
  endpoints,
  sampleSize,
}: SketchProps) {
  const origin = lines.find(line => line.coordinates.length)?.coordinates[0][0] ?? waypoints[0]?.coordinates[0]
  const paths = lines.map(line => ({ ...line, coordinates: drawingLine(line.coordinates, origin) }))
  const markers = waypoints.map(({ coordinates: [lng, lat], name }) => ({
    coordinates: [lngNear(lng, origin), lat],
    name,
  }))
  const coords = paths.flatMap(line => line.coordinates)
  const bounds = drawingBounds([...coords, ...markers.map(p => p.coordinates)])
  if (!bounds) return null
  const [west, south, east, north] = bounds
  const project = ([lng, lat]: GeoJSON.Position) => ({
    cx:
      east === west && waypoints.length
        ? width / 2
        : padding + ((lng - west) / (east - west || 1)) * (width - 2 * padding),
    cy:
      north === south && waypoints.length
        ? height / 2
        : height - padding - ((lat - south) / (north - south || 1)) * (height - 2 * padding),
  })
  return (
    <svg viewBox={`0 0 ${width} ${height}`} className="w-full h-full" preserveAspectRatio="xMidYMid meet">
      {paths.map(({ coordinates, color, dash, emphasized }, index) => {
        if (coordinates.length < 2) return null
        const step = sampleSize ? Math.max(1, Math.floor(coordinates.length / sampleSize)) : 1
        const points = coordinates
          .filter((_, i) => i % step === 0 || i === coordinates.length - 1)
          .map(point => {
            const { cx, cy } = project(point)
            return sampleSize ? `${cx.toFixed(1)},${cy.toFixed(1)}` : `${cx},${cy}`
          })
        return (
          <polyline
            key={index}
            points={points.join(' ')}
            fill="none"
            stroke={color}
            strokeDasharray={dash}
            strokeWidth={emphasized ? strokeWidth * 1.6 : strokeWidth}
            strokeLinecap="round"
            strokeLinejoin="round"
          />
        )
      })}
      {markers.map(({ coordinates, name }, index) => (
        <circle key={index} {...project(coordinates)} r={3} fill="currentColor" stroke="white" strokeWidth={1}>
          {name && <title>{name}</title>}
        </circle>
      ))}
      {endpoints && coords.length > 0 && (
        <>
          <circle {...project(coords[0])} r={4} fill={lines[0].color} opacity={0.9} />
          <circle
            {...project(coords[coords.length - 1])}
            r={4}
            fill="white"
            stroke={lines[lines.length - 1].color}
            strokeWidth="1.5"
            opacity={0.9}
          />
        </>
      )}
    </svg>
  )
}
