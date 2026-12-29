import { climbAndDescent } from '@/hooks/routePlanner/geometry'
import { locateDistance } from '@/hooks/routePlanner/routeAxis'
import { interpolate } from './geometry'
import { pathDistances } from './paths'
import type { Leg, Sample, Span } from './types'

const MAX_INTERVAL_M = 30

/** Every measured point is a sample. Bends within a leg affect position and
 * distance but do not reset its evenly spaced intervals. */
export function terrainSamples(legs: Leg[]): Sample[] {
  const samples: Sample[] = []
  let start = 0
  for (const { path, length } of legs) {
    const distances = pathDistances(path)
    const intervals = Math.ceil(length / MAX_INTERVAL_M)
    if (!samples.length) samples.push({ point: path[0], distance: 0, height: null })
    for (let i = 1; i < intervals; i++) {
      const offset = (length * i) / intervals
      const { index, t } = locateDistance(distances, offset)
      const point = t === 0 ? path[index] : interpolate(path[index], path[index + 1], t)
      samples.push({ point, distance: start + offset, height: null })
    }
    start += length
    samples.push({ point: path[path.length - 1], distance: start, height: null })
  }
  return samples
}

function slope(first: Sample, last: Sample) {
  const length = last.distance - first.distance
  const delta = first.height === null || last.height === null ? null : last.height - first.height
  return { delta, grade: delta !== null && length > 0 ? (delta / length) * 100 : null }
}

export function terrainStats(samples: Sample[], span: Span | null) {
  const [a, b] = span ?? [0, samples.length - 1]
  const start = Math.min(a, b)
  const end = Math.max(a, b)
  if (!samples[start] || !samples[end]) return { gain: null, loss: null, delta: null, grade: null }
  const ends = slope(samples[start], samples[end])
  const heights = samples.slice(start, end + 1).map(s => s.height)
  if (heights.includes(null)) return { ...ends, gain: null, loss: null }
  const [gain, loss] = climbAndDescent(heights)
  return { ...ends, gain, loss }
}

export function localGrade(samples: Sample[], index: number): number | null {
  const sample = samples[index]
  if (!sample || sample.height === null) return null
  return slope(samples[index - 1] ?? sample, samples[index + 1] ?? sample).grade
}
