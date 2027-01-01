import { latToWorldY, lngToWorldX } from '@/lib/webMercator'

/** The lines of a GeoJSON track; empty if it has none that can be drawn. */
function trackLines(track: string): GeoJSON.Position[][] {
  try {
    const geometry: GeoJSON.Geometry = JSON.parse(track)
    const parts =
      geometry.type === 'LineString'
        ? [geometry.coordinates]
        : geometry.type === 'MultiLineString'
          ? geometry.coordinates
          : []
    return parts.filter(
      line =>
        Array.isArray(line) &&
        line.length >= 2 &&
        line.every(p => Array.isArray(p) && Number.isFinite(p[0]) && Number.isFinite(p[1]) && Math.abs(p[1]) < 90),
    )
  } catch {
    return []
  }
}

/**
 * SVG paths of GeoJSON tracks in the projection of the maps, all in the same
 * local coordinates, and the view box around them. Null if none can be drawn.
 */
export function trackShapes(tracks: readonly (string | null | undefined)[]) {
  // Subtract the origin before handing positions to SVG, so that even short
  // tracks keep their detail.
  let west = Infinity,
    north = Infinity,
    east = -Infinity,
    south = -Infinity
  let origin: GeoJSON.Position | undefined
  const paths = tracks.map(track => {
    if (!track) return ''
    return trackLines(track)
      .map(line =>
        line
          .map(([lng, lat], index) => {
            origin ??= [lng, latToWorldY(lat, 18)]
            const delta = lng - origin[0]
            const x = lngToWorldX(delta - 360 * Math.round(delta / 360), 18) - lngToWorldX(0, 18)
            const y = latToWorldY(lat, 18) - origin[1]
            west = Math.min(west, x)
            east = Math.max(east, x)
            north = Math.min(north, y)
            south = Math.max(south, y)
            return `${index ? 'L' : 'M'}${x.toFixed(2)} ${y.toFixed(2)}`
          })
          .join(''),
      )
      .join('')
  })
  if (!origin) return null
  const padding = Math.max(east - west, south - north, 1) * 0.045
  return {
    paths,
    viewBox: `${west - padding} ${north - padding} ${east - west + 2 * padding} ${south - north + 2 * padding}`,
  }
}
