import { cumulativeDistancesM } from '@/lib/geoUtils'
import { MAX_LATITUDE, MAX_LONGITUDE } from '@/lib/mapLayerArea'
import { type GpxFailure, type GpxNotice, type GpxPosition, type GpxPreview, limits } from './preview'

export class InvalidGpx extends Error {
  constructor(readonly reason: GpxFailure) {
    super(reason)
  }
}

export function checkLimit(key: keyof typeof limits, count: number) {
  if (!Number.isFinite(count) || count > limits[key]) throw new InvalidGpx(key)
}

export function numeric(text: string | undefined) {
  const value = text?.trim()
  if (!value || !/^[+-]?(?:\d+(?:\.\d*)?|\.\d+)(?:[Ee][+-]?\d+)?$/.test(value)) return null
  const n = Number(value)
  return Number.isFinite(n) ? n : null
}

type Point = { coordinates: GpxPosition; elevation: number | null }
type LocationError = 'coordinate' | 'latitude'

export function position(lon: string | undefined, lat: string | undefined): GpxPosition | LocationError {
  return gpxPosition(numeric(lon), numeric(lat))
}

export function gpxPosition(x: number | null, y: number | null): GpxPosition | LocationError {
  if (
    x === null ||
    y === null ||
    !Number.isFinite(x) ||
    !Number.isFinite(y) ||
    Math.abs(x) > MAX_LONGITUDE ||
    Math.abs(y) > 90
  )
    return 'coordinate'
  if (Math.abs(y) > MAX_LATITUDE) return 'latitude'
  return [x === MAX_LONGITUDE ? -MAX_LONGITUDE : x, y]
}

export function samePlace(a: GpxPosition, b: GpxPosition) {
  return a[0] === b[0] && a[1] === b[1]
}

export function invalidDistanceIndex(distances: number[]) {
  return distances.findIndex((d, i) => !Number.isFinite(d) || (i > 0 && d <= distances[i - 1]))
}

function append(points: Point[], point: Point) {
  const last = points.at(-1)
  if (last && samePlace(last.coordinates, point.coordinates)) last.elevation ??= point.elevation
  else points.push(point)
}

// A broken segment ends a run even when the next valid segment starts
// at the last known point. Never join separate tracks or routes.
export class Course {
  name = ''
  type = ''
  private segment = 0
  private points: Point[] = []
  private run?: { points: Point[]; distances: number[] }
  private runs: { points: Point[]; distances: number[] }[] = []
  private problem?: LocationError
  private missingHeights = 0

  constructor(
    readonly kind: 'trk' | 'rte',
    readonly source: number,
    private preview: GpxPreview,
  ) {}

  startSegment() {
    this.segment++
    this.points = []
    this.problem = undefined
    this.missingHeights = 0
  }

  add(place: GpxPosition | LocationError, elevation: number | null, invalid: boolean) {
    if (invalid) this.missingHeights++
    if (typeof place === 'string') this.problem ??= place
    else append(this.points, { coordinates: place, elevation })
  }

  private warn(reason: GpxNotice['reason'], count = 1, segment = this.segment) {
    this.preview.notices.push({
      kind: this.kind,
      source: this.source,
      segment: segment || undefined,
      reason,
      count,
    })
  }

  endSegment() {
    if (this.missingHeights) this.warn('elevation', this.missingHeights)
    if (this.problem || this.points.length < 2) {
      this.warn(this.problem ?? 'empty')
      this.run = undefined
      return
    }
    const last = this.run?.points.at(-1)
    if (!last || !samePlace(last.coordinates, this.points[0].coordinates)) this.run = undefined
    const distances = cumulativeDistancesM(
      this.points.map(p => p.coordinates),
      this.run?.distances.at(-1),
    )
    if (invalidDistanceIndex(distances) >= 0) {
      this.warn('distance')
      this.run = undefined
      return
    }
    if (!this.run) {
      this.run = { points: this.points, distances }
      this.runs.push(this.run)
      return
    }
    for (const point of this.points) append(this.run.points, point)
    for (let i = 1; i < distances.length; i++) this.run.distances.push(distances[i])
  }

  finish() {
    if (!this.segment) this.endSegment()
    const first = this.preview.lines.length
    for (const { points, distances } of this.runs) {
      const coordinates = points.map(p => p.coordinates)
      const id = this.preview.lines.length
      this.preview.lines.push({
        id,
        kind: this.kind,
        source: this.source,
        part: id - first + 1,
        parts: 0,
        name: this.name,
        type: this.type,
        coordinates,
        distanceM: distances.at(-1)!,
        profile: points.map((p, i) => ({ dist_m: distances[i], ele_m: p.elevation })),
      })
    }
    const added = this.preview.lines.slice(first)
    for (const line of added) line.parts = added.length
    return added.reduce((total, line) => total + line.distanceM, 0)
  }
}
