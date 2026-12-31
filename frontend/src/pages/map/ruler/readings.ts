import { lngNear } from '@/lib/catmull-rom'
import { cachedNumberFormat } from '@/lib/numberFormat'
import type { UnitFormatOptions } from '@/lib/units'
import { measureArea } from './area'
import { arc } from './geometry'
import { pathDistances } from './paths'
import type { Leg, Measurement, Point, Problem, Sample, Span } from './types'

export function totals(legs: Leg[], closed: boolean) {
  const error = legs.find(leg => leg.error)?.error
  const pending = legs.some(leg => leg.pending)
  const complete = !pending && !error && legs.length > 0
  const length = complete ? legs.reduce((sum, leg) => sum + leg.length, 0) : null
  const region = closed && complete ? measureArea(legs.flatMap(({ path }, i) => (i ? path.slice(1) : path))) : null
  return { length, region, error, pending, complete }
}

/** A straight-line preview replaces the confirmed total. Along paths, only confirmed legs count. */
export function shownTotal(
  { mode, closed }: Pick<Measurement, 'mode' | 'closed'>,
  confirmed: number | null,
  preview: { total: number; closed: boolean } | null | undefined,
) {
  return mode === 'air' && preview ? { length: preview.total, closed: preview.closed } : { length: confirmed, closed }
}

/** The total beside the mouse pointer. None over a target that cannot be placed. */
export function pointerTotal(
  value: Pick<Measurement, 'mode' | 'closed'>,
  confirmed: number | null,
  preview: { problem: Problem | null; reading: { total: number; closed: boolean } | null } | null,
) {
  if (preview?.problem && preview.problem !== 'duplicate') return null
  return shownTotal(value, confirmed, preview?.reading).length
}

export function formatArea(m2: number, { locale, units }: UnitFormatOptions) {
  // Compare in square metres. A rounded feet-per-metre factor misses exact boundaries.
  const scales: [number, string][] =
    units === 'imperial'
      ? [
          [2_589_988.110336, 'mi²'],
          [4046.8564224, 'ac'],
          [0.09290304, 'ft²'],
        ]
      : [
          [1_000_000, 'km²'],
          [10_000, 'ha'],
          [1, 'm²'],
        ]
  const [scale, unit] = scales.find(([threshold]) => m2 >= threshold) ?? scales[2]
  return cachedNumberFormat({ maximumSignificantDigits: 5 }, locale).format(m2 / scale) + ' ' + unit
}

export function legRange(legs: Leg[], samples: Sample[], index: number): Span | null {
  if (index < 0 || !legs[index] || !samples.length) return null
  let start = 0
  for (let i = 0; i < index; i++) start += legs[i].length
  const end = start + legs[index].length
  const a = samples.findIndex(s => s.distance === start)
  const b = samples.findIndex(s => s.distance === end)
  return a >= 0 && b > a ? [a, b] : null
}

function appendBends(points: Point[], leg: Leg, start: number, from: number, to: number) {
  const along = pathDistances(leg.path)
  for (let i = 1; i < leg.path.length; i++) {
    const at = start + along[i]
    if (at > from && at < to) points.push(leg.path[i])
  }
}

// Keep the original bends between the two sample boundaries.
export function rangePath(legs: Leg[], samples: Sample[], span: Span | null) {
  if (!span) return []
  const from = samples[Math.min(...span)]
  const to = samples[Math.max(...span)]
  if (!from || !to || from === to) return []
  const points = [from.point]
  let start = 0
  for (const leg of legs) {
    if (start >= to.distance) break
    if (start + leg.length > from.distance) {
      appendBends(points, leg, start, from.distance, to.distance)
    }
    start += leg.length
  }
  points.push(to.point)
  return points
}

export function rangeBounds(points: Point[], center: number): [number, number, number, number] {
  let west = Infinity,
    east = -Infinity,
    south = Infinity,
    north = -Infinity,
    longitude = center
  for (const [i, p] of points.entries()) {
    for (const { lat, lng } of i ? arc(points[i - 1], p) : [p]) {
      longitude = lngNear(lng, longitude)
      west = Math.min(west, longitude)
      east = Math.max(east, longitude)
      south = Math.min(south, lat)
      north = Math.max(north, lat)
    }
  }
  return [west, south, east, north]
}
