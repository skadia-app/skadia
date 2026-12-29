import type { RouteElevationPoint, RouteSegment } from '@/api/routes'
import { gpxPosition, samePlace } from '@/lib/gpx/lines'
import { extractElevationProfile, withSampledElevations } from './geometry'
import { isGpxOriginal } from './routeAxis'
import type { RoutePlannerState } from './state'

/** A file leg has one elevation sample per vertex, including missing heights. */
export function originalLeg(
  from: string,
  to: string,
  coordinates: GeoJSON.Position[],
  profile: RouteElevationPoint[],
  includeTotal = false,
): RouteSegment {
  const distance = profile.at(-1)?.dist_m ?? 0
  return withSampledElevations(
    {
      from_waypoint: from,
      to_waypoint: to,
      mode: 'routed',
      gpx_original: true,
      geometry: { type: 'LineString', coordinates },
      smooth: false,
      control_points: [],
      distance_m: distance,
      ...(includeTotal && { total_distance_m: distance }),
      elevation_gain: 0,
      elevation_loss: 0,
    },
    profile,
  )
}

interface FilePoint {
  lng: number
  lat: number
  ele: number | null
}

interface FileEdge {
  from: FilePoint
  to: FilePoint
}

interface SourceEdge {
  edge: FileEdge
  fromCoord: GeoJSON.Position
  toCoord: GeoJSON.Position
}

const normZero = (n: number) => (n === 0 ? 0 : n)

function sameCoordPlace(a: FilePoint, b: FilePoint): boolean {
  return a.lng === b.lng && a.lat === b.lat
}

function sameFilePoint(a: FilePoint, b: FilePoint): boolean {
  return sameCoordPlace(a, b) && a.ele === b.ele
}

function sameFileEdge(a: FileEdge | null, b: FileEdge | null): boolean {
  if (!a || !b) return a === b
  return sameFilePoint(a.from, b.from) && sameFilePoint(a.to, b.to)
}

function filePoint(c: GeoJSON.Position, ele: number | null): FilePoint | null {
  if (c.length !== 2 || (ele !== null && !Number.isFinite(ele))) return null
  const pos = gpxPosition(c[0], c[1])
  if (typeof pos === 'string') return null
  return { lng: normZero(pos[0]), lat: normZero(pos[1]), ele: ele === null ? null : normZero(ele) }
}

/** Directed edges include the exact file elevations on both sides. */
function originalEdges(segment: RouteSegment): SourceEdge[] | null {
  const coords = segment.geometry?.coordinates
  if (!coords || coords.length < 2) return null
  const profile = extractElevationProfile(segment.elevation_profile)
  if (profile?.length !== coords.length) return null
  const edges: SourceEdge[] = []
  let prev: FilePoint | null = null
  let prevCoord: GeoJSON.Position | null = null
  for (let i = 0; i < coords.length; i++) {
    const point = filePoint(coords[i], profile[i].ele_m)
    if (!point) return null
    if (prev && prevCoord) {
      edges.push({ edge: { from: prev, to: point }, fromCoord: prevCoord, toCoord: coords[i] })
    }
    prev = point
    prevCoord = coords[i]
  }
  return edges
}

/** Linear-time KMP edge matching (matches backend `routing.matchEdges`). */
function matchEdges(source: (SourceEdge | null)[], part: SourceEdge[], start: number): number {
  const prefix = new Int32Array(part.length)
  const advance = (n: number, edge: FileEdge | null) => {
    let k = n
    while (k > 0 && !sameFileEdge(part[k].edge, edge)) k = prefix[k - 1]
    if (sameFileEdge(part[k].edge, edge)) k++
    return k
  }
  for (let i = 1; i < part.length; i++) prefix[i] = advance(prefix[i - 1], part[i].edge)
  let n = 0
  for (let i = start; i < source.length; i++) {
    n = advance(n, source[i]?.edge ?? null)
    if (n === part.length) return i + 1
  }
  return -1
}

export type OriginalsCheckResult = 'preserved' | 'replaced' | 'invalid'

export interface OriginalReplacementDecision {
  status: OriginalsCheckResult
  needsConfirmation: boolean
  /** Contiguous replaced or removed original sub-lines from `before`, in travel order. */
  highlightLines: GeoJSON.Position[][]
  /** Number of contiguous replaced or removed original stretches. */
  affectedCount: number
  /** True when every original edge from `before` is replaced or removed. */
  wholeRoute: boolean
}

// A calculated leg separates runs of original edges. Each comparison consumes
// a run in travel order, without copying the rest of the track at every split.
function referenceEdges(reference: RouteSegment[]) {
  const source: (SourceEdge | null)[] = []
  let invalid = false
  let count = 0
  for (const segment of reference) {
    const part = isGpxOriginal(segment) ? originalEdges(segment) : null
    if (!part) {
      if (isGpxOriginal(segment)) invalid = true
      source.push(null)
      continue
    }
    count += part.length
    for (const edge of part) source.push(edge)
  }

  return { source, invalid, count }
}

function compareOriginals(reference: RouteSegment[], candidates: RouteSegment[]) {
  const { source, invalid, count } = referenceEdges(reference)
  const consumed = new Uint8Array(source.length)
  let remaining = count
  let cursor = 0
  const missing = new Set<number>()
  for (const [index, segment] of candidates.entries()) {
    if (!isGpxOriginal(segment)) continue
    const part = originalEdges(segment)
    const end = part ? matchEdges(source, part, cursor) : -1
    if (!part || end < 0) {
      missing.add(index)
      continue
    }
    consumed.fill(1, end - part.length, end)
    cursor = end
    remaining -= part.length
  }
  return { source, consumed, invalid, totalEdges: count, remaining, missing }
}

function checkStatus(invalid: boolean, remaining: number, missing: Set<number>): OriginalsCheckResult {
  if (invalid || missing.size) return 'invalid'
  return remaining === 0 ? 'preserved' : 'replaced'
}

function unconsumedLines(source: (SourceEdge | null)[], consumed: Uint8Array): GeoJSON.Position[][] {
  const lines: GeoJSON.Position[][] = []
  let current: GeoJSON.Position[] | null = null
  let prevTo: FilePoint | null = null

  for (let i = 0; i < source.length; i++) {
    const item = source[i]
    if (!item || consumed[i]) {
      current = null
      prevTo = null
      continue
    }
    if (!current || !prevTo || !sameCoordPlace(prevTo, item.edge.from)) {
      current = [item.fromCoord, item.toCoord]
      lines.push(current)
    } else {
      current.push(item.toCoord)
    }
    prevTo = item.edge.to
  }

  return lines
}

export function originalsPreserved(before: RouteSegment[], after: RouteSegment[]): OriginalsCheckResult {
  const { invalid, remaining, missing } = compareOriginals(before, after)
  return checkStatus(invalid, remaining, missing)
}

/**
 * Evaluates in one forward pass whether saving `after` over `before` replaces
 * original GPX edges, which exact sub-lines are affected, how many stretches
 * are affected, and whether the entire original course is replaced.
 */
export function originalReplacementDecision(
  before: RouteSegment[],
  after: RouteSegment[],
): OriginalReplacementDecision {
  const { source, consumed, invalid, totalEdges, remaining, missing } = compareOriginals(before, after)
  const status = checkStatus(invalid, remaining, missing)
  if (status !== 'replaced') {
    return { status, needsConfirmation: false, highlightLines: [], affectedCount: 0, wholeRoute: false }
  }
  const highlightLines = unconsumedLines(source, consumed)
  return {
    status,
    needsConfirmation: true,
    highlightLines,
    affectedCount: highlightLines.length,
    wholeRoute: totalEdges > 0 && remaining === totalEdges,
  }
}

/** Before dropping flags on undo, split a former leg wherever the saved
 * originals start or end inside it. Cuts are vertex indices in that leg. */
export function originalBoundaryCuts(before: RouteSegment[], after: RouteSegment[]) {
  const cuts = new Map<RouteSegment, number[]>()
  if (!before.some(isGpxOriginal) || !after.some(isGpxOriginal)) return cuts
  const { consumed, invalid, remaining } = compareOriginals(before, after)
  if (invalid || !remaining) return cuts
  let offset = 0
  for (const segment of before) {
    // Each regular segment separates runs with one null entry in referenceEdges.
    const length = isGpxOriginal(segment) ? segment.geometry!.coordinates.length - 1 : 1
    const indices = []
    for (let i = 1; i < length; i++) {
      if (consumed[offset + i] !== consumed[offset + i - 1]) indices.push(i)
    }
    if (indices.length) cuts.set(segment, indices)
    offset += length
  }
  return cuts
}

/** Preserve undo geometry and heights without restoring a removed original flag. */
export function stripRemovedOriginals(segments: RouteSegment[], savedSegments: RouteSegment[]): RouteSegment[] {
  if (!segments.some(isGpxOriginal)) return segments
  const { missing } = compareOriginals(savedSegments, segments)
  if (!missing.size) return segments
  return segments.map((segment, index) => {
    if (!missing.has(index)) return segment
    const { gpx_original: _dropped, ...withoutOriginal } = segment
    return withoutOriginal
  })
}

/**
 * Finds an exact interior vertex index (`0 < i < coords.length - 1`) of a
 * `gpx_original` segment matching `latlng` by canonical GPX coordinates.
 */
export function findOriginalVertexAt(
  segment: RouteSegment,
  latlng: [number, number],
  requested?: number,
): number | null {
  if (!isGpxOriginal(segment)) return null
  const coords = segment.geometry?.coordinates
  if (!coords || coords.length < 3) return null
  if (requested !== undefined && Number.isInteger(requested) && requested > 0 && requested < coords.length - 1)
    return requested
  const target = gpxPosition(latlng[1], latlng[0])
  if (typeof target === 'string') return null
  for (let i = 1; i < coords.length - 1; i++) {
    const c = coords[i]
    if (c.length < 2) continue
    const point = gpxPosition(c[0], c[1])
    if (typeof point !== 'string' && samePlace(point, target)) return i
  }
  return null
}

export function adjacentOriginals(segments: RouteSegment[], waypointId: string) {
  return segments.filter(
    leg => (leg.to_waypoint === waypointId || leg.from_waypoint === waypointId) && isGpxOriginal(leg),
  )
}

/** Keep the GPX save contract until the last replacement has been saved. */
export function usesGpxPath(state: Pick<RoutePlannerState, 'segments' | 'loadedRoute' | 'gpxDraft'>) {
  return state.gpxDraft !== null || hasGpxOriginals(state)
}

/** True when either the active route or the loaded server route contains original GPX sections. */
export function hasGpxOriginals(state: Pick<RoutePlannerState, 'segments' | 'loadedRoute'>): boolean {
  return state.segments.some(isGpxOriginal) || Boolean(state.loadedRoute?.segments.some(isGpxOriginal))
}
