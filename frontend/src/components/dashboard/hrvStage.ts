import type { HRVToday } from '@/api/analytics'
import type { Tone } from './Gauge'

/** Below, a little below, within and above the normal range. */
export const HRV_LEVELS: readonly { share: number; tone: Tone; word: 'low' | 'unbalanced' | 'balanced' }[] = [
  { share: 1, tone: 'bad', word: 'low' },
  { share: 1, tone: 'medium', word: 'unbalanced' },
  { share: 2, tone: 'good', word: 'balanced' },
  { share: 1.5, tone: 'medium', word: 'unbalanced' },
]

/** The level of a mean and the place within it, from values as they are shown. */
export function hrvStage(mean: number, limits: NonNullable<HRVToday['limits']>): { level: number; position: number } {
  const value = Math.round(mean)
  const low = Math.round(limits.low_upper_ms)
  const from = Math.round(limits.balanced_lower_ms)
  const to = Math.round(limits.balanced_upper_ms)
  // A level without width has no place for the value but its middle.
  const within = (start: number, end: number) =>
    end > start ? Math.min(1, Math.max(0, (value - start) / (end - start))) : 0.5

  if (value >= from && value <= to) return { level: 2, position: within(from, to) }
  if (value <= low) return { level: 0, position: within(low / 2, low) }
  if (value < from) return { level: 1, position: within(low, from) }
  return { level: 3, position: within(to, to + (to - from)) }
}
