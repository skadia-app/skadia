import { useState, useRef, useEffect, useMemo } from 'react'
import { useTranslation } from 'react-i18next'
import * as echarts from 'echarts/core'
import type { EChartsCoreOption } from 'echarts/core'
import { LineChart, BarChart } from 'echarts/charts'
import {
  GridComponent,
  TooltipComponent,
  LegendComponent,
  DataZoomComponent,
  ToolboxComponent,
  BrushComponent,
} from 'echarts/components'
import { CanvasRenderer } from 'echarts/renderers'
import { Maximize2 } from 'lucide-react'
import { useAnalyticsFilters } from '@/lib/analyticsFilters'
import { useYearProgression, type MetricKey } from '@/hooks/useYearProgression'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import YearProgressionFullscreenModal from './YearProgressionFullscreenModal'
import { getMetricDisplay } from './trainingMetricDisplay'
import { yearProgressionOption } from './yearProgressionOption'
import { bindLineXBrushZoom } from './chartBrushZoom'
import { withAxisFormats } from '@/lib/chartCrosshair'

echarts.use([
  LineChart,
  BarChart,
  GridComponent,
  TooltipComponent,
  LegendComponent,
  DataZoomComponent,
  ToolboxComponent,
  BrushComponent,
  CanvasRenderer,
])

const METRIC_OPTIONS: { value: MetricKey; labelKey: string }[] = [
  { value: 'distance_m', labelKey: 'analyticsTrainingStats.metrics.distance' },
  { value: 'elevation_gain_m', labelKey: 'analyticsTrainingStats.metrics.elevationGain' },
  { value: 'elevation_loss_m', labelKey: 'analyticsTrainingStats.metrics.elevationLoss' },
  { value: 'moving_time_s', labelKey: 'analyticsTrainingStats.metrics.movingTime' },
  { value: 'tss', labelKey: 'analyticsTrainingStats.metrics.tss' },
  { value: 'total_calories', labelKey: 'analyticsTrainingStats.metrics.calories' },
]

const YEAR_COLORS = ['#3b82f6', '#10b981', '#f59e0b', '#ef4444', '#8b5cf6', '#ec4899', '#06b6d4', '#84cc16']

const MONTH_LABEL_KEYS = [
  'analyticsTrainingStats.months.short.jan',
  'analyticsTrainingStats.months.short.feb',
  'analyticsTrainingStats.months.short.mar',
  'analyticsTrainingStats.months.short.apr',
  'analyticsTrainingStats.months.short.may',
  'analyticsTrainingStats.months.short.jun',
  'analyticsTrainingStats.months.short.jul',
  'analyticsTrainingStats.months.short.aug',
  'analyticsTrainingStats.months.short.sep',
  'analyticsTrainingStats.months.short.oct',
  'analyticsTrainingStats.months.short.nov',
  'analyticsTrainingStats.months.short.dec',
]

// Group ID for synchronized cross-chart tooltips
const CONNECT_GROUP = 'year-progression'

export default function YearProgressionChart() {
  const { t } = useTranslation()
  const unitFormatters = useUnitFormatters()
  const { toQueryString } = useAnalyticsFilters()
  const [metric, setMetric] = useState<MetricKey>('distance_m')
  const [selectedYears, setSelectedYears] = useState<Set<number>>(new Set())
  const [chartType, setChartType] = useState<'line' | 'bar'>('line')
  const [fullscreenOpen, setFullscreenOpen] = useState(false)

  const monthlyRef = useRef<HTMLDivElement>(null)
  const cumulRef = useRef<HTMLDivElement>(null)
  const monthlyChart = useRef<echarts.ECharts | null>(null)
  const cumulChart = useRef<echarts.ECharts | null>(null)

  const queryParams = useMemo(() => {
    const base = toQueryString()
    const params = new URLSearchParams(base)
    params.set('metric', metric)
    return params.toString()
  }, [toQueryString, metric])

  const { data, isLoading, isError } = useYearProgression({ mode: 'progress', metric, queryParams })

  const yearListKey = useMemo(() => data?.years?.map(y => y.year).join(',') ?? '', [data?.years])

  // Initialize selected years when data arrives — default: last 3 years
  useEffect(() => {
    if (!data?.years?.length) return
    const yearNumbers = data.years.map(y => y.year)
    const last3 = yearNumbers.slice(-3)
    setSelectedYears(new Set(last3))
  }, [yearListKey])

  // Initialize charts when container divs become available (data-driven)
  useEffect(() => {
    if (!monthlyRef.current || !cumulRef.current) return
    if (monthlyChart.current) monthlyChart.current.dispose()
    if (cumulChart.current) cumulChart.current.dispose()

    const mc = echarts.init(monthlyRef.current, undefined, { renderer: 'canvas' })
    const cc = echarts.init(cumulRef.current, undefined, { renderer: 'canvas' })
    monthlyChart.current = mc
    cumulChart.current = cc

    echarts.connect(CONNECT_GROUP)
    mc.group = CONNECT_GROUP
    cc.group = CONNECT_GROUP

    const obs = new ResizeObserver(() => {
      mc.resize()
      cc.resize()
    })
    if (monthlyRef.current) obs.observe(monthlyRef.current)
    if (cumulRef.current) obs.observe(cumulRef.current)

    return () => {
      obs.disconnect()
      mc.dispose()
      cc.dispose()
      monthlyChart.current = null
      cumulChart.current = null
    }
  }, [data])

  const metricDisplay = useMemo(() => getMetricDisplay(metric, unitFormatters), [metric, unitFormatters])
  const monthLabels = useMemo(() => MONTH_LABEL_KEYS.map(key => t(key)), [t])

  // Update charts when data or selection changes
  useEffect(() => {
    if (!monthlyChart.current || !cumulChart.current || !data?.years?.length) return

    const selectedYearData = data.years.filter(y => selectedYears.has(y.year))

    const sharedConfig = {
      ...yearProgressionOption(t, {
        years: selectedYearData.map(y => y.year),
        steps: monthLabels,
        metric: metricDisplay,
      }),
      grid: { left: 52, right: 20, top: 36, bottom: 40 },
    }

    // Monthly chart
    const monthlySeries = selectedYearData.map((yearData, idx) => {
      // monthly is a 12-element array; replace 0 with null for missing months
      const monthValues = yearData.monthly.map(v => (v > 0 ? v : null))
      const color = YEAR_COLORS[idx % YEAR_COLORS.length]
      return chartType === 'line'
        ? {
            name: String(yearData.year),
            type: 'line' as const,
            data: monthValues,
            showSymbol: false,
            lineStyle: { width: 2, color },
            itemStyle: { color },
            connectNulls: false,
          }
        : {
            name: String(yearData.year),
            type: 'bar' as const,
            data: monthValues,
            itemStyle: { color },
          }
    })

    const monthlyOption: EChartsCoreOption = {
      ...sharedConfig,
      series: monthlySeries,
    }

    // Cumulative chart
    const cumulSeries = selectedYearData.map((yearData, idx) => {
      const cumValues = yearData.cumulative
      const color = YEAR_COLORS[idx % YEAR_COLORS.length]
      return {
        name: String(yearData.year),
        type: 'line' as const,
        data: cumValues,
        showSymbol: false,
        lineStyle: { width: 2, color },
        itemStyle: { color },
        connectNulls: false,
      }
    })

    const cumulOption: EChartsCoreOption = {
      ...sharedConfig,
      series: cumulSeries,
    }

    monthlyChart.current.setOption(withAxisFormats(monthlyOption), { notMerge: true })
    cumulChart.current.setOption(withAxisFormats(cumulOption), { notMerge: true })

    const brushOptions = { dataZoomIndexes: [0], maxValue: monthLabels.length - 1 }
    const cleanupMonthlyBrush = bindLineXBrushZoom(monthlyChart.current, brushOptions)
    const cleanupCumulBrush = bindLineXBrushZoom(cumulChart.current, brushOptions)

    return () => {
      cleanupMonthlyBrush()
      cleanupCumulBrush()
    }
  }, [data, selectedYears, chartType, metric, monthLabels, metricDisplay, t])

  const toggleYear = (year: number) => {
    setSelectedYears(prev => {
      const next = new Set(prev)
      if (next.has(year)) {
        if (next.size > 1) next.delete(year)
      } else {
        next.add(year)
      }
      return next
    })
  }

  const yearNumbers = data?.years?.map(y => y.year) ?? []
  const bestYear = data?.best_year
  const bestYearData = data?.years?.find(y => y.year === bestYear)
  const bestConverted = bestYearData ? metricDisplay.formatValue(bestYearData.total) : null

  const hasData = (data?.years?.length ?? 0) > 0

  return (
    <div className="space-y-3">
      {/* Controls */}
      <div className="flex items-center justify-between gap-3 flex-wrap">
        <div className="flex items-center gap-2">
          <h3 className="text-base font-semibold text-neutral-900 dark:text-neutral-100">
            {t('analyticsTrainingStats.yearProgression.title')}
          </h3>
          {bestYear && bestConverted && (
            <span className="text-xs text-neutral-500 dark:text-neutral-400">
              {t('analyticsTrainingStats.yearProgression.bestYear', {
                year: bestYear,
                value: bestConverted,
                unit: metricDisplay.unit,
              })}
            </span>
          )}
        </div>
        <div className="flex items-center gap-2 flex-wrap">
          <select
            value={metric}
            onChange={e => setMetric(e.target.value as MetricKey)}
            className="border border-neutral-200 dark:border-neutral-700 rounded px-2 py-1 text-xs
                       bg-white dark:bg-neutral-900 text-neutral-800 dark:text-neutral-200
                       focus:outline-none focus:ring-1 focus:ring-neutral-400"
          >
            {METRIC_OPTIONS.map(o => (
              <option key={o.value} value={o.value}>
                {t(o.labelKey)} ({getMetricDisplay(o.value, unitFormatters).unit})
              </option>
            ))}
          </select>
          <div className="flex rounded-lg overflow-hidden border border-neutral-200 dark:border-neutral-700 text-xs">
            <button
              onClick={() => setChartType('line')}
              className={
                chartType === 'line'
                  ? 'px-3 py-1.5 bg-neutral-900 dark:bg-neutral-100 text-white dark:text-neutral-900 font-medium cursor-pointer'
                  : 'px-3 py-1.5 hover:bg-neutral-100 dark:hover:bg-neutral-800 text-neutral-600 dark:text-neutral-300 cursor-pointer transition-colors'
              }
            >
              {t('analyticsTrainingStats.chartView.line')}
            </button>
            <button
              onClick={() => setChartType('bar')}
              className={
                chartType === 'bar'
                  ? 'px-3 py-1.5 bg-neutral-900 dark:bg-neutral-100 text-white dark:text-neutral-900 font-medium cursor-pointer'
                  : 'px-3 py-1.5 hover:bg-neutral-100 dark:hover:bg-neutral-800 text-neutral-600 dark:text-neutral-300 cursor-pointer transition-colors'
              }
            >
              {t('analyticsTrainingStats.chartView.bar')}
            </button>
          </div>
          <button
            onClick={() => setFullscreenOpen(true)}
            aria-label={t('analyticsTrainingStats.yearProgression.openFullscreen')}
            className="p-1.5 rounded hover:bg-neutral-100 dark:hover:bg-neutral-800 text-neutral-500 dark:text-neutral-400 hover:text-neutral-700 dark:hover:text-neutral-200 transition-colors cursor-pointer"
          >
            <Maximize2 size={14} />
          </button>
        </div>
      </div>

      {/* Year toggles */}
      {hasData && (
        <div className="flex items-center gap-1.5 flex-wrap">
          {yearNumbers.map((year, idx) => {
            const color = YEAR_COLORS[idx % YEAR_COLORS.length]
            const active = selectedYears.has(year)
            const isLastActive = active && selectedYears.size === 1
            return (
              <button
                key={year}
                onClick={() => toggleYear(year)}
                title={isLastActive ? t('analyticsTrainingStats.yearProgression.requireOneYear') : undefined}
                className={`inline-flex items-center gap-1.5 px-2.5 py-1 rounded-full text-xs font-medium border cursor-pointer transition-all
                  ${
                    active
                      ? 'border-transparent text-white'
                      : 'border-neutral-200 dark:border-neutral-700 text-neutral-500 dark:text-neutral-400 bg-transparent'
                  }
                  ${isLastActive ? 'opacity-75' : ''}`}
                style={active ? { backgroundColor: color } : {}}
              >
                {!active && <span className="w-2 h-2 rounded-full inline-block" style={{ backgroundColor: color }} />}
                {year}
              </button>
            )
          })}
        </div>
      )}

      {/* Charts */}
      {isLoading ? (
        <div className="flex items-center justify-center h-[240px] text-sm text-neutral-400 rounded-xl border border-neutral-200 dark:border-neutral-800">
          {t('analyticsTrainingStats.yearProgression.loading')}
        </div>
      ) : isError ? (
        <div className="flex items-center justify-center h-[240px] text-sm text-neutral-400 rounded-xl border border-neutral-200 dark:border-neutral-800">
          {t('analyticsTrainingStats.states.loadError')}
        </div>
      ) : !hasData ? (
        <div className="flex items-center justify-center h-[240px] text-sm text-neutral-400 rounded-xl border border-neutral-200 dark:border-neutral-800">
          {t('analyticsTrainingStats.states.noData')}
        </div>
      ) : (
        <div className="grid grid-cols-1 lg:grid-cols-2 gap-3">
          <div className="rounded-xl border border-neutral-200 dark:border-neutral-800 bg-white dark:bg-neutral-900 overflow-hidden">
            <div className="px-3 pt-2 text-xs font-medium text-neutral-500 dark:text-neutral-400">
              {t('analyticsTrainingStats.yearProgression.monthly')}
            </div>
            <div ref={monthlyRef} className="h-[240px] w-full" />
          </div>
          <div className="rounded-xl border border-neutral-200 dark:border-neutral-800 bg-white dark:bg-neutral-900 overflow-hidden">
            <div className="px-3 pt-2 text-xs font-medium text-neutral-500 dark:text-neutral-400">
              {t('analyticsTrainingStats.yearProgression.cumulative')}
            </div>
            <div ref={cumulRef} className="h-[240px] w-full" />
          </div>
        </div>
      )}

      {/* Fullscreen modal — opened by Maximize2 button in the header */}
      <YearProgressionFullscreenModal
        open={fullscreenOpen}
        onClose={() => setFullscreenOpen(false)}
        initialMetric={metric}
        initialYears={yearNumbers.length > 0 ? yearNumbers.filter(y => selectedYears.has(y)) : undefined}
        pageQuery={toQueryString()}
      />
    </div>
  )
}
