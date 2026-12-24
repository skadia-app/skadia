import type { EChartsTheme } from '@/hooks/useECharts'
import { crosshairFormat } from '@/lib/chartCrosshair'
import { fmtDay } from '@/lib/format'
import { escapeHtml } from '@/lib/html'

const FONT_SIZE = 10

/** Category axis over calendar days (YYYY-MM-DD). Tooltip headings use its day format as well. */
export function dayAxis(theme: EChartsTheme, days: string[]) {
  return {
    type: 'category',
    data: days,
    axisLabel: { fontSize: FONT_SIZE, color: theme.textColor, formatter: (day: string) => fmtDay(day) },
    axisPointer: { label: { formatter: ({ value }: { value: unknown }) => fmtDay(String(value)) } },
    splitLine: { show: false },
    axisLine: { lineStyle: { color: theme.isDark ? '#404040' : '#d4d4d4' } },
  }
}

interface ValueAxisOptions {
  formatter?: (value: number) => string
  /** Format at the crosshair, when the labels of the axis are too coarse between two of them. */
  crosshair?: (value: number) => string
  /** Colour of the labels when they belong to one series. */
  color?: string
  /** Off for a second axis, so that only one set of lines crosses the chart. */
  grid?: boolean
}

export function valueAxis(theme: EChartsTheme, { formatter, crosshair, color, grid = true }: ValueAxisOptions = {}) {
  return {
    type: 'value',
    nameTextStyle: { fontSize: FONT_SIZE, color: theme.textColor },
    axisLabel: { fontSize: FONT_SIZE, color: color ?? theme.textColor, formatter },
    ...(crosshair && { axisPointer: crosshairFormat(crosshair) }),
    splitLine: { show: grid, lineStyle: { color: theme.gridLineColor, type: 'dashed' } },
  }
}

/** Mean of the values of each day, in the order of the days. Days without a value are left out. */
export function dailyMeans<T>(entries: T[], day: (entry: T) => string, value: (entry: T) => number | null | undefined) {
  const byDay = new Map<string, number[]>()
  for (const entry of entries) {
    const v = value(entry)
    if (v == null) continue
    const values = byDay.get(day(entry))
    if (values) values.push(v)
    else byDay.set(day(entry), [v])
  }
  return new Map(
    [...byDay]
      .sort(([a], [b]) => a.localeCompare(b))
      .map(([key, values]) => [key, values.reduce((sum, v) => sum + v, 0) / values.length]),
  )
}

const TOOLTIP = {
  confine: true,
  backgroundColor: 'rgba(17,24,39,0.92)',
  borderColor: '#374151',
  textStyle: { color: '#f3f4f6', fontSize: 12 },
}

function tooltipHeading(html: string) {
  return `<div style="font-size:11px;color:#9ca3af;margin-bottom:4px">${html}</div>`
}

/** Tooltip of a single point. The body is HTML. */
export function pointTooltip<P>(day: (point: P) => string, body: (point: P) => string) {
  return {
    ...TOOLTIP,
    trigger: 'item',
    formatter: (param: unknown) => tooltipHeading(escapeHtml(fmtDay(day(param as P)))) + body(param as P),
  }
}

export interface TooltipItem {
  seriesName: string
  value: number | null
  axisValueLabel: string
  color: string
}

/** Tooltip over a dayAxis: its day, then the HTML of each series with a value there. */
export function dayTooltip(line: (item: TooltipItem & { value: number }) => string) {
  return {
    ...TOOLTIP,
    trigger: 'axis',
    axisPointer: { type: 'cross' },
    formatter: (params: unknown) => {
      const items = params as TooltipItem[]
      if (!Array.isArray(items) || items.length === 0) return ''
      const lines = items.map(item => (item.value == null ? '' : line({ ...item, value: item.value })))
      return tooltipHeading(escapeHtml(items[0].axisValueLabel)) + lines.join('')
    },
  }
}

/** Line of a dayTooltip that names its series. */
export function seriesLine(item: TooltipItem, value: string) {
  return `<div style="display:flex;align-items:center;gap:6px">
      <span style="display:inline-block;width:8px;height:8px;border-radius:50%;background:${item.color}"></span>
      <span style="color:#d1d5db">${escapeHtml(item.seriesName)}:</span>
      <strong style="color:#f9fafb">${escapeHtml(value)}</strong>
    </div>`
}

/** Line of a dayTooltip with a single series. */
export function valueLine(value: string, note: string) {
  return `<div><strong style="color:#f9fafb">${escapeHtml(value)}</strong> <span style="color:#9ca3af">${escapeHtml(note)}</span></div>`
}
