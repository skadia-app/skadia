import { useTranslation } from 'react-i18next'
import { useECharts } from '@/hooks/useECharts'
import { escapeHtml } from '@/lib/html'
import { finiteMinMax, calcAltitudeYRange } from './chartData'
import { type SunMarkLine, getChartAxis, buildSplitMarkLines } from './timeline'
import { setupChartInteractions, type TimelinePanelProps } from './chartInteractions'
import { buildTooltipPosLine, timelineOptions, indexedTooltip } from './chartOptions'
import { fmtNumber } from '@/lib/format'

// ── SVG symbols for sunrise/sunset mark points ──────────────────────────────

const SUNRISE_SVG =
  "image://data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg' viewBox='0 0 32 32' width='32' height='32'%3E%3Cline x1='16' y1='4' x2='16' y2='9' stroke='%23f59e0b' stroke-width='2' stroke-linecap='round'/%3E%3Cline x1='6' y1='12' x2='9.5' y2='14' stroke='%23f59e0b' stroke-width='2' stroke-linecap='round'/%3E%3Cline x1='26' y1='12' x2='22.5' y2='14' stroke='%23f59e0b' stroke-width='2' stroke-linecap='round'/%3E%3Cpath d='M8 22 A8 8 0 0 1 24 22' fill='%23f59e0b'/%3E%3Cline x1='4' y1='22' x2='28' y2='22' stroke='%23f59e0b' stroke-width='2' stroke-linecap='round'/%3E%3C/svg%3E"

const SUNSET_SVG =
  "image://data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg' viewBox='0 0 32 32' width='32' height='32'%3E%3Cline x1='16' y1='28' x2='16' y2='23' stroke='%23e67e22' stroke-width='2' stroke-linecap='round'/%3E%3Cline x1='6' y1='20' x2='9.5' y2='18' stroke='%23e67e22' stroke-width='2' stroke-linecap='round'/%3E%3Cline x1='26' y1='20' x2='22.5' y2='18' stroke='%23e67e22' stroke-width='2' stroke-linecap='round'/%3E%3Cpath d='M8 10 A8 8 0 0 0 24 10' fill='%23e67e22'/%3E%3Cline x1='4' y1='10' x2='28' y2='10' stroke='%23e67e22' stroke-width='2' stroke-linecap='round'/%3E%3C/svg%3E"

export interface LineOptions {
  values: number[]
  decimals?: number
  label: string
  unit: string
  color: string
  area?: boolean
  markLines?: 'none' | 'max' | 'minmax'
  altitudeSmartY?: boolean
  /** Elevation chart: use grade_pct data for grade-based area colorization */
  showGradeColor?: boolean
  sunMarkLines?: SunMarkLine[]
  /** Depth increases downwards. */
  invertY?: boolean
  /** Fix Y axis to a specific [min, max] range (e.g. [0, 100] for battery %). */
  yAxisFixed?: [number, number]
  /** Additional overlay series to render on the same chart. */
  extraSeries?: Array<{
    values: number[]
    name: string
    color: string
    lineStyle?: { color?: string; width?: number }
    areaStyle?: { color?: string }
    symbol?: string
    z?: number
    /** Connect NaN gaps so the filled area stays contiguous (useful for sparse deco-stop data). */
    connectNulls?: boolean
    /** Disable mouse events on this series (prevents blocking brush/zoom). */
    silent?: boolean
  }>
}

export function ChartPanel(props: TimelinePanelProps & LineOptions) {
  const {
    data,
    decimals = 1,
    unit,
    label,
    color,
    area,
    markLines = 'none',
    altitudeSmartY,
    showGradeColor,
    xMode,
    unitOptions,
    sunMarkLines,
    splitMarkers,
    values,
    invertY,
    yAxisFixed,
    extraSeries,
  } = props
  const { t } = useTranslation()

  const containerRef = useECharts(
    () => {
      const { xData } = getChartAxis(data, xMode)

      // ── Y-axis smart scaling ─────────────────────────────────────────────────
      const yAxisExtra: Record<string, unknown> = {}
      if (altitudeSmartY) {
        const range = calcAltitudeYRange(values)
        if (range) {
          yAxisExtra.min = range.min
          yAxisExtra.max = range.max
        }
      }
      if (yAxisFixed) {
        yAxisExtra.min = yAxisFixed[0]
        yAxisExtra.max = yAxisFixed[1]
      }
      if (invertY) {
        yAxisExtra.inverse = true
      }

      // ── Mark lines ──────────────────────────────────────────────────────────
      const mlData: Record<string, unknown>[] = []
      if (markLines === 'max' || markLines === 'minmax') {
        mlData.push({ type: 'max', name: t('activityCharts.labels.max'), label: { position: 'insideMiddleBottom' } })
      }
      if (markLines === 'minmax') {
        mlData.push({ type: 'min', name: t('activityCharts.labels.min'), label: { position: 'insideMiddleTop' } })
      }

      if (sunMarkLines && sunMarkLines.length > 0) {
        for (const sm of sunMarkLines) {
          mlData.push({
            xAxis: sm.xAxis,
            name: sm.label,
            label: { show: false },
            lineStyle: { type: 'dashed', color: sm.color, width: 1.5 },
          })
        }
      }

      mlData.push(...buildSplitMarkLines(splitMarkers, xMode))

      // ── Tooltip builder ─────────────────────────────────────────────────────

      const buildTooltip = (idx: number): string => {
        const v = values[idx]
        if (v == null || isNaN(v)) return ''
        const xVal = xData[idx]
        const posLine = buildTooltipPosLine(xVal, xMode, data, unitOptions)

        const valStr = `${fmtNumber(v, decimals)}\u2009${unit}`

        let html = `<div style="line-height:1.75;min-width:130px">`
        html += `<div style="color:#888;font-size:11px;margin-bottom:1px">${posLine}</div>`
        html += `<div style="font-size:13px;color:${color}"><strong>${valStr}</strong></div>`

        if (extraSeries) {
          for (const es of extraSeries) {
            const ev = es.values[idx]
            if (!isNaN(ev)) {
              html += `<div style="font-size:13px;color:${es.color}"><strong>${fmtNumber(ev, decimals)}\u2009${escapeHtml(unit)}</strong> ${escapeHtml(es.name)}</div>`
            }
          }
        }

        if (showGradeColor) {
          const gradeVal = data.grade[idx]
          if (gradeVal != null && !isNaN(gradeVal)) {
            const sign = gradeVal >= 0 ? '+' : ''
            const gc = Math.abs(gradeVal) > 10 ? '#dc2626' : Math.abs(gradeVal) > 4 ? '#ea580c' : '#16a34a'
            html += `<div style="color:${gc};font-size:12px;margin-top:1px">${t('activityCharts.labels.grade')}\u2009${sign}${fmtNumber(gradeVal, 1)}\u202f%</div>`
          }
        }
        return html + '</div>'
      }

      const yMaxForMarkPoints = (yAxisExtra.max as number | undefined) ?? Math.ceil(finiteMinMax(values)?.max ?? 0)
      const line = {
        type: 'line',
        data: xData.map((x, i) => [x, values[i]]),
        showSymbol: false,
        lineStyle: { width: 1.5, color },
        itemStyle: { color },
        areaStyle: !showGradeColor && area ? { color: `${color}20` } : undefined,
        connectNulls: false,
        ...(mlData.length > 0
          ? {
              markLine: {
                silent: true,
                symbol: ['none', 'none'],
                label: {
                  show: true,
                  backgroundColor: 'rgba(255,255,255,0.88)',
                  padding: [2, 5],
                  borderRadius: 3,
                  formatter: (p: { value: number; name: string }) =>
                    `${p.name}: ${fmtNumber(p.value, decimals)}\u2009${unit}`,
                  color: '#444',
                  fontSize: 11,
                },
                lineStyle: { type: 'dashed', color: '#ccc', width: 1 },
                data: mlData,
              },
            }
          : {}),
        ...(sunMarkLines && sunMarkLines.length > 0
          ? {
              markPoint: {
                data: sunMarkLines.map(sm => ({
                  coord: [sm.xAxis, yMaxForMarkPoints],
                  symbol: sm.type === 'sunrise' ? SUNRISE_SVG : SUNSET_SVG,
                  symbolSize: 24,
                  symbolOffset: [0, -14],
                  label: { show: false },
                })),
                animation: false,
              },
            }
          : {}),
      }
      // Only the grade area is sampled. The full-resolution overlay carries the markers.
      const series = showGradeColor
        ? [
            {
              type: 'line',
              data: xData.map((x, i) => [x, values[i], data.grade[i]]),
              showSymbol: false,
              sampling: 'lttb',
              lineStyle: { width: 0, color: 'transparent' },
              itemStyle: { color },
              areaStyle: { color: `${color}20`, opacity: 1 },
              connectNulls: false,
            },

            line,
          ]
        : [
            { ...line, sampling: 'lttb' },
            ...(extraSeries ?? []).map(es => ({
              type: 'line' as const,
              name: es.name,
              data: xData.map((x, i) => [x, es.values[i]]),
              showSymbol: false,
              sampling: 'lttb',
              symbol: es.symbol ?? 'none',
              lineStyle: es.lineStyle
                ? { ...es.lineStyle, type: 'solid' as const }
                : { width: 1.5, color: es.color, type: 'solid' as const },
              itemStyle: { color: es.color },
              ...(es.areaStyle != null ? { areaStyle: es.areaStyle } : {}),
              connectNulls: es.connectNulls ?? false,
              z: es.z ?? 2,
              ...(es.silent != null ? { silent: es.silent } : {}),
            })),
          ]

      return {
        ...timelineOptions(props, t, { imageName: label, title: `${label} (${unit})`, sunMarkLines }),
        tooltip: indexedTooltip(buildTooltip),

        yAxis: {
          type: 'value',
          axisLabel: { fontSize: 11, color: '#666', margin: 8 },
          splitLine: { lineStyle: { color: '#eee', type: 'dashed' } },
          axisLine: { show: false },
          axisTick: { show: false },
          ...yAxisExtra,
        },

        series,

        ...(showGradeColor
          ? {
              visualMap: [
                {
                  show: false,
                  dimension: 2, // grade_pct
                  seriesIndex: 0, // the colored area series
                  pieces: [
                    { gt: -100, lte: -12, color: 'rgba(124,58,237,0.50)' }, // Very steep downhill → Purple
                    { gt: -12, lte: -5, color: 'rgba(59,130,246,0.40)' }, // Steep downhill → Blue
                    { gt: -5, lte: -2, color: 'rgba(96,165,250,0.30)' }, // Moderate downhill → Light blue
                    { gt: -2, lte: 2, color: 'rgba(34,197,94,0.25)' }, // Flat → Green
                    { gt: 2, lte: 5, color: 'rgba(251,191,36,0.35)' }, // Moderate uphill → Yellow
                    { gt: 5, lte: 12, color: 'rgba(249,115,22,0.45)' }, // Steep uphill → Orange
                    { gt: 12, lte: 20, color: 'rgba(220,38,38,0.55)' }, // Very steep → Red
                    { gt: 20, color: 'rgba(153,27,27,0.65)' }, // Extreme → Dark red
                  ],
                },
              ],
            }
          : {}),
      }
    },
    [
      data,
      decimals,
      xMode,
      splitMarkers,
      showGradeColor,
      values,
      invertY,
      yAxisFixed,
      extraSeries,
      sunMarkLines,
      t,
      label,
      unit,
      color,
      area,
      altitudeSmartY,
      markLines,
      unitOptions,
    ],
    chart => setupChartInteractions(chart, props),
  )

  return (
    <div className="rounded-xl border border-neutral-200 dark:border-neutral-800 overflow-hidden">
      <div className="flex items-center gap-3 px-3 py-1.5 border-b border-neutral-100 dark:border-neutral-800/60">
        <div className="flex items-center gap-2">
          <span className="inline-block w-2.5 h-2.5 rounded-full flex-shrink-0" style={{ backgroundColor: color }} />
          <span className="text-xs font-medium text-neutral-600 dark:text-neutral-400">
            {label} <span className="font-normal text-neutral-400 dark:text-neutral-600">({unit})</span>
          </span>
        </div>
        {extraSeries?.map(es => (
          <div key={es.name} className="flex items-center gap-2">
            <span
              className="inline-block w-2.5 h-2.5 rounded-full flex-shrink-0"
              style={{ backgroundColor: es.color }}
            />
            <span className="text-xs font-medium text-neutral-600 dark:text-neutral-400">{es.name}</span>
          </div>
        ))}
      </div>
      <div ref={containerRef} className="h-[180px] w-full" />
    </div>
  )
}
