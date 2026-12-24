import type { CoordRange } from '@/api/routes'

/** The points of a line that a range covers, or null if it has no length. */
export function rangeLine<T>(line: T[], { from, to }: CoordRange): T[] | null {
  const points = line.slice(Math.max(0, from), to + 1)
  return points.length > 1 ? points : null
}
