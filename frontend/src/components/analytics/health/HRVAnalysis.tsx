import { useCallback } from 'react'
import { useQuery } from '@tanstack/react-query'
import * as echarts from 'echarts/core'
import { LineChart, ScatterChart } from 'echarts/charts'
import {
  GridComponent,
  TooltipComponent,
  LegendComponent,
  MarkPointComponent,
  MarkLineComponent,
  DataZoomComponent,
} from 'echarts/components'
import { CanvasRenderer } from 'echarts/renderers'
import { useTranslation } from 'react-i18next'
import { fetchHRVAnalysis } from '@/api/analytics'
import { useChangepoints, changepointsToMarkLines } from '@/components/analytics/ChangepointMarkers'
import { useECharts } from '@/hooks/useECharts'
import HealthSection from '@/components/analytics/health/HealthSection'
import { dayAxis, dayTooltip, seriesLine, valueAxis } from '@/components/analytics/health/healthChart'
import { useHealthRange } from '@/components/analytics/filters/HealthRangeContext'
import { FALLBACK_LANGUAGE } from '@/i18n/languages'
import { fmtNumber } from '@/lib/format'

echarts.use([
  LineChart,
  ScatterChart,
  GridComponent,
  TooltipComponent,
  LegendComponent,
  MarkPointComponent,
  MarkLineComponent,
  DataZoomComponent,
  CanvasRenderer,
])

export default function HRVAnalysisChart() {
  const { t, i18n } = useTranslation()
  const { from, to } = useHealthRange()
  const changepoints = useChangepoints('hrv_rmssd', 180)
  const dayLabel = t('healthCharts.hrvDayValue')
  const weeklyLabel = t('healthCharts.hrvKinds.weeklyAverage')
  const baselineLabel = t('analyticsHealthInsights.hrvAnalysis.baselineBand')
  const locale = i18n.language || FALLBACK_LANGUAGE
  const formatOneDecimal = useCallback((value: number) => fmtNumber(value, 1, locale), [locale])

  const queryParams = new URLSearchParams({ from, to }).toString()

  const { data, isLoading, isError } = useQuery({
    queryKey: ['analytics', 'hrv', queryParams],
    queryFn: () => fetchHRVAnalysis(queryParams),
    staleTime: 5 * 60 * 1000,
    retry: 1,
  })

  const containerRef = useECharts(
    theme => {
      if (!data) return { series: [] }

      const points = data.points ?? []
      if (points.length === 0) return { series: [] }

      const dates = points.map(p => p.date)
      const rmssdValues = points.map(p => p.rmssd)
      const dayValues = points.map(p => p.day_rmssd)
      const mean = data.baseline_mean
      const std = data.baseline_std

      // The band is stacked: its lower edge, then its height. It describes the
      // weekly means, so it needs at least one.
      const hasWeekly = rmssdValues.some(v => v != null)
      const lowerEdge = hasWeekly ? dates.map(() => mean - std) : []
      const bandHeight = hasWeekly ? dates.map(() => 2 * std) : []

      const anomalyDates = new Set(data.anomalies ?? [])
      const markPointData = points
        .filter(p => anomalyDates.has(p.date) && p.rmssd != null)
        .map(p => ({
          name: t('analyticsHealthInsights.hrvAnalysis.anomaly'),
          coord: [p.date, p.rmssd],
          symbol: 'pin',
          symbolSize: 24,
          label: { show: false },
          itemStyle: { color: '#f97316' },
        }))

      return {
        backgroundColor: 'transparent',
        grid: { left: 52, right: 20, top: 44, bottom: 40 },
        legend: {
          data: hasWeekly ? [weeklyLabel, dayLabel, baselineLabel] : [dayLabel],
          top: 8,
          textStyle: { fontSize: 10, color: '#9ca3af' },
          itemHeight: 8,
          itemWidth: 14,
        },
        tooltip: dayTooltip(item =>
          item.seriesName === baselineLabel ? '' : seriesLine(item, `${formatOneDecimal(item.value)} ms`),
        ),
        xAxis: dayAxis(theme, dates),
        yAxis: {
          ...valueAxis(theme, {
            formatter: v => `${fmtNumber(v, {}, locale)} ms`,
            crosshair: v => `${formatOneDecimal(v)} ms`,
          }),
          scale: true,
        },
        dataZoom: [{ type: 'inside', xAxisIndex: 0, filterMode: 'none' }],
        // The legend takes several lines on a narrow screen.
        media: [{ query: { maxWidth: 480 }, option: { grid: { top: 72 } } }, { option: { grid: { top: 44 } } }],
        series: [
          {
            name: '_baseline-lower',
            type: 'line',
            data: lowerEdge,
            showSymbol: false,
            lineStyle: { opacity: 0 },
            stack: 'baseline-band',
            z: 0,
            tooltip: { show: false },
            legendHoverLink: false,
          },
          {
            name: baselineLabel,
            type: 'line',
            data: bandHeight,
            showSymbol: false,
            lineStyle: { opacity: 0 },
            itemStyle: { color: '#9ca3af' },
            areaStyle: { color: 'rgba(156,163,175,0.2)' },
            stack: 'baseline-band',
            z: 0,
          },
          {
            name: dayLabel,
            type: 'scatter',
            data: dayValues,
            symbolSize: 5,
            itemStyle: { color: '#a5b4fc', opacity: 0.7 },
            z: 1,
          },
          {
            name: weeklyLabel,
            type: 'scatter',
            data: rmssdValues,
            symbolSize: 5,
            itemStyle: { color: '#6366f1' },
            z: 3,
            markPoint: { data: markPointData, z: 5 },
            markLine:
              changepoints.length > 0
                ? {
                    silent: true,
                    data: changepointsToMarkLines(changepoints),
                  }
                : undefined,
          },
          {
            name: '_rmssd-line',
            type: 'line',
            data: rmssdValues,
            connectNulls: true,
            showSymbol: false,
            lineStyle: { width: 1.5, color: '#6366f1', opacity: 0.5 },
            itemStyle: { color: '#6366f1' },
            z: 2,
            tooltip: { show: false },
            legendHoverLink: false,
          },
          {
            name: '_baseline-mean',
            type: 'line',
            data: hasWeekly ? dates.map(() => mean) : [],
            showSymbol: false,
            lineStyle: { width: 1, color: '#9ca3af', type: 'dashed' },
            z: 1,
            tooltip: { show: false },
            legendHoverLink: false,
          },
        ],
      }
    },
    [data, changepoints, dayLabel, weeklyLabel, baselineLabel, formatOneDecimal, locale, t],
  )

  const anomalyCount = data?.anomalies?.length ?? 0

  return (
    <HealthSection
      title={t('analyticsHealthInsights.hrvAnalysis.title')}
      subtitle={t('analyticsHealthInsights.hrvAnalysis.subtitle')}
      summary={
        data?.points.some(p => p.rmssd != null) && (
          <div className="flex items-center gap-3 flex-wrap">
            <span className="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-full text-xs font-medium bg-indigo-100 text-indigo-700 dark:bg-indigo-900/30 dark:text-indigo-300">
              {t('analyticsHealthInsights.hrvAnalysis.sevenDayAverage', {
                value: formatOneDecimal(data.seven_day_avg),
              })}
            </span>
            <span className="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-full text-xs font-medium bg-neutral-100 text-neutral-600 dark:bg-neutral-800 dark:text-neutral-300">
              {t('analyticsHealthInsights.hrvAnalysis.baselineValue', { value: formatOneDecimal(data.baseline_mean) })}
            </span>
            {anomalyCount > 0 && (
              <span className="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-full text-xs font-medium bg-accent-100 text-orange-700 dark:bg-orange-900/30 dark:text-orange-300">
                {t('analyticsHealthInsights.hrvAnalysis.anomalyCount', { count: anomalyCount })}
              </span>
            )}
          </div>
        )
      }
      isLoading={isLoading}
      isError={isError}
      isEmpty={!data?.points?.length}
      texts={{
        loading: t('analyticsHealthInsights.hrvAnalysis.loading'),
        loadFailed: t('analyticsHealthInsights.hrvAnalysis.loadFailed'),
        noData: t('analyticsHealthInsights.hrvAnalysis.noData'),
      }}
      height="h-[280px]"
    >
      <div ref={containerRef} className="h-full w-full" />
    </HealthSection>
  )
}
