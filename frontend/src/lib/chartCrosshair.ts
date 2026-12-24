import type { EChartsCoreOption } from 'echarts/core'
import { activeLocale } from './format'
import { formatDisplayNumber } from './units'

type Format = (value: number) => string

interface ValueAxis {
  type?: string
  axisLabel?: { formatter?: unknown }
  axisPointer?: { label?: { formatter?: unknown } }
}

/** The axisPointer of a value axis whose crosshair shows numbers in this format. */
export function crosshairFormat(format: Format) {
  return { label: { formatter: ({ value }: { value: unknown }) => format(Number(value)) } }
}

function plainNumber(value: number): string {
  const digits = Math.abs(value) < 100 ? 1 : 0
  return formatDisplayNumber(new Intl.NumberFormat(activeLocale(), { maximumFractionDigits: digits }), value)
}

function withFormat(axis: ValueAxis): ValueAxis {
  if (axis.type !== 'value' && axis.type !== 'log') return axis
  if (axis.axisPointer?.label?.formatter) return axis
  const ofAxis = axis.axisLabel?.formatter
  const { label } = crosshairFormat(typeof ofAxis === 'function' ? (ofAxis as Format) : plainNumber)
  return { ...axis, axisPointer: { ...axis.axisPointer, label: { ...axis.axisPointer?.label, ...label } } }
}

/**
 * Lets the crosshair of a chart write its numbers like the axis does. Without a format of its own the crosshair shows
 * the bare number of the data, with an English decimal separator and in the unit of the data.
 *
 * An axis whose labels are too coarse for the place between two of them names its own format with crosshairFormat.
 */
export function withCrosshairFormats(option: EChartsCoreOption): EChartsCoreOption {
  const tooltip = option.tooltip as { axisPointer?: { type?: string } } | undefined
  if (tooltip?.axisPointer?.type !== 'cross') return option

  const formatted = { ...option }
  for (const name of ['xAxis', 'yAxis']) {
    const axis = option[name] as ValueAxis | ValueAxis[] | undefined
    if (axis) formatted[name] = Array.isArray(axis) ? axis.map(withFormat) : withFormat(axis)
  }
  return formatted
}
