import { useState, useMemo } from 'react'
import { useQuery } from '@tanstack/react-query'
import * as echarts from 'echarts/core'
import { ScatterChart } from 'echarts/charts'
import { GridComponent, TooltipComponent } from 'echarts/components'
import { CanvasRenderer } from 'echarts/renderers'
import { useTranslation } from 'react-i18next'
import { fetchHRVCorrelation } from '@/api/analytics'
import { escapeHtml } from '@/lib/html'
import { useAnalyticsFilters } from '@/lib/analyticsFilters'
import { toLocalISO } from '@/lib/dateUtils'
import { useECharts } from '@/hooks/useECharts'
import FilterActiveBadge from '@/components/analytics/filters/FilterActiveBadge'
import { FALLBACK_LANGUAGE } from '@/i18n/languages'

echarts.use([ScatterChart, GridComponent, TooltipComponent, CanvasRenderer])

type TimePreset = '30d' | '90d' | '1y' | 'all'

const presetLabelKeys: Record<TimePreset, string> = {
  '30d': 'analyticsHealthInsights.hrvCorrelation.presets.thirtyDays',
  '90d': 'analyticsHealthInsights.hrvCorrelation.presets.ninetyDays',
  '1y': 'analyticsHealthInsights.hrvCorrelation.presets.oneYear',
  all: 'analyticsHealthInsights.hrvCorrelation.presets.all',
}

function getDateRange(preset: TimePreset): { from: string; to: string } {
  const to = new Date()
  const from = new Date()
  switch (preset) {
    case '30d':
      from.setDate(from.getDate() - 30)
      break
    case '90d':
      from.setDate(from.getDate() - 90)
      break
    case '1y':
      from.setFullYear(from.getFullYear() - 1)
      break
    case 'all':
      return { from: '0001-01-01', to: toLocalISO(to) }
  }
  return {
    from: toLocalISO(from),
    to: toLocalISO(to),
  }
}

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
  const [preset, setPreset] = useState<TimePreset>('90d')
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

  const { from, to } = useMemo(() => getDateRange(preset), [preset])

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

  const containerRef = useECharts(() => {
    if (!data || !data.points || data.points.length === 0) return { series: [] }

    const scatterData = data.points.map(p => [p.daily_tss, p.rmssd])

    return {
      backgroundColor: 'transparent',
      grid: { left: 60, right: 20, top: 20, bottom: 50 },
      tooltip: {
        confine: true,
        trigger: 'item',
        backgroundColor: 'rgba(17,24,39,0.92)',
        borderColor: '#374151',
        textStyle: { color: '#f3f4f6', fontSize: 12 },
        formatter: (params: unknown) => {
          const p = params as { value: [number, number]; dataIndex: number }
          if (!p.value) return ''
          const date = data.points[p.dataIndex]?.date ?? ''
          return `<div style="font-size:11px;color:#9ca3af;margin-bottom:4px">${date}</div>
              <div>TSS: <strong style="color:#f9fafb">${formatNumber.format(p.value[0])}</strong></div>
              <div>${escapeHtml(t('healthCharts.hrvKinds.weeklyAverage'))}: <strong style="color:#f9fafb">${formatOneDecimal.format(p.value[1])} ms</strong></div>`
        },
      },
      xAxis: {
        type: 'value',
        name: t('analyticsHealthInsights.hrvCorrelation.xAxis'),
        nameLocation: 'center',
        nameGap: 30,
        nameTextStyle: { fontSize: 11, color: '#6b7280' },
        axisLabel: { fontSize: 10, color: '#6b7280' },
        splitLine: { lineStyle: { color: '#1f2937', type: 'dashed' } },
        axisLine: { lineStyle: { color: '#374151' } },
      },
      yAxis: {
        type: 'value',
        name: `${t('healthCharts.hrvKinds.weeklyAverage')} (ms)`,
        nameLocation: 'center',
        nameGap: 42,
        nameTextStyle: { fontSize: 11, color: '#6b7280' },
        axisLabel: { fontSize: 10, color: '#6b7280' },
        splitLine: { lineStyle: { color: '#1f2937', type: 'dashed' } },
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
  }, [data, formatNumber, formatOneDecimal, t])

  const corrColor = data
    ? Math.abs(data.correlation) >= 0.4
      ? '#f59e0b'
      : Math.abs(data.correlation) >= 0.2
        ? '#6b7280'
        : '#9ca3af'
    : '#9ca3af'

  return (
    <div className="space-y-3">
      <div className="flex items-center justify-between gap-3 flex-wrap">
        <div>
          <div className="flex items-center gap-2">
            <h2 className="text-base font-semibold text-neutral-900 dark:text-neutral-100">
              {t('analyticsHealthInsights.hrvCorrelation.title')}
            </h2>
            <FilterActiveBadge />
          </div>
          <p className="text-xs text-neutral-500 dark:text-neutral-400 mt-0.5">
            {t('analyticsHealthInsights.hrvCorrelation.subtitle')}
          </p>
        </div>
        <div className="flex rounded-lg overflow-hidden border border-neutral-200 dark:border-neutral-700 text-xs">
          {(Object.keys(presetLabelKeys) as TimePreset[]).map(p => (
            <button
              key={p}
              onClick={() => setPreset(p)}
              className={
                p === preset
                  ? 'px-3 py-1.5 bg-neutral-900 dark:bg-neutral-100 text-white dark:text-neutral-900 font-medium cursor-pointer'
                  : 'px-3 py-1.5 hover:bg-neutral-100 dark:hover:bg-neutral-800 text-neutral-600 dark:text-neutral-300 cursor-pointer transition-colors'
              }
            >
              {t(presetLabelKeys[p])}
            </button>
          ))}
        </div>
      </div>

      {/* Correlation info badges */}
      {data && data.points.length > 0 && (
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
      )}

      <div className="rounded-xl border border-neutral-200 dark:border-neutral-800 overflow-hidden bg-white dark:bg-neutral-900">
        {isLoading ? (
          <div className="flex items-center justify-center h-[300px] text-sm text-neutral-400">
            {t('analyticsHealthInsights.hrvCorrelation.loading')}
          </div>
        ) : isError ? (
          <div className="flex items-center justify-center h-[300px] text-sm text-neutral-400">
            {t('analyticsHealthInsights.hrvCorrelation.loadFailed')}
          </div>
        ) : !data || !data.points || data.points.length === 0 ? (
          <div className="flex flex-col items-center justify-center h-[300px] gap-3 text-neutral-400">
            <svg className="w-8 h-8 opacity-40" fill="none" viewBox="0 0 24 24" stroke="currentColor">
              <path
                strokeLinecap="round"
                strokeLinejoin="round"
                strokeWidth={1.5}
                d="M7 12l3-3 3 3 4-4M8 21l4-4 4 4M3 4h18M4 4h16v12a1 1 0 01-1 1H5a1 1 0 01-1-1V4z"
              />
            </svg>
            <span className="text-sm">{t('analyticsHealthInsights.hrvCorrelation.noData')}</span>
            <span className="text-xs text-neutral-500">{t('analyticsHealthInsights.hrvCorrelation.noDataHint')}</span>
          </div>
        ) : (
          <div ref={containerRef} className="h-[300px] w-full" />
        )}
      </div>
    </div>
  )
}
