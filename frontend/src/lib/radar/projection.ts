import type { MapArea } from '../mapLayerArea'
import { TILE_SIZE, type TileCoordinate } from '../tileTemplate'
import { worldXToLng, worldYToLat } from '../webMercator'
import { BLOCK, GRID, type Scale } from './composite'

// Ellipsoidal Lambert azimuthal equal area on the composite's WGS84 ellipsoid.
const radians = Math.PI / 180
const f = 1 / GRID.inverseFlattening
const e2 = f * (2 - f)
const e = Math.sqrt(e2)
function q(sin: number) {
  return (1 - e2) * (sin / (1 - e2 * sin * sin) + Math.atanh(e * sin) / e)
}
const polar = q(1)
const radius = GRID.radius * Math.sqrt(polar / 2)
const origin = GRID.latitude * radians
const sin0 = q(Math.sin(origin)) / polar
const cos0 = Math.sqrt(1 - sin0 * sin0)
const d = (GRID.radius * Math.cos(origin)) / (Math.sqrt(1 - e2 * Math.sin(origin) ** 2) * radius * cos0)

interface Point {
  x: number
  y: number
}

export function project(lng: number, lat: number, scale: Scale): Point {
  const lambda = (lng - GRID.longitude) * radians
  const sin = q(Math.sin(lat * radians)) / polar
  const cos = Math.sqrt(1 - sin * sin)
  const along = cos * Math.cos(lambda)
  const b = radius * Math.sqrt(2 / (1 + sin0 * sin + cos0 * along))
  const metres = scale * GRID.metres
  return {
    x: (GRID.east + b * d * cos * Math.sin(lambda)) / metres,
    y: -(GRID.north + (b / d) * (cos0 * sin - sin0 * along)) / metres,
  }
}

/** Horizontal runs through source cells, grouped by block for reuse at every time. */
export interface Footprint {
  scale: Scale
  runs: Map<number, Uint32Array>
  byteLength: number
}

// A block offset needs 18 bits and length minus one needs 9. Runs in a
// block follow destination pixel order. The remaining 5 bits usually fit
// the advance to the next pixel. A larger gap gets an extra absolute index.
export class BlockRuns {
  private last = 0
  private words: number[] = []

  append(pixel: number, offset: number, length: number) {
    const delta = pixel - this.last
    this.words.push((Math.min(delta, 31) << 27) | ((length - 1) << 18) | offset)
    if (delta >= 31) this.words.push(pixel)
    this.last = pixel
  }

  pack() {
    return new Uint32Array(this.words)
  }
}

export function visitRuns(words: Uint32Array, visit: (pixel: number, start: number, end: number) => void) {
  let pixel = 0
  for (let i = 0; i < words.length; i++) {
    const word = words[i]
    const delta = word >>> 27
    pixel = delta === 31 ? words[++i] : pixel + delta
    const start = word & 0x3ffff
    visit(pixel, start, start + ((word >>> 18) & 511) + 1)
  }
}

type Span = (row: number, from: number, to: number) => void

// Clip a projected pixel to each row it crosses. A bounding rectangle alone
// would pick up showers beyond the tilted edges, particularly far east or west.
export function scanPixel(corners: Point[], scale: Scale, span: Span) {
  const [a, b, c, d] = corners
  const top = Math.max(0, Math.floor(Math.min(a.y, b.y, c.y, d.y)))
  const bottom = Math.min(GRID.height / scale, Math.ceil(Math.max(a.y, b.y, c.y, d.y)))
  for (let row = top; row < bottom; row++) {
    let left = Infinity,
      right = -Infinity
    for (let i = 0; i < 4; i++) {
      let p = corners[i],
        end = corners[(i + 1) % 4]
      if (p.y > end.y) [p, end] = [end, p]
      if (end.y < row || p.y > row + 1) continue
      const slope = p.y === end.y ? 0 : (end.x - p.x) / (end.y - p.y)
      const x = p.x + Math.max(0, row - p.y) * slope
      const other = end.x - Math.max(0, end.y - row - 1) * slope
      left = Math.min(left, x, other)
      right = Math.max(right, x, other)
    }
    const from = Math.max(0, Math.floor(left))
    const to = Math.min(GRID.width / scale, Math.ceil(right))
    if (from < to) span(row, from, to)
  }
}

// At z7 one pixel near the middle of the grid covers about 700 m.
// Let the map magnify this last level with nearest-neighbour sampling.
export const MAX_RADAR_ZOOM = 7

// Rounded outwards from the grid perimeter. Also keeps projection singularities
// on the far side of the globe out of low-zoom tiles.
export const RADAR_BOUNDS: MapArea = [-40, 31, 58, 75]

export function footprint({ z, x, y }: TileCoordinate): Footprint {
  if (
    ![z, x, y].every(Number.isInteger) ||
    z < 0 ||
    z > MAX_RADAR_ZOOM ||
    Math.min(x, y) < 0 ||
    Math.max(x, y) >= 2 ** z
  )
    throw new Error('Invalid radar tile')
  const scale = z <= 5 ? 2 : 1
  const columns = Math.ceil(GRID.width / (scale * BLOCK))
  const parts = new Map<number, BlockRuns>()
  let pixel = 0
  function append(row: number, from: number, to: number) {
    while (from < to) {
      const block = Math.floor(row / BLOCK) * columns + Math.floor(from / BLOCK)
      const length = Math.min(to - from, BLOCK - (from % BLOCK))
      const offset = (row % BLOCK) * BLOCK + (from % BLOCK)
      let part = parts.get(block)
      if (!part) {
        part = new BlockRuns()
        parts.set(block, part)
      }
      part.append(pixel, offset, length)
      from += length
    }
  }

  const longitude = Array.from({ length: TILE_SIZE + 1 }, (_, i) => worldXToLng(x * TILE_SIZE + i, z))
  function line(row: number) {
    const lat = worldYToLat(y * TILE_SIZE + row, z)
    return longitude.map(lng => project(lng, lat, scale))
  }
  const [west, south, east, north] = RADAR_BOUNDS
  let upper = line(0)
  for (let row = 0; row < TILE_SIZE; row++) {
    const lower = line(row + 1)
    if (worldYToLat(y * TILE_SIZE + row, z) < south) break
    if (worldYToLat(y * TILE_SIZE + row + 1, z) > north) {
      upper = lower
      pixel += TILE_SIZE
      continue
    }
    for (let col = 0; col < TILE_SIZE; col++, pixel++) {
      if (longitude[col + 1] < west || longitude[col] > east) continue
      scanPixel([upper[col], upper[col + 1], lower[col + 1], lower[col]], scale, append)
    }
    upper = lower
  }
  const runs = new Map<number, Uint32Array>()
  let byteLength = 0
  for (const [block, values] of parts) {
    const data = values.pack()
    runs.set(block, data)
    byteLength += data.byteLength
  }
  return { scale, runs, byteLength }
}
