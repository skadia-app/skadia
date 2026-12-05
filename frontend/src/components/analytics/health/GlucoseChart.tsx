import { useQuery } from '@tanstack/react-query'
import * as echarts from 'echarts/core'
import { ScatterChart } from 'echarts/charts'
import { GridComponent, TooltipComponent, DataZoomComponent, MarkLineComponent } from 'echarts/components'
import { CanvasRenderer } from 'echarts/renderers'
import { useTranslation } from 'react-i18next'
import { fetchActivityGlucose } from '@/api/analytics'
import { useHealthRange } from '@/components/analytics/filters/HealthRangeContext'
import { useECharts } from '@/hooks/useECharts'

echarts.use([ScatterChart, GridComponent, TooltipComponent, DataZoomComponent, MarkLineComponent, CanvasRenderer])

// ── Labels ────────────────────────────────────────────────────────────────────

const GLUCOSE_UNIT = 'mg/dL'

// ── Helpers ───────────────────────────────────────────────────────────────────

function glucoseColor(val: number): string {
  if (val >= 125) return '#ef4444'
  if (val >= 100) return '#f59e0b'
  return '#22c55e'
}

// ── Component ─────────────────────────────────────────────────────────────────

export default function GlucoseChart() {
  const { t } = useTranslation()
  const { from, to } = useHealthRange()
  const zoneNormal = t('analyticsHealthInsights.glucose.zones.normal')
  const zoneElevated = t('analyticsHealthInsights.glucose.zones.elevated')
  const zoneHigh = t('analyticsHealthInsights.glucose.zones.high')

  const { data, isLoading, isError } = useQuery({
    queryKey: ['analytics', 'activity-glucose', from, to],
    queryFn: () => fetchActivityGlucose(from, to),
    staleTime: 5 * 60 * 1000,
    retry: 1,
  })

  const containerRef = useECharts(
    theme => {
      if (!data || data.length === 0) return { series: [] }

      const points = data.map(p => ({
        value: [p.started_at.split('T')[0], Math.round(p.avg_glucose * 10) / 10] as [string, number],
        itemStyle: { color: glucoseColor(p.avg_glucose) },
      }))

      return {
        backgroundColor: 'transparent',
        grid: { left: 52, right: 20, top: 20, bottom: 48 },
        tooltip: {
          confine: true,
          trigger: 'item',
          backgroundColor: 'rgba(17,24,39,0.92)',
          borderColor: '#374151',
          textStyle: { color: '#f3f4f6', fontSize: 12 },
          formatter: (param: unknown) => {
            const p = param as { value: [string, number] }
            const val = p.value[1]
            const date = p.value[0]
            let zone = zoneNormal
            let zoneColor = '#22c55e'
            if (val >= 125) {
              zone = zoneHigh
              zoneColor = '#ef4444'
            } else if (val >= 100) {
              zone = zoneElevated
              zoneColor = '#f59e0b'
            }
            return `<div style="font-size:11px;color:#9ca3af;margin-bottom:4px">${date}</div>
              <div><strong style="color:#f9fafb">${val} ${GLUCOSE_UNIT}</strong> <span style="color:${zoneColor};font-size:10px">${zone}</span></div>`
          },
        },
        xAxis: {
          type: 'category',
          data: Array.from(new Set(points.map(p => p.value[0]))).sort(),
          axisLabel: { fontSize: 10, color: theme.textColor },
          splitLine: { show: false },
          axisLine: { lineStyle: { color: '#374151' } },
        },
        yAxis: {
          type: 'value',
          min: (minVal: number) => Math.max(0, Math.floor(minVal * 0.9)),
          axisLabel: {
            fontSize: 10,
            color: theme.textColor,
            formatter: (v: number) => `${v}`,
          },
          splitLine: { lineStyle: { color: theme.gridLineColor, type: 'dashed' } },
          name: GLUCOSE_UNIT,
          nameTextStyle: { color: theme.textColor, fontSize: 10 },
        },
        dataZoom: [{ type: 'inside', xAxisIndex: 0, filterMode: 'none' }],
        series: [
          {
            type: 'scatter',
            data: points,
            symbolSize: 8,
            markLine: {
              silent: true,
              symbol: ['none', 'none'],
              data: [
                {
                  yAxis: 100,
                  lineStyle: { color: '#f59e0b', type: 'dashed', width: 1.5, opacity: 0.7 },
                  label: {
                    show: true,
                    position: 'insideEndTop',
                    formatter: `100 ${GLUCOSE_UNIT}`,
                    fontSize: 9,
                    color: '#f59e0b',
                  },
                },
                {
                  yAxis: 125,
                  lineStyle: { color: '#ef4444', type: 'dashed', width: 1.5, opacity: 0.7 },
                  label: {
                    show: true,
                    position: 'insideEndTop',
                    formatter: `125 ${GLUCOSE_UNIT}`,
                    fontSize: 9,
                    color: '#ef4444',
                  },
                },
              ],
            },
          },
        ],
      }
    },
    [data, zoneNormal, zoneElevated, zoneHigh],
  )

  // Do not render if there is no data at all (user has no glucose-enabled activities)
  if (!isLoading && !isError && data && data.length === 0) return null

  return (
    <div className="space-y-3">
      <div className="flex items-center justify-between gap-3 flex-wrap">
        <h2 className="text-base font-semibold text-neutral-900 dark:text-neutral-100">
          {t('analyticsHealthInsights.glucose.title')}
        </h2>
      </div>

      <div className="rounded-xl border border-neutral-200 dark:border-neutral-800 overflow-hidden bg-white dark:bg-neutral-900">
        {isLoading ? (
          <div className="flex items-center justify-center h-[280px] text-sm text-neutral-400">
            {t('analyticsHealthInsights.glucose.loading')}
          </div>
        ) : isError ? (
          <div className="flex items-center justify-center h-[280px] text-sm text-neutral-400">
            {t('analyticsHealthInsights.glucose.loadFailed')}
          </div>
        ) : (
          <div ref={containerRef} className="h-[280px] w-full" />
        )}
      </div>

      <div className="flex gap-4 text-xs text-neutral-500 dark:text-neutral-400">
        <span className="flex items-center gap-1">
          <span className="inline-block w-2.5 h-2.5 rounded-full bg-green-500" />
          {zoneNormal} (&lt;100)
        </span>
        <span className="flex items-center gap-1">
          <span className="inline-block w-2.5 h-2.5 rounded-full bg-amber-500" />
          {zoneElevated} (100–125)
        </span>
        <span className="flex items-center gap-1">
          <span className="inline-block w-2.5 h-2.5 rounded-full bg-red-500" />
          {zoneHigh} (&ge;125)
        </span>
      </div>
    </div>
  )
}
