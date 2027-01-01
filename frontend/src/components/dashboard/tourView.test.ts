import { describe, expect, it } from 'vitest'
import type { TourPoint } from '@/api/activities'
import { pointAt, reliefPath, tourProfile, tourView, trackPath } from './tourView'

const size = { width: 1248, height: 540 }
const line: TourPoint[] = [
  [11, 47, 0, 600],
  [11.1, 47.05, 9000, 1400],
  [11.2, 47.02, 18000, 900],
]

describe('tourView', () => {
  it('lays the picture exactly under the track', () => {
    const view = tourView([line], size)!
    const { bbox, left, top, width, height } = view.relief!
    const close = ([x, y]: [number, number], [a, b]: [number, number]) => {
      expect(x).toBeCloseTo(a, 6)
      expect(y).toBeCloseTo(b, 6)
    }
    close(view.project(bbox[0], bbox[3]), [left, top])
    close(view.project(bbox[2], bbox[1]), [left + width, top + height])
  })

  it('covers the whole view and keeps the track inside above the profile', () => {
    for (const width of [358, 700, 1239, 1248]) {
      const view = tourView([line], { width, height: 400 })!
      const relief = view.relief!
      expect(relief.left).toBeLessThanOrEqual(0)
      expect(relief.top).toBeLessThanOrEqual(0)
      expect(relief.left + relief.width).toBeGreaterThanOrEqual(width)
      expect(relief.top + relief.height).toBeGreaterThanOrEqual(400)
      for (const [lng, lat] of line) {
        const [x, y] = view.project(lng, lat)
        expect(x).toBeGreaterThan(0)
        expect(x).toBeLessThan(width)
        expect(y).toBeGreaterThan(0)
        expect(y).toBeLessThan(400 * 0.7)
      }
    }
  })

  it('asks for the same picture while the width changes within a step', () => {
    const path = (width: number) => reliefPath(tourView([line], { width, height: 540 })!.relief!, 'light', 1)
    expect(path(1201)).toBe(path(1239))
    expect(path(1201)).not.toBe(path(1241))
  })

  it('shows at least two kilometres around a very short track', () => {
    const view = tourView([[[11, 47, 0, 600] as TourPoint, [11.0001, 47, 8, 600] as TourPoint]], size)!
    const [west, , east] = view.relief!.bbox
    expect((east - west) * 111_320 * Math.cos((47 * Math.PI) / 180)).toBeGreaterThanOrEqual(2000)
  })

  it('draws a track across the 180th meridian in one piece and asks for no picture', () => {
    const across: TourPoint[] = [
      [179.95, -17, 0, 10],
      [-179.95, -17.02, 10_000, 20],
    ]
    const view = tourView([across], size)!
    expect(view.relief).toBeNull()
    const [from] = view.project(179.95, -17)
    const [to] = view.project(-179.95, -17.02)
    expect(to).toBeGreaterThan(from)
    expect(to - from).toBeLessThan(size.width)
  })

  it('asks for no picture of a track that is too long for one', () => {
    const long: TourPoint[] = [
      [11, 45, 0, 10],
      [11, 48.5, 400_000, 20],
    ]
    const view = tourView([long], size)!
    expect(view.relief).toBeNull()
    expect(trackPath([long], view)).toMatch(/^M.*L/)
  })

  it('has no view without a point or before it is laid out', () => {
    expect(tourView([], size)).toBeNull()
    expect(tourView([line], { width: 0, height: 0 })).toBeNull()
  })
})

describe('reliefPath', () => {
  it('stays within the largest picture of the server', () => {
    const area = tourView([line], size)!.relief!
    const params = new URLSearchParams(reliefPath(area, 'dark', 3).split('?')[1])
    expect(Number(params.get('width'))).toBeLessThanOrEqual(2000)
    expect(Number(params.get('height'))).toBeLessThanOrEqual(1000)
    expect(params.get('theme')).toBe('dark')
  })
})

describe('trackPath and tourProfile', () => {
  const second: TourPoint[] = [
    [11.3, 47, 18000, 900],
    [11.4, 47, 26000, null],
    [11.5, 47, 30000, 700],
    [11.6, 47, 36000, 500],
  ]

  it('does not connect two legs', () => {
    const view = tourView([line, second], size)!
    expect(trackPath([line, second], view).match(/M/g)).toHaveLength(2)
  })

  it('leaves a gap where the elevation is missing', () => {
    const profile = tourProfile([line, second], size)!
    expect(profile.line.match(/M/g)).toHaveLength(3)
    expect(profile.x(36000)).toBe(size.width)
    expect(profile.y(1400)).toBeLessThan(profile.y(500))
    expect(profile.ground.match(/M/g)).toHaveLength(1)
  })

  it('has elevations below the sea and no profile without any', () => {
    const dutch: TourPoint[] = [
      [4.6, 52.3, 0, -4],
      [4.7, 52.3, 7000, 3],
    ]
    const profile = tourProfile([dutch], size)!
    expect(profile.y(-4)).toBeLessThanOrEqual(size.height)
    expect(tourProfile([dutch.map(([x, y, d]) => [x, y, d, null] as const)], size)).toBeNull()
  })
})

describe('pointAt', () => {
  it('returns the closest point', () => {
    expect(pointAt(line, 0)).toBe(line[0])
    expect(pointAt(line, 4400)).toBe(line[0])
    expect(pointAt(line, 4600)).toBe(line[1])
    expect(pointAt(line, 99_000)).toBe(line[2])
    expect(pointAt([], 5)).toBeUndefined()
  })
})
