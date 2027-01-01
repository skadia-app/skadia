import type { TFunction } from 'i18next'
import type { WorkoutStep } from '@/api/types'
import { fmtDuration } from '@/lib/format'
import { distanceFromDisplayValue, formatDistanceCompact, type UnitFormatOptions } from '@/lib/units'

/**
 * The meaning of the raw values of a FIT workout step. The server stores them as the file has them, so every view reads
 * them through this module.
 */

interface WorkoutIntensity {
  labelKey?: string
  badgeClass: string
  barClass: string
}

const WORK = 'bg-orange-100 text-orange-700 dark:bg-orange-900/30 dark:text-orange-400'
const NEUTRAL = 'bg-neutral-100 text-neutral-600 dark:bg-neutral-800 dark:text-neutral-400'

// FIT `intensity`
const INTENSITIES: Record<number, WorkoutIntensity> = {
  0: { labelKey: 'workoutDetail.intensities.active', badgeClass: WORK, barClass: 'bg-orange-400' },
  1: { labelKey: 'workoutDetail.intensities.rest', badgeClass: NEUTRAL, barClass: 'bg-neutral-400' },
  2: {
    labelKey: 'workoutDetail.intensities.warmup',
    badgeClass: 'bg-green-100 text-green-700 dark:bg-green-900/30 dark:text-green-400',
    barClass: 'bg-green-400',
  },
  3: {
    labelKey: 'workoutDetail.intensities.cooldown',
    badgeClass: 'bg-blue-100 text-blue-700 dark:bg-blue-900/30 dark:text-blue-400',
    barClass: 'bg-blue-400',
  },
  4: {
    labelKey: 'workoutDetail.intensities.recovery',
    badgeClass: 'bg-teal-100 text-teal-700 dark:bg-teal-900/30 dark:text-teal-400',
    barClass: 'bg-teal-400',
  },
  5: { labelKey: 'workoutDetail.intensities.interval', badgeClass: WORK, barClass: 'bg-orange-500' },
  6: { labelKey: 'workoutDetail.intensities.other', badgeClass: NEUTRAL, barClass: 'bg-neutral-500' },
}

/** A missing value and one the FIT profile does not know are drawn neutral, never as work. */
export function workoutIntensity(intensity: number | undefined): WorkoutIntensity {
  const known = intensity == null ? undefined : INTENSITIES[intensity]
  return known ?? { badgeClass: NEUTRAL, barClass: 'bg-neutral-400' }
}

/** The number for a value the profile does not know, undefined without one. */
export function intensityLabel(intensity: number | undefined, t: TFunction): string | undefined {
  if (intensity == null) return undefined
  const { labelKey } = workoutIntensity(intensity)
  return labelKey ? t(labelKey) : String(intensity)
}

// FIT `wkt_step_duration`
const TIME = 0
const DISTANCE = 1
const OPEN = 5
const REPEAT_UNTIL_STEPS_COMPLETE = 6
const REPETITION_TIME = 28
const REPS = 29
/** The `repeat_until_…` values. Such a step holds no work of its own, it returns to an earlier step. */
const REPEATS = new Set([REPEAT_UNTIL_STEPS_COMPLETE, 7, 8, 9, 10, 11, 12, 13, 17, 18, 27])

export type StepDuration =
  | { kind: 'time'; seconds: number | null }
  | { kind: 'distance'; meters: number | null }
  /** `count` is only known for a repeat by number; the other repeats end on a condition. */
  | { kind: 'repeat'; fromStep: number | null; count: number | null }
  | { kind: 'reps'; count: number | null }
  /** Ends when the athlete says so. */
  | { kind: 'open' }
  | { kind: 'other' }

export function stepDuration(step: WorkoutStep): StepDuration {
  const type = step.duration_type ?? TIME
  const value = step.duration_value ?? null
  // FIT scales: time in milliseconds, distance in centimetres.
  if (type === TIME || type === REPETITION_TIME) return { kind: 'time', seconds: value == null ? null : value / 1000 }
  if (type === DISTANCE) return { kind: 'distance', meters: value == null ? null : value / 100 }
  if (type === REPS) return { kind: 'reps', count: value }
  if (type === OPEN) return { kind: 'open' }
  if (REPEATS.has(type)) {
    const count = type === REPEAT_UNTIL_STEPS_COMPLETE ? (step.target_value ?? null) : null
    return { kind: 'repeat', fromStep: value, count }
  }
  return { kind: 'other' }
}

/** Metres or feet below a kilometre or a mile, two decimals above: 1250 m is 1.25 km. */
function formatStepDistance(meters: number, options: UnitFormatOptions): string {
  // A mile arrives rounded to whole centimetres in FIT. Only that value needs the unit threshold adjusted.
  const mile = distanceFromDisplayValue(1, 'imperial')
  const distance = options.units === 'imperial' && meters === Math.round(mile * 100) / 100 ? mile : meters
  return formatDistanceCompact(distance, options, 2)
}

/** Undefined for a duration without a value or one that is not put into words, such as a heart rate or calorie goal. */
export function formatStepDuration(
  duration: StepDuration,
  t: TFunction,
  options: UnitFormatOptions,
): string | undefined {
  switch (duration.kind) {
    case 'time':
      return duration.seconds == null ? undefined : fmtDuration(duration.seconds, 'short')
    case 'distance':
      return duration.meters == null ? undefined : formatStepDistance(duration.meters, options)
    case 'reps':
      return duration.count == null ? undefined : t('workoutDetail.reps', { count: duration.count })
    case 'open':
      return t('workoutDetail.openEnd')
    case 'repeat':
      return duration.count == null
        ? t('workoutDetail.repeat')
        : t('workoutDetail.repeatTimes', { count: duration.count })
    default:
      return undefined
  }
}
