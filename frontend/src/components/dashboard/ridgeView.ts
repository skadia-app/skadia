import { passed, weekMiddle, weekOf } from './yearRidge'

// Places the years of the ridge as mountain ranges, one behind the other.

/** From this width with the labels on there is room for more and higher years. */
const WIDE = 640
const ROW = { narrow: 32, wide: 40 }
const PEAK = { narrow: 92, wide: 140 }
const YEARS = { narrow: 6, wide: 10 }
/** For the line of the highest summit. */
const MARGIN = 2

/** How many years are shown in a width with the labels. */
export const yearsFor = (width: number) => (width < WIDE ? YEARS.narrow : YEARS.wide)

export interface RangeInput {
  /** The sum of each of the 52 weeks. */
  weeks: readonly number[]
  /** The day on which the range ends, for the running year. */
  until?: string
}

export interface RidgeView {
  height: number
  /** The ground of each year. */
  base: number[]
  /** The upper edge and the closed area of each year. */
  ranges: { edge: string; area: string }[]
}

type Point = [x: number, y: number]

/**
 * A smooth curve through the points that stays between two neighbours: a monotone
 * cubic (Fritsch and Carlson), so that no week looks higher than it was.
 */
export function smoothPath(points: readonly Point[]): string {
  const slopes = points.slice(1).map(([x, y], i) => (y - points[i][1]) / (x - points[i][0]))
  const tangents = points.map((_, i) => {
    const before = slopes[i - 1] ?? 0
    const after = slopes[i] ?? 0
    // The harmonic mean is flat at every peak and never too steep in between.
    return before * after > 0 ? (2 * before * after) / (before + after) : 0
  })
  const at = (x: number, y: number) => `${x.toFixed(1)} ${y.toFixed(1)}`
  return points
    .map(([x, y], i) => {
      if (i === 0) return `M${at(x, y)}`
      const [fromX, fromY] = points[i - 1]
      const third = (x - fromX) / 3
      return `C${at(fromX + third, fromY + tangents[i - 1] * third)} ${at(x - third, y - tangents[i] * third)} ${at(x, y)}`
    })
    .join('')
}

/** The years in front first. All have the same scale. `room` is the number of years from yearsFor. */
export function ridgeView(years: readonly RangeInput[], width: number, room: number): RidgeView {
  const size = room === YEARS.narrow ? 'narrow' : 'wide'
  const highest = Math.max(0, ...years.flatMap(({ weeks }) => weeks))
  const rise = (value: number) => (highest > 0 ? (value / highest) * PEAK[size] : 0)

  // Only as much room above as the years at the back need.
  const behind = (index: number) => (years.length - 1 - index) * ROW[size]
  const top = MARGIN + Math.max(0, ...years.map(({ weeks }, i) => rise(Math.max(0, ...weeks)) - behind(i)))
  const base = years.map((_, i) => top + behind(i) + ROW[size] * 0.5)
  const height = (base[0] ?? 0) + 1

  const ranges = years.map(({ weeks, until }, i) => {
    const end = until ? passed(until) : 1
    const last = until ? weekOf(until) : weeks.length
    const points: Point[] = []
    const add = (share: number, value: number) => points.push([share * width, base[i] - rise(value)])
    add(0, weeks[0])
    for (let week = 1; week <= last; week++) {
      if (weekMiddle(week) < end) add(weekMiddle(week), weeks[week - 1])
    }
    add(end, weeks[last - 1])
    const edge = smoothPath(points) + (until ? `V${height}` : '')
    return { edge, area: `${edge}V${height}H0Z` }
  })
  return { height, base, ranges }
}
