import { describe, expect, it } from 'vitest'
import { EARTH_RADIUS_M } from '@/lib/geoUtils'
import {
  selectionBounds,
  adjust,
  draw,
  handles,
  sideLengths,
  type Circle,
  type Rectangle,
  circlePoint,
} from './selection'
import { footprint, ground, position, project, rad, unproject, type View, type XY } from './projection'
import { outline, visibleHandles } from './outline'

function camera(pitch = 0, bearing = 0, zoom = 4): View {
  return {
    width: 800,
    height: 600,
    origin: { x: 0.99, y: 0.5 },
    focus: { x: 400, y: 300 },
    bearing: bearing * rad,
    roll: 0,
    scale: 512 * 2 ** zoom,
    cosPitch: Math.cos(pitch * rad),
    perspective: Math.sin(pitch * rad) / 900,
  }
}

function near(a: XY, b: XY) {
  expect(a.x).toBeCloseTo(b.x, 8)
  expect(a.y).toBeCloseTo(b.y, 8)
}

describe('projected footprint', () => {
  it('uses the entire rotated, tilted, padded screen and keeps longitudes continuous', () => {
    const view = { ...camera(50, 38), focus: { x: 360, y: 272 }, roll: 0.12 }
    const polygon = footprint(view)!
    expect(polygon).toHaveLength(4)
    expect(polygon.some(([x]) => x > 180)).toBe(true)
    expect(outline(view, { kind: 'viewport', area: { kind: 'polygon', points: polygon } })).toHaveLength(4)
    const pixels = polygon.map(p => project(view, ground(p))!)
    const corners = [
      { x: 0, y: 0 },
      { x: 800, y: 0 },
      { x: 800, y: 600 },
      { x: 0, y: 600 },
    ]
    pixels.forEach((p, i) => near(p, corners[i]))
  })
  it('clips both poles in a rotated low zoom view, without closing or folding the polygon', () => {
    const polygon = footprint(camera(0, 40, 0))!
    expect(polygon.length).toBeGreaterThan(4)
    expect(polygon.length).toBeLessThanOrEqual(8)
    expect(Math.max(...polygon.map(p => p[1]))).toBeCloseTo(85.05112878)
    expect(Math.min(...polygon.map(p => p[1]))).toBeCloseTo(-85.05112878)
    expect(new Set(polygon.map(p => p.join())).size).toBe(polygon.length)
    const lng = footprint(camera(0, 0, 0))!.map(p => p[0])
    expect(Math.max(...lng) - Math.min(...lng)).toBeGreaterThan(360)
  })
  it('clips sky rays to a finite ground band or rejects an unbounded strip', () => {
    const view = camera(80)
    expect(unproject(view, { x: 10, y: 0 })).toBeNull()
    const polygon = footprint(view)!
    expect(polygon).toHaveLength(4)
    expect(polygon.filter(p => p[1] > 85)).toHaveLength(2)
    expect(footprint(camera(80, 90))).toBeNull()
    expect(footprint(view, [{ x: 10, y: 0 }, view.focus])).toBeNull()
    expect(footprint({ ...view, width: 0 })).toBeNull()
  })
})

describe('rectangle editing', () => {
  const view = camera(56, 24)
  const a = { x: 150, y: 105 },
    b = { x: 650, y: 460 }
  const rect = draw('rectangle', view, a, unproject(view, b)!) as Rectangle
  it('retains the drawing plane and the opposite corner after translation and a camera change', () => {
    const before = handles(rect)
    const offset = { x: 0.01, y: -0.07 }
    const shifted = adjust(rect, 'center', {
      x: before[0].point.x + offset.x,
      y: before[0].point.y + offset.y,
    }) as Rectangle
    const after = handles(shifted)
    after.forEach(({ point }, i) => near(point, { x: before[i].point.x + offset.x, y: before[i].point.y + offset.y }))
    const next = { ...camera(15, -60, 3), origin: after[0].point }
    for (const id of [0, 1, 2, 3] as const) {
      const hit = visibleHandles(next, shifted).find(h => h.id === id)!
      const target = unproject(next, { x: hit.pixel.x + 15, y: hit.pixel.y + 10 })!
      const changed = adjust(shifted, id, target)!
      const points = handles(changed)
        .slice(1)
        .map(h => h.point)
      near(points[id], target)
      near(points[(id + 2) % 4], after[((id + 2) % 4) + 1].point)
      const pixels = points.map(p => project(shifted.view, p)!)
      expect(pixels[0].x).toBeCloseTo(pixels[3].x)
      expect(pixels[0].y).toBeCloseTo(pixels[1].y)
    }
    expect(sideLengths(rect)[0]).toBeGreaterThan(sideLengths(rect)[2])
  })
  it('keeps unclipped corners for later moves and rejects collapse even at high zoom', () => {
    const polar = { ...camera(), origin: { x: 0.5, y: 0.01 } }
    const clipped = draw('rectangle', polar, a, unproject(polar, b)!) as Rectangle
    expect(handles(clipped)[1].point.y).toBeLessThan(0)
    expect(clipped.area.points.every(p => p[1] <= 85.05113)).toBe(true)
    expect(adjust(clipped, 'center', { x: 0.5, y: 0.5 })!.area).toEqual(expect.objectContaining({ kind: 'polygon' }))
    const high = camera(50, 47, 22)
    expect(draw('rectangle', high, a, unproject(high, { x: a.x, y: b.y })!)).toBeNull()
    expect(adjust(rect, 0, handles(rect)[3].point)).toBeNull()
  })
})

describe('spherical circle', () => {
  it('uses metres across the date line, keeping radius through moves and center through resizing', () => {
    const view = camera()
    const circle = draw('circle', view, view.focus, ground([-179, 0])) as Circle
    expect(circle.area.radiusM).toBeCloseTo(4.6 * rad * EARTH_RADIUS_M)
    const bounds = selectionBounds(circle, -179)
    expect(bounds[0]).toBeCloseTo(-188.2)
    expect(bounds[2]).toBeCloseTo(-179)
    const moved = adjust(circle, 'center', ground([181, 73])) as Circle
    expect(moved.area.center[0]).toBeCloseTo(-179)
    expect(moved.area.radiusM).toBe(circle.area.radiusM)
    const resized = adjust(moved, 'radius', ground([-179, 75])) as Circle
    expect(resized.area.center).toEqual(moved.area.center)
    expect(resized.area.radiusM).toBeCloseTo(2 * rad * EARTH_RADIUS_M)
    expect(draw('circle', view, view.focus, view.origin)).toBeNull()
  })
  it.each([
    [10, 0, 17000],
    [4, 82, 1250000],
    [3, 15, 15500000],
  ])('bounds visible arc error at zoom %i and latitude %i', (zoom, lat, radiusM) => {
    const circle: Circle = { kind: 'circle', area: { kind: 'circle', center: [179.99, lat], radiusM }, bearing: 0 }
    const center = ground(circle.area.center)
    const view = { ...camera(54, 24, zoom), origin: center }
    if (radiusM > 1e6) view.origin = ground(circlePoint(circle.area, 1.8))
    const segments = outline(view, circle)
    expect(segments.length).toBeGreaterThan(0)
    let checked = 0,
      worst = 0
    for (let i = 0; i < 2000; i++) {
      const p = ground(circlePoint(circle.area, (i * Math.PI) / 1000))
      if (p.y < 0 || p.y > 1) continue
      p.x += Math.round(view.origin.x - p.x)
      const pixel = project(view, p)
      if (!pixel || pixel.x < 1 || pixel.y < 1 || pixel.x > 799 || pixel.y > 599) continue
      checked++
      let best = Infinity
      for (const [a, b] of segments) {
        const x = b.x - a.x,
          y = b.y - a.y
        const t = Math.min(1, Math.max(0, ((pixel.x - a.x) * x + (pixel.y - a.y) * y) / (x * x + y * y))) || 0
        best = Math.min(best, Math.hypot(pixel.x - a.x - t * x, pixel.y - a.y - t * y))
      }
      worst = Math.max(worst, best)
    }
    expect(checked).toBeGreaterThan(0)
    expect(worst).toBeLessThan(1)
  })
  it('retains the exact center on the northern map boundary when resized', () => {
    const view = { ...camera(), origin: { x: 0.5, y: 0 } }
    const circle = draw('circle', view, view.focus, { x: 0.51, y: 0.01 }) as Circle
    expect(handles(circle)[0].point.y).toBe(0)
    const changed = adjust(circle, 'radius', { x: 0.51, y: 0.04 }) as Circle
    expect(changed.area.center).toEqual(circle.area.center)
  })
  it('culls hidden arcs before tessellation at street zoom', () => {
    const view = camera(52, 12, 22)
    const circle = draw('circle', view, view.focus, ground([174, 20]))!
    expect(outline(view, circle)).toEqual([])
    expect(position(view.origin)[0]).toBeCloseTo(176.4)
  })
})
