import { locateDistance } from '@/hooks/routePlanner/routeAxis'
import type { Sample, Span } from './types'

export const PLOT_WIDTH = 1000
export const PLOT_HEIGHT = 100

export function orderedSpan(first: number, second: number): Span {
  return first <= second ? [first, second] : [second, first]
}

function verticalScale(samples: Sample[]) {
  let low = Infinity
  let high = -Infinity
  let missing = false
  for (const { height } of samples) {
    if (height === null) {
      missing = true
    } else {
      low = Math.min(low, height)
      high = Math.max(high, height)
    }
  }

  const hasHeights = low !== Infinity
  const padding = hasHeights ? Math.max(2, (high - low) * 0.1) : 0
  const top = hasHeights ? Math.ceil(high + padding) : 0
  const bottom = hasHeights ? Math.floor(low - padding) : 0
  const y = (height: number) => ((top - height) / (top - bottom || 1)) * PLOT_HEIGHT
  const ticks = hasHeights ? [top, (top + bottom) / 2, bottom] : []

  return { y, ticks, missing }
}

export function terrainPlot(samples: Sample[]) {
  const distances = samples.map(sample => sample.distance)
  const distance = distances.at(-1) ?? 0
  const x = (metres: number) => (metres / (distance || 1)) * PLOT_WIDTH
  const nearest = (fraction: number) => {
    const { index, t } = locateDistance(distances, fraction * distance)
    return t > 0.5 ? index + 1 : index
  }
  const { y, ticks, missing } = verticalScale(samples)
  const line: string[] = []
  const area: string[] = []
  let run: string[] = []
  let startX = 0
  function finishRun() {
    if (run.length === 0) return
    if (run.length === 1) {
      // A tiny line and a round cap keep isolated known heights visible.
      line.push(`${run[0]}h0.01`)
    } else {
      const path = run.join('')
      line.push(path)
      area.push(`${path}V${PLOT_HEIGHT}H${startX}Z`)
    }
    run = []
  }

  for (const sample of samples) {
    if (sample.height === null) {
      finishRun()
      continue
    }
    const endX = x(sample.distance)
    if (run.length === 0) startX = endX
    run.push(`${run.length === 0 ? 'M' : 'L'}${endX.toFixed(2)},${y(sample.height).toFixed(2)}`)
  }
  finishRun()

  return { distance, x, y, nearest, ticks, missing, line: line.join(''), area: area.join('') }
}
