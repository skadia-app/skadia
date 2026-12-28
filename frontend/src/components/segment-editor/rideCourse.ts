import type { CoursePass } from '@/api/segments'
import type { StreamPoint } from '@/api/types'
import type { IndexRange } from '@/hooks/useRangeBrush'
import { normalizeLng } from '@/lib/catmull-rom'
import { findClosestIdx } from '@/lib/utils'
import { measureCourse, type CoursePoint, type MeasuredCourse } from './measuredCourse'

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
