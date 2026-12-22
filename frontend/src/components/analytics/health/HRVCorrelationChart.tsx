import { useMemo } from 'react'
import { useQuery } from '@tanstack/react-query'
import * as echarts from 'echarts/core'
import { ScatterChart } from 'echarts/charts'
import { GridComponent, TooltipComponent } from 'echarts/components'
import { CanvasRenderer } from 'echarts/renderers'
import { useTranslation } from 'react-i18next'
import { fetchHRVCorrelation } from '@/api/analytics'
import { escapeHtml } from '@/lib/html'
import { useAnalyticsFilters } from '@/lib/analyticsFilters'
import { useHealthRange } from '@/components/analytics/filters/HealthRangeContext'
import HealthSection from '@/components/analytics/health/HealthSection'
import { pointTooltip, valueAxis } from '@/components/analytics/health/healthChart'
import { useECharts } from '@/hooks/useECharts'
import FilterActiveBadge from '@/components/analytics/filters/FilterActiveBadge'
import { FALLBACK_LANGUAGE } from '@/i18n/languages'

echarts.use([ScatterChart, GridComponent, TooltipComponent, CanvasRenderer])

function interpretLabel(interpretation: string, t: ReturnType<typeof useTranslation>['t']): string {
  const labels: Record<string, string> = {
    'strong positive correlation': 'analyticsHealthInsights.hrvCorrelation.interpretations.strongPositive',
    'moderate positive correlation': 'analyticsHealthInsights.hrvCorrelation.interpretations.moderatePositive',
    'weak positive correlation': 'analyticsHealthInsights.hrvCorrelation.interpretations.weakPositive',
    'strong negative correlation': 'analyticsHealthInsights.hrvCorrelation.interpretations.strongNegative',
    'moderate negative correlation': 'analyticsHealthInsights.hrvCorrelation.interpretations.moderateNegative',
    'weak negative correlation': 'analyticsHealthInsights.hrvCorrelation.interpretations.weakNegative',
    'no meaningful correlation': 'analyticsHealthInsights.hrvCorrelation.interpretations.none',
  }
  const label = labels[interpretation]
  return label ? t(label) : interpretation
}

export default function HRVCorrelationChart() {
  const { t, i18n } = useTranslation()
  const { toQueryString } = useAnalyticsFilters()
  const { from, to } = useHealthRange()
  const locale = i18n.language || FALLBACK_LANGUAGE
  const formatNumber = useMemo(() => new Intl.NumberFormat(locale, { maximumFractionDigits: 0 }), [locale])
  const formatOneDecimal = useMemo(
    () => new Intl.NumberFormat(locale, { minimumFractionDigits: 1, maximumFractionDigits: 1 }),
    [locale],
  )
  const formatTwoDecimals = useMemo(
    () => new Intl.NumberFormat(locale, { minimumFractionDigits: 2, maximumFractionDigits: 2 }),
    [locale],
  )

  const queryParams = useMemo(() => {
    const base = toQueryString()
    const params = new URLSearchParams(base)
    params.set('from', from)
    params.set('to', to)
    return params.toString()
  }, [toQueryString, from, to])

  const { data, isLoading, isError } = useQuery({
    queryKey: ['analytics', 'hrv-correlation', queryParams],
    queryFn: () => fetchHRVCorrelation(queryParams),
    staleTime: 5 * 60 * 1000,
    retry: 1,
  })

  const containerRef = useECharts(
    theme => {
      if (!data || !data.points || data.points.length === 0) return { series: [] }

      const scatterData = data.points.map(p => [p.daily_tss, p.rmssd])

      return {
        backgroundColor: 'transparent',
        grid: { left: 60, right: 20, top: 20, bottom: 50 },
        tooltip: pointTooltip<{ value: [number, number]; dataIndex: number }>(
          ({ dataIndex }) => data.points[dataIndex].date,
          ({ value: [tss, hrv] }) =>
            `<div>TSS: <strong style="color:#f9fafb">${formatNumber.format(tss)}</strong></div>
          <div>${escapeHtml(t('healthCharts.hrvKinds.weeklyAverage'))}: <strong style="color:#f9fafb">${formatOneDecimal.format(hrv)} ms</strong></div>`,
        ),
        xAxis: {
          ...valueAxis(theme),
          name: t('analyticsHealthInsights.hrvCorrelation.xAxis'),
          nameLocation: 'center',
          nameGap: 30,
        },
        yAxis: {
          ...valueAxis(theme),
          name: `${t('healthCharts.hrvKinds.weeklyAverage')} (ms)`,
          nameLocation: 'center',
          nameGap: 42,
        },
        series: [
          {
            type: 'scatter',
            data: scatterData,
            symbolSize: 8,
            itemStyle: {
              color: '#6366f1',
              opacity: 0.7,
            },
            emphasis: {
              itemStyle: {
                opacity: 1,
                borderColor: '#6366f1',
                borderWidth: 2,
              },
            },
          },
        ],
      }
    },
    [data, formatNumber, formatOneDecimal, t],
  )

  const corrColor = data
    ? Math.abs(data.correlation) >= 0.4
      ? '#f59e0b'
      : Math.abs(data.correlation) >= 0.2
        ? '#6b7280'
        : '#9ca3af'
    : '#9ca3af'

  return (
    <HealthSection
      title={t('analyticsHealthInsights.hrvCorrelation.title')}
      subtitle={t('analyticsHealthInsights.hrvCorrelation.subtitle')}
      titleExtra={<FilterActiveBadge />}
      summary={
        data && (
          <div className="flex items-center gap-3 flex-wrap">
            <span
              className="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-full text-xs font-medium"
              style={{ backgroundColor: `${corrColor}20`, color: corrColor }}
            >
              {t('analyticsHealthInsights.hrvCorrelation.pearsonR', {
                value: formatTwoDecimals.format(data.correlation),
              })}
            </span>
            <span className="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-full text-xs font-medium bg-neutral-100 text-neutral-600 dark:bg-neutral-800 dark:text-neutral-300">
              {interpretLabel(data.interpretation, t)}
            </span>
            <span className="text-xs text-neutral-400">
              {t('analyticsHealthInsights.hrvCorrelation.dataPoints', { count: data.points.length })}
            </span>
          </div>
        )
      }
      isLoading={isLoading}
      isError={isError}
      isEmpty={!data?.points?.length}
      texts={{
        loading: t('analyticsHealthInsights.hrvCorrelation.loading'),
        loadFailed: t('analyticsHealthInsights.hrvCorrelation.loadFailed'),
        noData: t('analyticsHealthInsights.hrvCorrelation.noData'),
      }}
      height="h-[300px]"
    >
      <div ref={containerRef} className="h-full w-full" />
    </HealthSection>
  )
}
