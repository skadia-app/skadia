import { useQuery } from '@tanstack/react-query'
import * as echarts from 'echarts/core'
import { ScatterChart } from 'echarts/charts'
import { GridComponent, TooltipComponent, DataZoomComponent, MarkLineComponent } from 'echarts/components'
import { CanvasRenderer } from 'echarts/renderers'
import { useTranslation } from 'react-i18next'
import { fetchActivityGlucose } from '@/api/analytics'
import { useHealthRange } from '@/components/analytics/filters/HealthRangeContext'
import HealthSection from '@/components/analytics/health/HealthSection'
import { dayAxis, pointTooltip, valueAxis } from '@/components/analytics/health/healthChart'
import { useECharts } from '@/hooks/useECharts'
import { escapeHtml } from '@/lib/html'
import { fmtNumber } from '@/lib/format'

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
        value: [p.calendar_date, Math.round(p.avg_glucose * 10) / 10] as [string, number],
        itemStyle: { color: glucoseColor(p.avg_glucose) },
      }))

      return {
        backgroundColor: 'transparent',
        grid: { left: 52, right: 20, top: 20, bottom: 48 },
        tooltip: pointTooltip<{ value: [string, number] }>(
          ({ value }) => value[0],
          ({ value: [, glucose] }) => {
            const zone = glucose >= 125 ? zoneHigh : glucose >= 100 ? zoneElevated : zoneNormal
            return `<div><strong style="color:#f9fafb">${fmtNumber(glucose, { maximumFractionDigits: 1 })} ${GLUCOSE_UNIT}</strong> <span style="color:${glucoseColor(glucose)};font-size:10px">${escapeHtml(zone)}</span></div>`
          },
        ),
        xAxis: dayAxis(theme, Array.from(new Set(points.map(p => p.value[0]))).sort()),
        yAxis: {
          ...valueAxis(theme),
          min: ({ min }: { min: number }) => Math.max(0, Math.floor(min * 0.9)),
          name: GLUCOSE_UNIT,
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
      <HealthSection
        title={t('analyticsHealthInsights.glucose.title')}
        isLoading={isLoading}
        isError={isError}
        isEmpty={false}
        texts={{
          loading: t('analyticsHealthInsights.glucose.loading'),
          loadFailed: t('analyticsHealthInsights.glucose.loadFailed'),
          noData: '',
        }}
        height="h-[280px]"
      >
        <div ref={containerRef} className="h-full w-full" />
      </HealthSection>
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
