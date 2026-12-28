import { cumulativeDistancesM } from './geoUtils'

const invalidReasons = ['coordinates', 'too_few_points', 'too_many_points', 'too_short'] as const
type InvalidReason = (typeof invalidReasons)[number]

export function segmentCourseReason(value: unknown): InvalidReason | undefined {
  return invalidReasons.find(reason => reason === value)
}

export function validateSegmentCourse(points: [number, number][]): InvalidReason | undefined {
  if (points.length > 100_000) return 'too_many_points'
  if (points.some(([x, y]) => !Number.isFinite(x) || !Number.isFinite(y) || Math.abs(x) > 180 || Math.abs(y) > 90))
    return 'coordinates'
  if (!points.some(([x, y]) => x !== points[0][0] || y !== points[0][1])) return 'too_few_points'
  // Near the threshold defer to the server's ellipsoidal measurement.
  if ((cumulativeDistancesM(points).at(-1) ?? 0) * 1.005 <= 40) return 'too_short'
}

type CoursePoint = [number, number]

export function segmentLine(raw: string | undefined): CoursePoint[] | null {
  if (!raw) return null
  try {
    const line = JSON.parse(raw) as GeoJSON.Geometry
    if (line.type !== 'LineString' || line.coordinates.length < 2) return null
    if (!line.coordinates.every(([x, y]) => Number.isFinite(x) && Number.isFinite(y))) return null
    return line.coordinates as CoursePoint[]
  } catch {
    return null
  }
}

/** Keep adjacent points and both courses on the same world copy at the date line. */
export function unwrapSegmentLine(points: CoursePoint[], anchor = points[0]?.[0]): CoursePoint[] {
  let previous = anchor
  return points.map(([lng, lat]) => {
    previous = lng + 360 * Math.round((previous - lng) / 360)
    return [previous, lat]
  })
}
