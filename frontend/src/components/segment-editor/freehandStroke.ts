/** Turns the way a pointer took over the map into points of a drawn line. Positions on the screen are not needed. */
import { lngNear } from '@/lib/catmull-rom'
import { latToWorldY, lngToWorldX, worldXToLng, worldYToLat } from '@/lib/webMercator'
import type { Position } from './drawnLine'

/** The points may be this far from the way of the pointer. */
const TOLERANCE_PX = 1.5
/** Over this way, a stroke that joins a point approaches the pointer. */
const JOIN_PX = 40

/** The map shows a zoom level with tiles twice the usual size. */
const pixelZoom = (zoom: number) => zoom + 1

/** With its place on the world map at zoom 0, so that distances need no conversion. */
export interface Sample extends Position {
  x: number
  y: number
}

export interface Stroke {
  /** The positions of the pointer. Longitudes continue across the 180th meridian. */
  samples: Sample[]
  /** The place of the line at which the stroke begins, if it does. */
  from: Position | null
  startZoom: number
  /** At the last sample. */
  zoom: number
  maxZoom: number
}

export const sampleAt = ({ lng, lat }: Position): Sample => ({
  lng,
  lat,
  x: lngToWorldX(lng, 0),
  y: latToWorldY(lat, 0),
})
const near = ({ lng, lat }: Position, to: Position): Position => ({ lng: lngNear(lng, to.lng), lat })

/** Pixels of the screen at a zoom level, as a distance between samples. */
export const px = (pixels: number, zoom: number) => pixels / 2 ** pixelZoom(zoom)

export function beginStroke(at: Position, zoom: number, from: Position | null): Stroke {
  return { samples: [sampleAt(at)], from, startZoom: zoom, zoom, maxZoom: zoom }
}

export function extendStroke(stroke: Stroke, at: Position, zoom: number): void {
  const last = stroke.samples[stroke.samples.length - 1]
  stroke.zoom = zoom
  stroke.maxZoom = Math.max(stroke.maxZoom, zoom)
  const next = near(at, last)
  if (next.lng !== last.lng || next.lat !== last.lat) stroke.samples.push(sampleAt(next))
}

/** How far the pointer has come at each sample. */
export function ways(samples: Sample[]): number[] {
  let way = 0
  return samples.map(({ x, y }, i) => {
    if (i > 0) way += Math.hypot(x - samples[i - 1].x, y - samples[i - 1].y)
    return way
  })
}

/** How long the stroke is on the screen. */
export function strokeLengthPx({ samples, zoom }: Stroke): number {
  return ways(samples)[samples.length - 1] / px(1, zoom)
}

/**
 * The way of the pointer, joined to the points at which it begins or ends. A press rarely hits a point exactly.
 * The distance between them disappears little by little, so that the line has no corner there.
 */
export function strokeLine({ samples, from, startZoom, zoom }: Stroke, to: Position | null = null): Sample[] {
  if (!from && !to) return samples
  const way = ways(samples)
  const length = way[way.length - 1]
  const first = samples[0]
  const last = samples[samples.length - 1]
  const start = sampleAt(from ? near(from, first) : first)
  const end = sampleAt(to ? near(to, last) : last)
  const startReach = Math.min(length, px(JOIN_PX, startZoom))
  const endReach = Math.min(length, px(JOIN_PX, zoom))
  /** 1 at the point, 0 where the line follows the pointer. */
  const share = (distance: number, reach: number) => (reach > 0 ? Math.max(0, 1 - distance / reach) : 1)
  return samples.map((sample, i) => {
    const atStart = share(way[i], startReach)
    const atEnd = share(length - way[i], endReach)
    const x = sample.x + atStart * (start.x - first.x) + atEnd * (end.x - last.x)
    const y = sample.y + atStart * (start.y - first.y) + atEnd * (end.y - last.y)
    return x === sample.x && y === sample.y ? sample : { x, y, lng: worldXToLng(x, 0), lat: worldYToLat(y, 0) }
  })
}

/** The points for the line, without those that it already has where the stroke begins or ends. */
export function strokePoints(stroke: Stroke, to: Position | null = null, line = strokeLine(stroke, to)): Position[] {
  const points = simplified(line, px(TOLERANCE_PX, stroke.maxZoom))
  return points
    .slice(stroke.from ? 1 : 0, to ? Math.max(0, points.length - 1) : undefined)
    .map(({ lng, lat }) => ({ lng, lat }))
}

/** As few of the points as possible, so that all others are at most `tolerance` from the line between them. */
function simplified(points: Sample[], tolerance: number): Sample[] {
  const last = points.length - 1
  const kept = new Set([0, last])
  const parts: [first: number, last: number][] = [[0, last]]
  for (let part = parts.pop(); part; part = parts.pop()) {
    const [a, b] = part
    let farthest = -1
    let distance = tolerance
    for (let i = a + 1; i < b; i++) {
      const d = distanceTo(points[i], points[a], points[b])
      if (d > distance) [farthest, distance] = [i, d]
    }
    if (farthest < 0) continue
    kept.add(farthest)
    parts.push([a, farthest], [farthest, b])
  }
  return points.filter((_, i) => kept.has(i))
}

/** From a point to the stretch between two others. */
export function distanceTo({ x, y }: Pick<Sample, 'x' | 'y'>, a: Sample, b: Sample): number {
  const [dx, dy] = [b.x - a.x, b.y - a.y]
  const square = dx * dx + dy * dy
  const t = square ? Math.min(1, Math.max(0, ((x - a.x) * dx + (y - a.y) * dy) / square)) : 0
  return Math.hypot(x - a.x - t * dx, y - a.y - t * dy)
}
