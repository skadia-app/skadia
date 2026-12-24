import type { MetricKey } from '@/hooks/useYearProgression'
import { crosshairFormat } from '@/lib/chartCrosshair'
import { activeLocale } from '@/lib/format'
import type { UnitFormatters } from '@/lib/useUnitFormatters'
import {
  distanceInputUnit,
  distanceToDisplayValue,
  elevationInputUnit,
  elevationToDisplayValue,
  formatDisplayNumber,
} from '@/lib/units'

export interface MetricDisplay {
  unit: string
  displayValue: (raw: number) => number
  /** The value with its unit. */
  formatLabel: (raw: number) => string
  /** The value without its unit. */
  formatValue: (raw: number) => string
}

/** How the charts of the training statistics show a metric in the units and language of the account. */
export function getMetricDisplay(metric: MetricKey, formatters: UnitFormatters): MetricDisplay {
  const { units, locale } = formatters.options

  function display(
    unit: string,
    decimals: number,
    displayValue: (raw: number) => number,
    formatLabel?: MetricDisplay['formatLabel'],
  ) {
    const format = new Intl.NumberFormat(locale, { minimumFractionDigits: decimals, maximumFractionDigits: decimals })
    const formatValue = (raw: number) => formatDisplayNumber(format, displayValue(raw))
    return { unit, displayValue, formatValue, formatLabel: formatLabel ?? (raw => `${formatValue(raw)} ${unit}`) }
  }

  switch (metric) {
    case 'distance_m':
      return display(distanceInputUnit(units), 1, raw => distanceToDisplayValue(raw, units), formatters.formatDistance)
    case 'elevation_gain_m':
    case 'elevation_loss_m':
      return display(
        elevationInputUnit(units),
        0,
        raw => elevationToDisplayValue(raw, units),
        formatters.formatElevation,
      )
    case 'moving_time_s':
      return display('h', 1, raw => raw / 3600)
    case 'tss':
      return display('TSS', 0, raw => raw)
    case 'total_calories':
      return display('kcal', 0, raw => raw)
  }
}

/** The value axis of these charts, with short numbers without their unit. */
export function metricAxis({ displayValue, formatLabel }: MetricDisplay) {
  // The ticks are at round numbers of the data, so they can be at parts of an hour or a mile.
  const short = new Intl.NumberFormat(activeLocale(), { maximumFractionDigits: 1 })
  return {
    type: 'value',
    axisLabel: {
      fontSize: 10,
      color: '#6b7280',
      formatter: (raw: number) => {
        const value = displayValue(raw)
        return value >= 1000 ? `${(value / 1000).toFixed(0)}k` : formatDisplayNumber(short, value)
      },
    },
    axisPointer: crosshairFormat(formatLabel),
    splitLine: { lineStyle: { color: '#1f2937', type: 'dashed' } },
  }
}
