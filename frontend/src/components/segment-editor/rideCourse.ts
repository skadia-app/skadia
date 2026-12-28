import type { CoursePass } from '@/api/segments'
import type { StreamPoint } from '@/api/types'
import { haversineM } from '@/lib/geoUtils'
import { joinPiece, pieceRange, startPiece } from './courseDraft'
import type { IndexRange } from '@/hooks/useRangeBrush'
import { normalizeLng } from '@/lib/catmull-rom'
import { findClosestIdx } from '@/lib/utils'
import {
  measureCourse,
  pointAtMetres,
  projectOnEdge,
  courseSlice,
  type CourseRange,
  type Mark,
  type CoursePoint,
  type MeasuredCourse,
} from './measuredCourse'

export function recordedPoints(streams: StreamPoint[]) {
  return streams.flatMap(({ lat, lng, altitude_m, time }) =>
    lat != null && lng != null ? [{ lat, lng, elevation: altitude_m ?? null, time }] : [],
  )
}

export type Recording = ReturnType<typeof recordedPoints>

export function measuredRecording(track: Recording) {
  return measureCourse(track.map(({ lng, lat }): CoursePoint => [normalizeLng(lng), lat]))
}

export function preferredPass(passes: CoursePass[]) {
  for (let i = passes.length - 1; i >= 0; i--) if (!passes[i].reversed) return passes[i]
  return passes[passes.length - 1]
}

export function passRange(track: Recording, pass: CoursePass): IndexRange {
  const times = track.map(p => Date.parse(p.time))
  return [findClosestIdx(times, Date.parse(pass.started_at)), findClosestIdx(times, Date.parse(pass.ended_at))]
}

export function rideSection(line: MeasuredCourse, [a, b]: IndexRange, reversed: boolean) {
  const coords = line.coords.slice(a, b + 1)
  return measureCourse(reversed ? coords.reverse() : coords)
}

export interface Visit {
  at: number
  time: number
  offset: number
}

// Allow only rounding at a boundary after converting longitude to metres.
const epsilonM = 1e-8
export function needsBridge(offset: number) {
  return offset + epsilonM >= 0.1
}
export function needsApproval(offset: number) {
  return offset + epsilonM >= 5
}

export function sourceVisits(line: MeasuredCourse, track: Recording, point: CoursePoint) {
  const { coords, distancesM: m } = line
  const visits: Visit[] = []
  const radius = 30 + epsilonM
  let best: Visit | undefined
  for (let i = 0; i < coords.length - 1; i++) {
    const b = coords[i + 1]
    const { t, offsetM } = projectOnEdge(coords[i], b, point)
    if (offsetM <= radius && (!best || offsetM + epsilonM < best.offset)) {
      const aTime = Date.parse(track[i].time)
      best = {
        at: t === 1 ? m[i + 1] : m[i] + t * (m[i + 1] - m[i]),
        time: aTime + t * (Date.parse(track[i + 1].time) - aTime),
        offset: offsetM,
      }
    }
    // An edge may cross the circle even when both samples lie outside it.
    if (best && (i === coords.length - 2 || haversineM(point[1], point[0], b[1], b[0]) > radius)) {
      visits.push(best)
      best = undefined
    }
  }
  return visits
}

export function chooseVisit(visit: Visit) {
  return { visit, end: visit.at, confirmed: false }
}

export function closestVisit(visits: Visit[]) {
  return visits.reduce((a, b) => (a.offset <= b.offset + epsilonM ? a : b))
}

export function sliderWindow(at: number, length: number): CourseRange {
  const left = Math.max(0, Math.min(length - 1000, at - 500))
  return [left, Math.min(length, left + 1000)]
}

export function extensionPiece(draft: MeasuredCourse, side: Mark, line: MeasuredCourse, visit: Visit, end: number) {
  const piece = startPiece(draft, [0, draft.lengthM], side)
  const base = piece.fixed.from
  const from = visit.at
  const section = courseSlice(line, [Math.min(from, end), Math.max(from, end)])
  if (end < from) section.reverse()
  if (needsBridge(visit.offset)) section.unshift(base)
  else {
    // At a stop, the join may be represented by several consecutive samples.
    let first = 1
    while (
      first < section.length - 1 &&
      !needsBridge(haversineM(base[1], base[0], section[first][1], section[first][0]))
    )
      first++
    section.splice(0, first, base)
  }
  const lengthM = Math.abs(end - from) + (needsBridge(visit.offset) ? visit.offset : 0)
  return { piece, section, lengthM }
}

export function applyExtension(draft: MeasuredCourse, extension: ReturnType<typeof extensionPiece>) {
  const { piece, section } = extension
  const joined = measureCourse(joinPiece(draft, piece, section))
  return { coords: joined.coords, range: pieceRange(draft, piece, section.length, joined) }
}

// Allow lateral drift on two recordings of the same road, while separating
// parallel switchback legs eight metres apart. The hint never blocks an edit.
const returnToleranceM = 7
const returnLengthM = 25
const sampleM = 2.5

// Skip intervals that cannot reach the sample even along their full length.
// This also works across the date line and on irregularly spaced recordings.
function nearbyMetres({ coords, distancesM: m }: MeasuredCourse, point: CoursePoint) {
  let best = returnToleranceM
  let at: number | undefined
  function search(a: number, b: number) {
    if (b - a > 8) {
      const mid = (a + b) >> 1
      const [x, y] = coords[mid]
      const reach = haversineM(point[1], point[0], y, x) - best
      if (m[mid] - m[a] >= reach) search(a, mid)
      if (m[b] - m[mid] >= reach) search(mid, b)
      return
    }
    for (let i = a; i < b; i++) {
      const { offsetM, t } = projectOnEdge(coords[i], coords[i + 1], point)
      if (offsetM > best) continue
      at = m[i] + (m[i + 1] - m[i]) * t
      best = offsetM
    }
  }
  search(0, coords.length - 1)
  return at
}

function returningAlongDraft(recent: number[], side: Mark, at: number | undefined) {
  if (at === undefined) {
    recent.length = 0
    return false
  }
  const progress = side === 'end' ? -at : at
  const step = progress - (recent.at(-1) ?? progress)
  // Tolerate small setbacks, but never jump to another pass at a crossing.
  if (step < -sampleM / 2 || step > sampleM * 2) recent.length = 0
  recent.push(progress)
  if (recent.length <= returnLengthM / sampleM) return false
  // Require sustained progress, so a stationary drift cannot count as a return.
  return progress - recent.shift()! >= returnLengthM * 0.7
}

// Probe only newly reached metres. Once a return is found, moving the thumb
// in either direction only compares against its first qualifying distance.
export function runsBack(draft: MeasuredCourse, side: Mark, source: MeasuredCourse, from: number) {
  function scan(direction: number) {
    let next = 0
    let firstReturn = Infinity
    const recent: number[] = []
    return (distance: number) => {
      while (next <= distance + epsilonM && firstReturn === Infinity) {
        const at = nearbyMetres(draft, pointAtMetres(source, from + direction * next))
        if (returningAlongDraft(recent, side, at)) firstReturn = next
        next += sampleM
      }
      return distance + epsilonM >= firstReturn
    }
  }
  const before = scan(-1)
  const after = scan(1)
  return (to: number) => (to < from ? before(from - to) : after(to - from))
}
