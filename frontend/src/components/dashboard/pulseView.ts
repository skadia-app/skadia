import type { PulsePoint } from '@/api/activities'
import type { Size } from './tourView'

const TOP = 28
/** The place of the minutes. */
const BOTTOM = 26
const MIN_RANGE = 40
const MINUTE_STEPS = [1, 2, 5, 10, 15, 20, 30, 60, 120, 240, 480, 1440]

export interface PulseView {
  line: string
  /** One closed form per stretch. */
  ground: string
  /** Stretches of a single value. */
  dots: [x: number, y: number][]
  x: (second: number) => number
  y: (heartRate: number) => number
  minutes: number[]
  rates: number[]
}

/** Lays a heart rate curve out over the whole size. Null without a curve. */
export function pulseView(pulse: readonly (readonly PulsePoint[])[], { width, height }: Size): PulseView | null {
  const all = pulse.flat()
  const total = all.at(-1)?.[0] ?? 0
  if (total <= 0 || width <= 0 || height <= TOP + BOTTOM) return null

  const rates = all.map(([, rate]) => rate)
  const highest = Math.max(...rates)
  const lowest = Math.min(Math.min(...rates) - 5, highest - MIN_RANGE)
  const x = (second: number) => (second / total) * width
  const y = (rate: number) => TOP + ((highest - rate) / (highest - lowest)) * (height - TOP - BOTTOM)
  const floor = height - BOTTOM
  const place = ([second, rate]: PulsePoint): [number, number] => [x(second), y(rate)]
  const path = (line: readonly PulsePoint[]) =>
    line
      .map(
        (point, i) =>
          `${i ? 'L' : 'M'}${place(point)
            .map(value => value.toFixed(1))
            .join(' ')}`,
      )
      .join('')
  const lines = pulse.filter(line => line.length > 1)

  const step = MINUTE_STEPS.find(minutes => total / 60 / minutes <= Math.max(3, width / 110)) ?? 1440
  const ticks = (from: number, to: number, by: number) => {
    const first = Math.ceil(from / by)
    return Array.from({ length: Math.max(0, Math.floor(to / by) - first + 1) }, (_, i) => (first + i) * by)
  }
  return {
    line: lines.map(path).join(''),
    ground: lines
      .map(line => `${path(line)}L${x(line.at(-1)![0]).toFixed(1)} ${floor}L${x(line[0][0]).toFixed(1)} ${floor}Z`)
      .join(''),
    dots: pulse.filter(line => line.length === 1).map(line => place(line[0])),
    x,
    y,
    // The last one would be cut off at the edge.
    minutes: ticks(step, total / 60, step).filter(minute => x(minute * 60) < width - 24),
    rates: ticks(lowest + 4, highest, highest - lowest > 90 ? 40 : 20),
  }
}
