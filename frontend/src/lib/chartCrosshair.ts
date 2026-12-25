import type { EChartsCoreOption } from 'echarts/core'
import { fmtDay, fmtNumber } from './format'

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

function hasNumbers(axis: ValueAxis): boolean {
  return axis.type === 'value' || axis.type === 'log'
}

function mapAxes(option: EChartsCoreOption, map: (axis: ValueAxis) => ValueAxis): EChartsCoreOption {
  const mapped = { ...option }
  for (const name of ['xAxis', 'yAxis']) {
    const axis = option[name] as ValueAxis | ValueAxis[] | undefined
    if (axis) mapped[name] = Array.isArray(axis) ? axis.map(map) : map(axis)
  }
  return mapped
}

function plainNumber(value: number): string {
  const digits = Math.abs(value) < 100 ? 1 : 0
  return fmtNumber(value, { maximumFractionDigits: digits })
}

function withCrosshairFormat(axis: ValueAxis): ValueAxis {
  if (!hasNumbers(axis) || axis.axisPointer?.label?.formatter) return axis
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

  return mapAxes(option, withCrosshairFormat)
}

/** The number at a tick, with all the decimals the step between the ticks needs. */
function tickNumber(value: number): string {
  return fmtNumber(value, { maximumSignificantDigits: 12 })
}

function withAxisFormat(axis: ValueAxis): ValueAxis {
  if (!hasNumbers(axis) || axis.axisLabel?.formatter) return axis
  return { ...axis, axisLabel: { ...axis.axisLabel, formatter: tickNumber } }
}

/**
 * Writes all numbers on the axes of a chart in the app language: at the ticks and at the crosshair. Without a format of
 * its own a value axis shows English decimal and grouping signs. The first option of a chart with value axes passes
 * through here. A later update of a chart that only sets other things, such as a scale or marks, needs no formats.
 */
export function withAxisFormats(option: EChartsCoreOption): EChartsCoreOption {
  return mapAxes(withCrosshairFormats(option), withAxisFormat)
}

/** Writes the calendar days (YYYY-MM-DD) of a category axis in the app language, also at the crosshair and in the heading of the tooltip. */
export function withDayFormat<T extends { axisLabel?: object }>(axis: T) {
  return {
    ...axis,
    axisLabel: { ...axis.axisLabel, formatter: (day: string) => fmtDay(day) },
    axisPointer: { label: { formatter: ({ value }: { value: unknown }) => fmtDay(String(value)) } },
  }
}

/** The labelFormatter of a zoom slider under an axis of withDayFormat. At the empty end of a slider there is no day. */
export function sliderDay(_index: number, day: string): string {
  return day && fmtDay(day)
}
