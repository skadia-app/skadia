import { useMemo } from 'react'
import { useQuery } from '@tanstack/react-query'
import * as echarts from 'echarts/core'
import { BarChart, LineChart } from 'echarts/charts'
import { GridComponent, TooltipComponent, LegendComponent, DataZoomComponent } from 'echarts/components'
import { CanvasRenderer } from 'echarts/renderers'
import { useTranslation } from 'react-i18next'
import { fetchSleepAnalysis } from '@/api/analytics'
import { useHealthRange } from '@/components/analytics/filters/HealthRangeContext'
import HealthSection from '@/components/analytics/health/HealthSection'
import { dayAxis, dayTooltip, seriesLine, valueAxis } from '@/components/analytics/health/healthChart'
import { useECharts } from '@/hooks/useECharts'
import { FALLBACK_LANGUAGE } from '@/i18n/languages'
import { fmtDurationMin } from '@/lib/format'

echarts.use([BarChart, LineChart, GridComponent, TooltipComponent, LegendComponent, DataZoomComponent, CanvasRenderer])

function trendArrow(trend: string): { arrow: string; color: string } {
  switch (trend) {
    case 'improving':
      return { arrow: '↑', color: 'text-emerald-500' }
    case 'declining':
      return { arrow: '↓', color: 'text-rose-500' }
    default:
      return { arrow: '→', color: 'text-neutral-400' }
  }
}

export default function SleepAnalysisChart() {
  const { t, i18n } = useTranslation()
  const { from, to } = useHealthRange()
  const locale = i18n.language || FALLBACK_LANGUAGE
  const formatInteger = useMemo(() => new Intl.NumberFormat(locale, { maximumFractionDigits: 0 }), [locale])
  const deepSleepLabel = t('analyticsHealthInsights.sleep.series.deep')
  const remLabel = t('analyticsHealthInsights.sleep.series.rem')
  const otherLabel = t('analyticsHealthInsights.sleep.series.other')
  const scoreLabel = t('analyticsHealthInsights.common.score')

  const queryParams = useMemo(() => {
    const params = new URLSearchParams()
    params.set('from', from)
    params.set('to', to)
    return params.toString()
  }, [from, to])

  const { data, isLoading, isError } = useQuery({
    queryKey: ['analytics', 'sleep-analysis', queryParams],
    queryFn: () => fetchSleepAnalysis(queryParams),
    staleTime: 5 * 60 * 1000,
    retry: 1,
  })

  const containerRef = useECharts(
    theme => {
      if (!data) return { series: [] }

      const points = data.points ?? []
      if (points.length === 0) return { series: [] }

      const dates = points.map(p => p.date)

      const deepData = points.map(p => {
        if (p.duration_min == null || p.deep_sleep_pct == null) return null
        return Math.round((p.duration_min * p.deep_sleep_pct) / 100)
      })
      const remData = points.map(p => {
        if (p.duration_min == null || p.rem_sleep_pct == null) return null
        return Math.round((p.duration_min * p.rem_sleep_pct) / 100)
      })
      const otherData = points.map(p => {
        if (p.duration_min == null) return null
        const deep = p.deep_sleep_pct != null ? (p.duration_min * p.deep_sleep_pct) / 100 : 0
        const rem = p.rem_sleep_pct != null ? (p.duration_min * p.rem_sleep_pct) / 100 : 0
        const other = p.duration_min - deep - rem
        return Math.max(0, Math.round(other))
      })
      const scoreData = points.map(p => p.score_overall)

      return {
        backgroundColor: 'transparent',
        grid: { left: 52, right: 52, top: 44, bottom: 40 },
        legend: {
          data: [deepSleepLabel, remLabel, otherLabel, scoreLabel],
          top: 8,
          textStyle: { fontSize: 10, color: '#9ca3af' },
          itemHeight: 8,
          itemWidth: 12,
        },
        tooltip: dayTooltip(item =>
          seriesLine(
            item,
            item.seriesName === scoreLabel ? formatInteger.format(item.value) : fmtDurationMin(item.value, 'hours'),
          ),
        ),
        xAxis: dayAxis(theme, dates),
        yAxis: [
          {
            ...valueAxis(theme, {
              formatter: v => t('analyticsHealthInsights.sleep.axisHours', { value: formatInteger.format(v / 60) }),
              crosshair: v => fmtDurationMin(v, 'hours'),
            }),
            interval: 120,
            max: ({ max }: { max: number }) => Math.ceil(max / 120) * 120,
          },
          // Labelled in the colour of its line, the legend names it.
          { ...valueAxis(theme, { color: '#f97316', grid: false }), min: 0, max: 100 },
        ],
        series: [
          {
            name: deepSleepLabel,
            type: 'bar',
            stack: 'sleep',
            yAxisIndex: 0,
            data: deepData,
            itemStyle: { color: '#1e3a5f' },
            barMaxWidth: 20,
          },
          {
            name: remLabel,
            type: 'bar',
            stack: 'sleep',
            yAxisIndex: 0,
            data: remData,
            itemStyle: { color: '#3b82f6' },
            barMaxWidth: 20,
          },
          {
            name: otherLabel,
            type: 'bar',
            stack: 'sleep',
            yAxisIndex: 0,
            data: otherData,
            itemStyle: { color: '#93c5fd' },
            barMaxWidth: 20,
          },
          {
            name: scoreLabel,
            type: 'line',
            yAxisIndex: 1,
            data: scoreData,
            showSymbol: points.length < 20,
            symbolSize: 4,
            lineStyle: { width: 2, color: '#f97316' },
            itemStyle: { color: '#f97316' },
            z: 3,
          },
        ],
      }
    },
    [data, deepSleepLabel, remLabel, otherLabel, scoreLabel, formatInteger, t],
  )

  const trend = data ? trendArrow(data.trend) : null

  return (
    <HealthSection
      title={t('analyticsHealthInsights.sleep.title')}
      summary={
        data && (
          <div className="flex items-center gap-3 flex-wrap text-xs">
            <span className="inline-flex items-center gap-1 px-2.5 py-1 rounded-full bg-neutral-100 text-neutral-600 dark:bg-neutral-800 dark:text-neutral-300 font-medium">
              {t('analyticsHealthInsights.sleep.averageDuration', {
                value: fmtDurationMin(Math.round(data.avg_duration_min), 'hours'),
              })}
            </span>
            <span className="inline-flex items-center gap-1 px-2.5 py-1 rounded-full bg-accent-100 text-orange-700 dark:bg-orange-900/30 dark:text-orange-300 font-medium">
              {t('analyticsHealthInsights.sleep.averageScore', { value: formatInteger.format(data.avg_score) })}
            </span>
            {trend && (
              <span
                className={`inline-flex items-center gap-1 px-2.5 py-1 rounded-full bg-neutral-100 dark:bg-neutral-800 font-medium ${trend.color}`}
              >
                {t('analyticsHealthInsights.common.trendWithArrow', { arrow: trend.arrow })}
              </span>
            )}
          </div>
        )
      }
      isLoading={isLoading}
      isError={isError}
      isEmpty={!data?.points?.length}
      texts={{
        loading: t('analyticsHealthInsights.sleep.loading'),
        loadFailed: t('analyticsHealthInsights.sleep.loadFailed'),
        noData: t('analyticsHealthInsights.sleep.noData'),
      }}
      height="h-[260px]"
    >
      <div ref={containerRef} className="h-full w-full" />
    </HealthSection>
  )
}
