import { useTranslation } from 'react-i18next'
import { useECharts } from '@/hooks/useECharts'
import { escapeHtml } from '@/lib/html'
import { getChartAxis, buildSplitMarkLines } from './timeline'
import { setupChartInteractions, type TimelinePanelProps } from './chartInteractions'
import { buildTooltipPosLine, timelineOptions, itemTooltip, lineMarkers } from './chartOptions'
import { fmtNumber } from '@/lib/format'

interface ScatterChartPanelProps extends TimelinePanelProps {
  values: number[]
  label: string
  unit: string
  color: string
}

export function ScatterChartPanel(props: ScatterChartPanelProps) {
  const { data, values, label, unit, color, xMode, unitOptions, splitMarkers } = props
  const { t } = useTranslation()
  const containerRef = useECharts(
    () => {
      const { xData } = getChartAxis(data, xMode)

      // Average of non-NaN values for markLine
      const validValues = values.filter(v => !isNaN(v) && isFinite(v))
      const avg = validValues.length > 0 ? validValues.reduce((a, b) => a + b, 0) / validValues.length : null

      const mlData: Record<string, unknown>[] = []
      if (avg != null) {
        mlData.push({
          yAxis: avg,
          lineStyle: { color, type: 'dashed', width: 1.5, opacity: 0.7 },
          label: {
            show: true,
            position: 'insideEndTop',
            formatter: `Ø ${fmtNumber(avg, 2)} ${unit}`,
            fontSize: 11,
            color,
            backgroundColor: 'rgba(255,255,255,0.88)',
            padding: [2, 5],
            borderRadius: 3,
          },
        })
      }
      mlData.push(...buildSplitMarkLines(splitMarkers, xMode))

      return {
        ...timelineOptions(props, t, { imageName: label, title: `${label} (${unit})`, right: 52 }),
        tooltip: itemTooltip((params: unknown) => {
          // Scatter uses trigger:'item' — params.data carries the raw [x,y] pair.
          const p = params as { data?: unknown }
          if (!Array.isArray(p.data) || typeof p.data[0] !== 'number') return ''
          const xVal = p.data[0] as number
          const val = p.data[1] as number
          const posLine = buildTooltipPosLine(xVal, xMode, data, unitOptions)
          return `<div style="line-height:1.75;min-width:120px"><div style="color:#888;font-size:11px;margin-bottom:1px">${posLine}</div><div style="font-size:13px;color:${color}"><strong>${!isNaN(val) ? fmtNumber(val, 2) : '—'}\u202f${escapeHtml(unit)}</strong></div></div>`
        }),

        yAxis: {
          type: 'value',
          min: 0,
          name: unit,
          nameTextStyle: { fontSize: 10, color: '#666' },
          axisLabel: { fontSize: 11, color: '#666', margin: 8 },
          splitLine: { lineStyle: { color: '#eee', type: 'dashed' } },
          axisLine: { show: false },
          axisTick: { show: false },
        },

        series: [
          {
            type: 'scatter',
            // We deliberately avoid `large:true` — it switches ECharts into a simplified
            // renderer that disables per-point hover/tooltip, and hover is the whole
            // point of this chart. Instead we use `progressive` chunked rendering,
            // which keeps every point interactive but draws them in ~2k-point batches
            // to avoid blocking the main thread on dense sporadic series (e.g. stroke
            // distance on long swims or stride length on ultras).
            data: xData.map((x, i) => [x, values[i]]),
            symbolSize: 3,
            progressive: 2000,
            progressiveThreshold: 5000,
            itemStyle: { color, opacity: 0.7 },
            ...lineMarkers(mlData),
          },
        ],
      }
    },
    [data, values, xMode, splitMarkers, color, label, unit, unitOptions, t],
    chart => setupChartInteractions(chart, props),
  )

  return (
    <div className="rounded-xl border border-neutral-200 dark:border-neutral-800 overflow-hidden">
      <div className="flex items-center gap-2 px-3 py-1.5 border-b border-neutral-100 dark:border-neutral-800/60">
        <span className="inline-block w-2.5 h-2.5 rounded-full flex-shrink-0" style={{ backgroundColor: color }} />
        <span className="text-xs font-medium text-neutral-600 dark:text-neutral-400">
          {label} <span className="font-normal text-neutral-400 dark:text-neutral-600">({unit})</span>
        </span>
      </div>
      <div ref={containerRef} className="h-[180px] w-full" />
    </div>
  )
}
