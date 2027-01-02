import { describe, expect, it } from 'vitest'
import { ridgeView, smoothPath } from './ridgeView'
import { weekMiddle } from './yearRidge'

const weeks = (values: Record<number, number> = {}) => Array.from({ length: 52 }, (_, i) => values[i + 1] ?? 0)
const numbers = (path: string) => path.match(/-?[\d.]+/g)?.map(Number) ?? []

/** The y of a cubic curve at many places of each of its parts. */
function heights(path: string): number[] {
  const all = numbers(path)
  const result: number[] = []
  for (let i = 2; i + 5 < all.length; i += 6) {
    const [a, b, c, d] = [all[i - 1], all[i + 1], all[i + 3], all[i + 5]]
    for (let t = 0; t <= 1; t += 0.05) {
      result.push((1 - t) ** 3 * a + 3 * (1 - t) ** 2 * t * b + 3 * (1 - t) * t ** 2 * c + t ** 3 * d)
    }
  }
  return result
}

describe('the curve', () => {
  it('goes through every point and never beyond its neighbours', () => {
    const ys = [0, 0, 90, 100, 10, 12, 0, 50, 50, 0]
    const path = smoothPath(ys.map((y, i) => [i * 10, y]))
    for (const [i, y] of ys.entries()) expect(path).toContain(`${(i * 10).toFixed(1)} ${y.toFixed(1)}`)
    const drawn = heights(path)
    expect(Math.max(...drawn)).toBeLessThanOrEqual(100)
    expect(Math.min(...drawn)).toBeGreaterThanOrEqual(0)
    // Flat between two equal weeks.
    expect(
      heights(
        smoothPath([
          [0, 9],
          [1, 50],
          [2, 50],
          [3, 9],
        ]),
      )
        .slice(21, 41)
        .map(Math.round),
    ).toEqual(Array(20).fill(50))
  })
})

describe('the ranges', () => {
  it('share one scale and have room for the highest', () => {
    const { base, ranges, height } = ridgeView(
      [{ weeks: weeks({ 10: 500 }) }, { weeks: weeks({ 20: 1000 }) }],
      1000,
      10,
    )
    const rise = (index: number) => base[index] - Math.min(...heights(ranges[index].edge))
    expect(rise(1)).toBeCloseTo(140, 0)
    expect(rise(0)).toBeCloseTo(70, 0)
    expect(base[0]).toBeGreaterThan(base[1])
    expect(base[1] - rise(1)).toBeGreaterThan(0)
    expect(height).toBeGreaterThan(base[0])
    expect(ranges[1].edge).toContain((weekMiddle(20) * 1000).toFixed(1))
  })

  it('end today in the running year, with the week so far', () => {
    // 13 June is the 164th day, before the middle of week 24.
    const { base, ranges } = ridgeView([{ weeks: weeks({ 24: 800 }), until: '2026-06-13' }], 365, 6)
    const points = numbers(ranges[0].edge)
    expect(points.slice(-3)).toEqual([164, Number((base[0] - 92).toFixed(1)), Number((base[0] + 1).toFixed(1))])
    expect(
      Math.max(
        ...numbers(ranges[0].edge)
          .filter((_, i) => i % 2 === 0)
          .slice(0, -1),
      ),
    ).toBe(164)
  })

  it('can be flat', () => {
    const { base, ranges } = ridgeView([{ weeks: weeks(), until: '2026-01-01' }, { weeks: weeks() }], 300, 6)
    expect(new Set(heights(ranges[1].edge).map(Math.round))).toEqual(new Set([Math.round(base[1])]))
    expect(ranges[0].edge).not.toContain('NaN')
  })
})
