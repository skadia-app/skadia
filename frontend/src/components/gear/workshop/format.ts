import type { MetricCertainty, WorkshopCounter, WorkshopMetric, WorkshopTotals } from '@/api/workshop'
import { formatUsageMetric } from '@/lib/gearUsageMetrics'
import type { UnitFormatters } from '@/lib/useUnitFormatters'
import { formatPercent } from '@/lib/units'
import { fmtNumber } from '@/lib/format'

export function formatWorkshopTotal(metric: WorkshopMetric, totals: WorkshopTotals, units: UnitFormatters) {
  return formatWorkshopReading(metric, totals[metric], units)
}

type Reading = Pick<WorkshopCounter, 'value' | 'minimum'> &
  Pick<MetricCertainty, 'certainty'> & {
    /** An estimate that leaves out usage nobody knows: the true value is probably higher. */
    bounded?: boolean
  }

/** The one display of a counted value: exact, "≈" for an estimate, "≥" for the proven minimum or "≥ ≈" for both. */
export function formatWorkshopReading(metric: WorkshopMetric, reading: Reading | undefined, units: UnitFormatters) {
  return markReading(reading, value => formatUsageMetric(metric, value, units))
}

/** Marks the text of a value with what is known about it. */
export function markReading(reading: Reading | undefined, text: (value?: number) => string) {
  if (reading?.certainty === 'minimum') return `≥ ${text(reading.minimum)}`
  if (reading?.certainty === 'estimate') return `${reading.bounded ? '≥ ' : ''}≈ ${text(reading.value)}`
  return text(reading?.value)
}

/** Sums readings. A single estimate makes the sum an estimate and a single minimum makes it a lower bound; both can apply. */
export function sumReadings(readings: readonly Reading[]): Reading | undefined {
  if (!readings.length) return undefined
  const certainty = (['estimate', 'minimum'] as const).find(kind => readings.some(r => r.certainty === kind))
  const bounded = readings.some(r => r.certainty === 'minimum' || r.bounded)
  return {
    // Beside an estimate, a minimum adds what it shows by itself: the proven part.
    value: readings.reduce((sum, r) => sum + (r.certainty === 'minimum' ? r.minimum : r.value), 0),
    minimum: readings.reduce((sum, r) => sum + r.minimum, 0),
    certainty: certainty ?? 'exact',
    ...(certainty === 'estimate' && bounded && { bounded }),
  }
}

/** Converts a ratio to percentage points for the shared locale-aware formatter. */
export function formatWorkshopRatio(ratio: number, units: UnitFormatters): string {
  return formatPercent(ratio * 100, units.options)
}

/** The volume of a fill such as sealant. */
export function formatVolume(ml: number, locale: string) {
  return fmtNumber(ml, { style: 'unit', unit: 'milliliter', maximumFractionDigits: 2 }, locale)
}
