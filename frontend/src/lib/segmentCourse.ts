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
