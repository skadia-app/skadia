import { usageMetrics } from '@/lib/generatedGearSchema'
import {
  distanceFromDisplayValue,
  distanceInputUnit,
  distanceToDisplayValue,
  elevationFromDisplayValue,
  elevationInputUnit,
  elevationToDisplayValue,
  formatDisplayNumber,
  formatDistance,
  formatElevation,
  type UnitFormatOptions,
  type UnitSystem,
} from '@/lib/units'

type Definition = (typeof usageMetrics)[number]
type Purpose = Definition['purposes'][number]
type MetricFor<P extends Purpose, D = Definition> = D extends { key: infer Key; purposes: readonly (infer Q)[] }
  ? P extends Q
    ? Key
    : never
  : never

export type UsageMetric = Definition['key']
/** Adds up over activities and can carry an opening balance. */
export type CounterMetric = MetricFor<'counter'>
export type IntervalMetric = MetricFor<'interval'>
export type RotationMetric = MetricFor<'rotation'>
/** What a total reports: the counters, and the days of use derived from the dates of the activities. */
export type ReadingMetric = MetricFor<'counter' | 'derived'>

/** The metrics of the purposes in the order every list shows them. */
function metricsFor<P extends Purpose>(...accepted: P[]): readonly MetricFor<P>[] {
  return usageMetrics
    .filter(({ purposes }) => purposes.some(purpose => (accepted as readonly Purpose[]).includes(purpose)))
    .map(({ key }) => key as MetricFor<P>)
}

export const counterMetrics = metricsFor('counter')
export const readingMetrics = metricsFor('counter', 'derived')
export const intervalMetrics = metricsFor('interval')
export const rotationMetrics = metricsFor('rotation')
/** Balances worth entering: elapsed time stays readable, but limits and rates run on moving time. */
export const balanceMetrics = counterMetrics.filter(metric => (intervalMetrics as readonly string[]).includes(metric))

/** Limits recorded on elapsed time count moving time, as in the API. */
export function limitMetric<M extends string>(metric: M | 'elapsed_time_s'): Exclude<M, 'elapsed_time_s'> {
  return (metric === 'elapsed_time_s' ? 'moving_time_s' : metric) as Exclude<M, 'elapsed_time_s'>
}

const kinds = new Map<string, Definition['kind']>(usageMetrics.map(({ key, kind }) => [key, kind]))

/** Translation keys. Maintenance limits count "uses" instead of activities. */
export const usageMetricLabels = {
  distance_m: 'workshop.care.metrics.distance_m',
  moving_time_s: 'workshop.care.metrics.moving_time_s',
  elapsed_time_s: 'workshop.care.metrics.elapsed_time_s',
  elevation_gain_m: 'workshop.care.metrics.elevation_gain_m',
  elevation_loss_m: 'workshop.care.metrics.elevation_loss_m',
  activity_count: 'gearPages.metrics.activities',
  use_days: 'workshop.care.metrics.use_days',
  elapsed_days: 'workshop.care.metrics.elapsed_days',
} satisfies Record<UsageMetric, string>

/** The columns in which equipment, parts and rotation members store their totals. */
const totalColumns = {
  distance_m: 'total_distance_m',
  moving_time_s: 'total_moving_time_s',
  elapsed_time_s: 'total_time_s',
  elevation_gain_m: 'total_elevation_gain_m',
  elevation_loss_m: 'total_elevation_loss_m',
  activity_count: 'total_activities',
} as const satisfies Record<CounterMetric, string>

type StoredTotals = Partial<Record<(typeof totalColumns)[CounterMetric], number | null>>

export function storedTotal(row: StoredTotals, metric: string): number {
  return (Object.hasOwn(totalColumns, metric) && row[totalColumns[metric as CounterMetric]]) || 0
}

export function isWholeMetric(metric: string): boolean {
  const kind = kinds.get(metric)
  return kind === 'count' || kind === 'days'
}

export interface MetricInput {
  /** Unit of the field in the account's units; a count has none. */
  unit?: string
  toDisplay: (value: number) => number
  fromDisplay: (value: number) => number
  /** Field text of a stored value, without digits that only come from the conversion. */
  text: (value: number) => string
  /** Stored value of the field. The text of a value that is already recorded stands for exactly that value. */
  value: (text: string, ...recorded: (number | undefined)[]) => number
}

const same = (value: number) => value

export function metricInput(metric: string, units: UnitSystem): MetricInput {
  let convert: Pick<MetricInput, 'unit' | 'toDisplay' | 'fromDisplay'>
  switch (kinds.get(metric)) {
    case 'distance':
      convert = {
        unit: distanceInputUnit(units),
        toDisplay: value => distanceToDisplayValue(value, units),
        fromDisplay: value => distanceFromDisplayValue(value, units),
      }
      break
    case 'elevation':
      convert = {
        unit: elevationInputUnit(units),
        toDisplay: value => elevationToDisplayValue(value, units),
        fromDisplay: value => elevationFromDisplayValue(value, units),
      }
      break
    case 'duration':
      convert = { unit: 'h', toDisplay: value => value / 3600, fromDisplay: value => value * 3600 }
      break
    default:
      convert = { toDisplay: same, fromDisplay: same }
  }
  const text = (value: number) => {
    const display = convert.toDisplay(value)
    // Three decimals are a metre or a few seconds; a smaller value keeps its leading digits.
    return String(Math.abs(display) < 0.1 ? Number(display.toPrecision(3)) : Number(display.toFixed(3)))
  }
  return {
    ...convert,
    text,
    value: (input, ...recorded) =>
      recorded.find(value => value !== undefined && input === text(value)) ?? convert.fromDisplay(Number(input)),
  }
}

/** A stored value as its field takes it, with all digits and no grouping, for a text that asks to enter it. */
export function formatMetricInput(metric: string, value: number, { units, locale }: UnitFormatOptions): string {
  const { text, unit } = metricInput(metric, units)
  const amount = formatDisplayNumber(
    new Intl.NumberFormat(locale, { maximumSignificantDigits: 15, useGrouping: false }),
    Number(text(value)),
  )
  return unit ? `${amount}\u00a0${unit}` : amount
}

type TimeUnit = 'second' | 'minute' | 'hour' | 'day'

function formatTime(value: number, unit: TimeUnit, locale: string, decimals = 0) {
  return formatDisplayNumber(
    new Intl.NumberFormat(locale, {
      style: 'unit',
      unit,
      unitDisplay: 'short',
      minimumFractionDigits: decimals,
      maximumFractionDigits: 1,
    }),
    value,
  )
}

const tenth = (value: number) => Math.round(value * 10) / 10

function formatUsageDuration(seconds: number, locale: string, fixedHours: boolean) {
  if (fixedHours) return formatTime(seconds / 3600, 'hour', locale, 1)
  // Round first, so a value that reaches the next unit is shown in that unit (59.96 s -> 1 min, not 60 sec).
  if (seconds && tenth(Math.abs(seconds)) < 60) return formatTime(tenth(seconds), 'second', locale)
  if (tenth(Math.abs(seconds) / 60) < 60) return formatTime(tenth(seconds / 60), 'minute', locale)
  return formatTime(tenth(seconds / 3600), 'hour', locale)
}

export function formatUsageMetric(
  metric: string,
  value: number | null | undefined,
  { options }: { options: UnitFormatOptions },
  /** Keeps durations in hours with one fixed decimal, so values in one column line up. */
  { fixedHours = false }: { fixedHours?: boolean } = {},
): string {
  if (value == null || !Number.isFinite(value)) return '—'
  switch (kinds.get(metric)) {
    case 'distance':
      return formatDistance(value, options)
    case 'elevation':
      return formatElevation(value, options)
    case 'duration':
      return formatUsageDuration(value, options.locale, fixedHours)
    case 'days':
      return formatTime(Math.round(value), 'day', options.locale)
    default:
      return formatDisplayNumber(new Intl.NumberFormat(options.locale), value)
  }
}
