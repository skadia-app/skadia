import { useMemo } from 'react'
import { useQuery } from '@tanstack/react-query'
import * as echarts from 'echarts/core'
import { LineChart } from 'echarts/charts'
import { GridComponent, TooltipComponent } from 'echarts/components'
import { CanvasRenderer } from 'echarts/renderers'
import { useTranslation } from 'react-i18next'
import { fetchHealthBloodPressure, fetchHealthMetrics } from '@/api/analytics'
import type { HealthMetric } from '@/api/analytics'
import { useECharts } from '@/hooks/useECharts'
import { toLocalISO } from '@/lib/dateUtils'
import { fmtDay, fmtDurationMin } from '@/lib/format'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { weightInputUnit, weightToDisplayValue, type UnitFormatOptions } from '@/lib/units'

echarts.use([LineChart, GridComponent, TooltipComponent, CanvasRenderer])

interface MiniChartProps {
  points: { date: string; value: number }[]
  color: string
}

function MiniChart({ points, color }: MiniChartProps) {
  const containerRef = useECharts(
    () => ({
      backgroundColor: 'transparent',
      grid: { left: 0, right: 0, top: 2, bottom: 2 },
      xAxis: { type: 'category', show: false, boundaryGap: false, data: points.map(p => p.date) },
      yAxis: { type: 'value', show: false, scale: true },
      tooltip: { show: false },
      series: [
        {
          type: 'line',
          data: points.map(p => p.value),
          showSymbol: false,
          lineStyle: { width: 1.5, color },
          itemStyle: { color },
          areaStyle: { color: `${color}22` },
          smooth: 0.3,
        },
      ],
    }),
    [points, color],
  )

  if (points.length === 0) return null

  return <div ref={containerRef} className="h-10 w-full" aria-hidden="true" />
}

const METRICS: Record<string, { label: string; color: string }> = {
  rhr: { label: 'analyticsHealthInsights.healthMetrics.metrics.rhr', color: '#ef4444' },
  hrv_day: { label: 'analyticsHealthInsights.healthMetrics.metrics.hrvDay', color: '#818cf8' },
  hrv_rmssd: { label: 'analyticsHealthInsights.healthMetrics.metrics.hrvRmssd', color: '#6366f1' },
  sleep_duration: { label: 'analyticsHealthInsights.healthMetrics.metrics.sleepDuration', color: '#3b82f6' },
  sleep_score: { label: 'analyticsHealthInsights.healthMetrics.metrics.sleepScore', color: '#3b82f6' },
  weight: { label: 'analyticsHealthInsights.healthMetrics.metrics.weight', color: '#10b981' },
  blood_pressure: { label: 'analyticsHealthInsights.healthMetrics.metrics.bloodPressure', color: '#ef4444' },
  steps: { label: 'analyticsHealthInsights.healthMetrics.metrics.steps', color: '#8b5cf6' },
  stress: { label: 'analyticsHealthInsights.healthMetrics.metrics.stress', color: '#f97316' },
  body_battery: { label: 'analyticsHealthInsights.healthMetrics.metrics.bodyBattery', color: '#22c55e' },
}

/** How far back a value still counts as the latest one, in days. */
const LATEST_WITHIN_DAYS = 365
const SPARKLINE_DAYS = 30

function daysAgo(days: number): string {
  const date = new Date()
  date.setDate(date.getDate() - days)
  return toLocalISO(date)
}

/** The latest value and its unit. Counts and scores have none. */
function formatMetric(metric: HealthMetric, unitOptions: UnitFormatOptions): [value: string, unit: string] {
  const { current, unit } = metric
  const whole = new Intl.NumberFormat(unitOptions.locale, { maximumFractionDigits: 0 })
  switch (unit) {
    case 'kg': {
      const oneDecimal = new Intl.NumberFormat(unitOptions.locale, {
        minimumFractionDigits: 1,
        maximumFractionDigits: 1,
      })
      return [oneDecimal.format(weightToDisplayValue(current, unitOptions.units)), weightInputUnit(unitOptions.units)]
    }
    case 'min':
      return [fmtDurationMin(Math.round(current), 'hours'), '']
    case 'bpm':
    case 'ms':
      return [whole.format(current), unit]
    default:
      return [whole.format(current), '']
  }
}

interface MetricCardProps {
  name: string
  value: string
  unit: string
  points: HealthMetric['points']
  /** Mean of the last seven values compared with the up to seven before, in percent. */
  trend?: number
}

function MetricCard({ name, value, unit, points, trend = 0 }: MetricCardProps) {
  const { t, i18n } = useTranslation()
  const { label, color } = METRICS[name] ?? { label: null, color: '#6366f1' }
  const recent = useMemo(() => {
    const from = daysAgo(SPARKLINE_DAYS)
    return points.filter(p => p.date >= from)
  }, [points])
  const day = points[points.length - 1].date
  const change = new Intl.NumberFormat(i18n.language, {
    style: 'percent',
    maximumFractionDigits: 0,
    signDisplay: 'exceptZero',
  }).format(trend / 100)
  const trendText = t('analyticsHealthInsights.healthMetrics.trend', { value: change })

  return (
    <div className="flex flex-col rounded-xl border border-neutral-200 bg-white p-3 dark:border-neutral-800 dark:bg-neutral-900">
      <div className="mb-1 flex flex-wrap items-baseline justify-between gap-x-2 text-xs">
        <span className="font-medium text-neutral-600 dark:text-neutral-300">{label ? t(label) : name}</span>
        <time dateTime={day} className="text-neutral-500 dark:text-neutral-400">
          {fmtDay(day, i18n.language)}
        </time>
      </div>
      <div className="flex items-baseline gap-1">
        <span className="text-xl font-bold tabular-nums text-neutral-900 dark:text-neutral-100">{value}</span>
        {unit && <span className="text-xs text-neutral-500 dark:text-neutral-400">{unit}</span>}
        {/* Whether up is good depends on the metric, so the arrow has no colour. */}
        {Math.abs(trend) >= 1 && (
          <span
            role="img"
            className="ml-auto text-xs font-bold text-neutral-500 dark:text-neutral-400"
            title={trendText}
            aria-label={trendText}
          >
            {trend > 0 ? '↑' : '↓'}
          </span>
        )}
      </div>
      {recent.length > 1 && (
        <div className="mt-auto pt-2">
          <MiniChart points={recent} color={color} />
        </div>
      )}
    </div>
  )
}

/** The latest value of each metric with its day, whatever range the charts show. */
export default function HealthMetricsGrid() {
  const { t } = useTranslation()
  const { options: unitOptions } = useUnitFormatters()
  const from = daysAgo(LATEST_WITHIN_DAYS)

  // Without an end both requests include the current day of the account, which
  // can be ahead of the browser's.
  const queryParams = new URLSearchParams({ from }).toString()
  const metricsQuery = useQuery({
    queryKey: ['analytics', 'health-metrics', queryParams],
    queryFn: () => fetchHealthMetrics(queryParams),
    staleTime: 5 * 60 * 1000,
    retry: 1,
  })
  const pressureQuery = useQuery({
    queryKey: ['health', 'blood-pressure', from],
    queryFn: () => fetchHealthBloodPressure(from),
    staleTime: 5 * 60 * 1000,
    retry: 1,
  })

  const { data } = metricsQuery
  const { data: pressure } = pressureQuery
  const isLoading = metricsQuery.isLoading || pressureQuery.isLoading
  const isError = metricsQuery.isError || pressureQuery.isError

  const cards = useMemo(() => {
    const result: MetricCardProps[] = (data ?? []).map(metric => {
      const [value, unit] = formatMetric(metric, unitOptions)
      return { name: metric.name, value, unit, points: metric.points, trend: metric.trend }
    })
    const readings = (pressure ?? []).filter(p => p.systolic != null && p.diastolic != null)
    const latest = readings.at(-1)
    if (latest) {
      result.push({
        name: 'blood_pressure',
        value: `${latest.systolic}/${latest.diastolic}`,
        unit: 'mmHg',
        points: readings.map(p => ({ date: p.calendar_date, value: p.systolic! })),
      })
    }
    return result
  }, [data, pressure, unitOptions])

  const grid = 'grid grid-cols-2 gap-3 sm:grid-cols-3 lg:grid-cols-5'

  return (
    <section className="space-y-3">
      <div>
        <h2 className="text-base font-semibold text-neutral-900 dark:text-neutral-100">
          {t('analyticsHealthInsights.healthMetrics.title')}
        </h2>
        <p className="mt-0.5 text-xs text-neutral-500 dark:text-neutral-400">
          {t('analyticsHealthInsights.healthMetrics.subtitle')}
        </p>
      </div>
      {isLoading ? (
        <div className={grid} role="status" aria-label={t('analyticsHealthInsights.common.loading')}>
          {Array.from({ length: 5 }, (_, i) => (
            <div
              key={i}
              className="h-[118px] animate-pulse rounded-xl border border-neutral-200 bg-neutral-100 dark:border-neutral-800 dark:bg-neutral-800"
            />
          ))}
        </div>
      ) : (
        <>
          {cards.length > 0 && (
            <div className={grid}>
              {cards.map(card => (
                <MetricCard key={card.name} {...card} />
              ))}
            </div>
          )}
          {isError && (
            <p className="text-sm text-neutral-500 dark:text-neutral-400" role="alert">
              {t('analyticsHealthInsights.healthMetrics.loadFailed')}
            </p>
          )}
          {!isError && cards.length === 0 && (
            <p className="text-sm text-neutral-500 dark:text-neutral-400">
              {t('analyticsHealthInsights.healthMetrics.noData')}
            </p>
          )}
        </>
      )}
    </section>
  )
}
