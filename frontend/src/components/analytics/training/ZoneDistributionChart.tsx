import { useState, useMemo } from 'react'
import { useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import * as echarts from 'echarts/core'
import { BarChart, PieChart } from 'echarts/charts'
import {
  GridComponent,
  TooltipComponent,
  LegendComponent,
  DataZoomComponent,
  ToolboxComponent,
  BrushComponent,
} from 'echarts/components'
import { CanvasRenderer } from 'echarts/renderers'
import { fetchZoneDistributionSeries, type ZoneDistributionSeriesPoint } from '@/api/analytics'
import { useAnalyticsFilters } from '@/lib/analyticsFilters'
import { useECharts } from '@/hooks/useECharts'
import { fmtDuration, fmtNumber } from '@/lib/format'
import { crosshairFormat, withDayFormat } from '@/lib/chartCrosshair'
import { durationTicks } from '@/lib/durationTicks'
import { cn } from '@/lib/utils'
import { bindLineXBrushZoom, lineXBrush, lineXBrushToolboxFeature } from './chartBrushZoom'
import { escapeHtml } from '@/lib/html'

echarts.use([
  BarChart,
  PieChart,
  GridComponent,
  TooltipComponent,
  LegendComponent,
  DataZoomComponent,
  ToolboxComponent,
  BrushComponent,
  CanvasRenderer,
])

type ZoneType = 'hr' | 'power' | 'cadence'
type Granularity = 'week' | 'month'
type ChartView = 'bar' | 'pie'

// Zone colors: 1=green, 2=light-green, 3=yellow, 4=orange, 5=red
const ZONE_COLORS = [
  '#22c55e', // Zone 1
  '#86efac', // Zone 2
  '#eab308', // Zone 3
  '#f97316', // Zone 4
  '#ef4444', // Zone 5
]

/** Ticks up to the highest bar, which stacks the times of a period. */
function periodTicks(points: ZoneDistributionSeriesPoint[]) {
  const totals = new Map<string, number>()
  for (const { period, total_seconds } of points) totals.set(period, (totals.get(period) ?? 0) + total_seconds)
  return durationTicks(Math.max(0, ...totals.values()))
}

export default function ZoneDistributionChart() {
  const { t } = useTranslation()
  const zoneLabel = (zoneIdx: number) => t('activityTables.zoneTable.defaultName', { number: zoneIdx })
  const { toQueryString } = useAnalyticsFilters()
  const [zoneType, setZoneType] = useState<ZoneType>('hr')
  const [granularity, setGranularity] = useState<Granularity>('month')
  const [chartView, setChartView] = useState<ChartView>('bar')

  const queryParams = useMemo(() => {
    const base = toQueryString()
    const params = new URLSearchParams(base)
    params.set('zone_type', zoneType)
    params.set('granularity', granularity)
    return params.toString()
  }, [toQueryString, zoneType, granularity])

  const { data, isLoading, isError } = useQuery({
    queryKey: ['analytics', 'zone-distribution', queryParams],
    queryFn: () => fetchZoneDistributionSeries(queryParams),
    staleTime: 5 * 60 * 1000,
    retry: 1,
  })

  const containerRef = useECharts(
    () => {
      if (!data || data.length === 0) return { series: [] }

      const periodsSet = new Set<string>()
      const zoneIndicesSet = new Set<number>()
      for (const point of data) {
        periodsSet.add(point.period)
        zoneIndicesSet.add(point.zone_index)
      }
      const periods = Array.from(periodsSet).sort()
      const zoneIndices = Array.from(zoneIndicesSet).sort((a, b) => a - b)

      const zoneTotals = new Map<number, number>()
      for (const point of data) {
        zoneTotals.set(point.zone_index, (zoneTotals.get(point.zone_index) ?? 0) + point.total_seconds)
      }

      if (chartView === 'pie') {
        const pieData = zoneIndices
          .map(zoneIdx => ({
            name: zoneLabel(zoneIdx),
            value: zoneTotals.get(zoneIdx) ?? 0,
            itemStyle: { color: ZONE_COLORS[zoneIdx - 1] ?? '#9ca3af' },
          }))
          .filter(d => d.value > 0)

        return {
          backgroundColor: 'transparent',
          tooltip: {
            confine: true,
            trigger: 'item',
            backgroundColor: 'rgba(17,24,39,0.92)',
            borderColor: '#374151',
            textStyle: { color: '#f3f4f6', fontSize: 12 },
            formatter: (params: unknown) => {
              const p = params as { name: string; value: number; percent: number }
              return `<div style="font-size:12px">
                <div style="font-weight:600;margin-bottom:2px">${escapeHtml(p.name)}</div>
                <div>${fmtDuration(p.value, 'abbr')} (${fmtNumber(p.percent, 1)}%)</div>
              </div>`
            },
          },
          legend: {
            orient: 'vertical',
            right: 8,
            top: 'center',
            textStyle: { fontSize: 10, color: '#9ca3af' },
            itemWidth: 10,
            itemHeight: 10,
          },
          series: [
            {
              type: 'pie',
              radius: ['40%', '70%'],
              center: ['40%', '50%'],
              data: pieData,
              label: { show: false },
              emphasis: {
                itemStyle: { shadowBlur: 8, shadowOffsetX: 0, shadowColor: 'rgba(0,0,0,0.3)' },
              },
            },
          ],
        }
      }

      const series = zoneIndices.map(zoneIdx => {
        const values = periods.map(period => {
          const match = data.find(d => d.period === period && d.zone_index === zoneIdx)
          return match ? match.total_seconds : 0
        })
        const color = ZONE_COLORS[zoneIdx - 1] ?? '#9ca3af'
        const label = zoneLabel(zoneIdx)
        return {
          name: label,
          type: 'bar' as const,
          stack: 'zones',
          data: values,
          itemStyle: { color },
          emphasis: { focus: 'series' as const },
        }
      })

      return {
        backgroundColor: 'transparent',
        grid: { left: 52, right: 20, top: 36, bottom: 40 },
        brush: lineXBrush,
        toolbox: {
          right: 8,
          top: 2,
          feature: {
            brush: lineXBrushToolboxFeature(t),
            restore: { title: t('analyticsTrainingStats.chartBrushZoom.restoreTitle') },
            saveAsImage: { title: t('analyticsTrainingStats.chartBrushZoom.savePngTitle'), pixelRatio: 2 },
          },
          iconStyle: { borderColor: '#6b7280' },
          emphasis: { iconStyle: { borderColor: '#d1d5db' } },
        },
        dataZoom: [{ type: 'inside', xAxisIndex: 0, filterMode: 'none' }],
        legend: {
          data: zoneIndices.map(zoneLabel),
          top: 4,
          textStyle: { fontSize: 10, color: '#9ca3af' },
          itemWidth: 12,
          itemHeight: 8,
        },
        tooltip: {
          confine: true,
          trigger: 'axis',
          axisPointer: { type: 'cross' },
          backgroundColor: 'rgba(17,24,39,0.92)',
          borderColor: '#374151',
          textStyle: { color: '#f3f4f6', fontSize: 12 },
          formatter: (params: unknown) => {
            const items = params as Array<{ seriesName: string; value: number; axisValueLabel: string; color: string }>
            if (!Array.isArray(items) || items.length === 0) return ''
            let html = `<div style="font-size:11px;color:#9ca3af;margin-bottom:4px">${escapeHtml(items[0].axisValueLabel)}</div>`
            let total = 0
            for (const p of items) {
              if (p.value <= 0) continue
              html += `<div style="display:flex;align-items:center;gap:6px;margin-bottom:2px">
                <span style="display:inline-block;width:8px;height:8px;background:${p.color}"></span>
                <span style="color:#d1d5db">${escapeHtml(p.seriesName)}:</span>
                <strong style="color:#f9fafb">${fmtDuration(p.value, 'abbr')}</strong>
              </div>`
              total += p.value
            }
            html += `<div style="margin-top:4px;padding-top:4px;border-top:1px solid #374151;color:#9ca3af;font-size:11px">
              ${t('analyticsTrainingStats.tooltip.total')}: <strong style="color:#f9fafb">${fmtDuration(total, 'abbr')}</strong>
            </div>`
            return html
          },
        },
        xAxis: withDayFormat({
          type: 'category',
          data: periods,
          axisLabel: {
            fontSize: 10,
            color: '#6b7280',
            rotate: periods.length > 12 ? 30 : 0,
          },
          axisLine: { lineStyle: { color: '#374151' } },
        }),
        yAxis: {
          type: 'value',
          ...periodTicks(data),
          axisLabel: {
            fontSize: 10,
            color: '#6b7280',
            formatter: (v: number) => {
              const h = v / 3600
              return h >= 1 ? `${fmtNumber(h, 0)}h` : `${fmtNumber(v / 60, 0)}m`
            },
          },
          axisPointer: crosshairFormat(v => fmtDuration(v, 'abbr')),
          splitLine: { lineStyle: { color: '#1f2937', type: 'dashed' } },
        },
        series,
      }
    },
    [data, chartView, t],
    chart => {
      if (chartView !== 'bar') return
      const points = data ?? []
      // The legend hides zones, and the axis fits the bars that are left.
      chart.on('legendselectchanged', event => {
        const { selected } = event as { selected: Record<string, boolean> }
        const shown = points.filter(point => selected[zoneLabel(point.zone_index)] !== false)
        chart.setOption({ yAxis: periodTicks(shown) })
      })
      const periodCount = new Set(points.map(point => point.period)).size
      return bindLineXBrushZoom(chart, { dataZoomIndexes: [0], maxValue: Math.max(0, periodCount - 1) })
    },
  )

  const hasData = data && data.length > 0

  const zoneTypeLabel: Record<ZoneType, string> = {
    hr: t('analyticsTrainingStats.zoneDistribution.zoneTypes.hr'),
    power: t('analyticsTrainingStats.zoneDistribution.zoneTypes.power'),
    cadence: t('analyticsTrainingStats.zoneDistribution.zoneTypes.cadence'),
  }

  return (
    <div className="space-y-3">
      <div className="flex items-center justify-between gap-2 flex-wrap">
        <h3 className="text-sm font-semibold text-neutral-900 dark:text-neutral-100">
          {t('analyticsTrainingStats.zoneDistribution.title')}
        </h3>
        <div className="flex items-center gap-2 flex-wrap">
          {/* Zone type toggle */}
          <div className="flex rounded-lg overflow-hidden border border-neutral-200 dark:border-neutral-700 text-xs">
            {(['hr', 'power', 'cadence'] as ZoneType[]).map(zt => (
              <button
                key={zt}
                onClick={() => setZoneType(zt)}
                className={
                  zoneType === zt
                    ? 'px-2.5 py-1 bg-neutral-900 dark:bg-neutral-100 text-white dark:text-neutral-900 font-medium cursor-pointer'
                    : 'px-2.5 py-1 hover:bg-neutral-100 dark:hover:bg-neutral-800 text-neutral-600 dark:text-neutral-300 cursor-pointer transition-colors'
                }
              >
                {zoneTypeLabel[zt]}
              </button>
            ))}
          </div>
          {/* Granularity toggle — only relevant in bar mode */}
          {chartView === 'bar' && (
            <div className="flex rounded-lg overflow-hidden border border-neutral-200 dark:border-neutral-700 text-xs">
              <button
                onClick={() => setGranularity('week')}
                className={
                  granularity === 'week'
                    ? 'px-2.5 py-1 bg-neutral-900 dark:bg-neutral-100 text-white dark:text-neutral-900 font-medium cursor-pointer'
                    : 'px-2.5 py-1 hover:bg-neutral-100 dark:hover:bg-neutral-800 text-neutral-600 dark:text-neutral-300 cursor-pointer transition-colors'
                }
              >
                {t('analyticsTrainingStats.units.week', { count: 1 })}
              </button>
              <button
                onClick={() => setGranularity('month')}
                className={
                  granularity === 'month'
                    ? 'px-2.5 py-1 bg-neutral-900 dark:bg-neutral-100 text-white dark:text-neutral-900 font-medium cursor-pointer'
                    : 'px-2.5 py-1 hover:bg-neutral-100 dark:hover:bg-neutral-800 text-neutral-600 dark:text-neutral-300 cursor-pointer transition-colors'
                }
              >
                {t('analyticsTrainingStats.units.month', { count: 1 })}
              </button>
            </div>
          )}
          {/* Chart view toggle: bar ↔ pie */}
          <div className="flex rounded-lg overflow-hidden border border-neutral-200 dark:border-neutral-700 text-xs">
            <button
              onClick={() => setChartView('bar')}
              title={t('analyticsTrainingStats.zoneDistribution.barTitle')}
              className={
                chartView === 'bar'
                  ? 'px-2.5 py-1 bg-neutral-900 dark:bg-neutral-100 text-white dark:text-neutral-900 font-medium cursor-pointer'
                  : 'px-2.5 py-1 hover:bg-neutral-100 dark:hover:bg-neutral-800 text-neutral-600 dark:text-neutral-300 cursor-pointer transition-colors'
              }
            >
              {t('analyticsTrainingStats.chartView.bar')}
            </button>
            <button
              onClick={() => setChartView('pie')}
              title={t('analyticsTrainingStats.zoneDistribution.pieTitle')}
              className={
                chartView === 'pie'
                  ? 'px-2.5 py-1 bg-neutral-900 dark:bg-neutral-100 text-white dark:text-neutral-900 font-medium cursor-pointer'
                  : 'px-2.5 py-1 hover:bg-neutral-100 dark:hover:bg-neutral-800 text-neutral-600 dark:text-neutral-300 cursor-pointer transition-colors'
              }
            >
              {t('analyticsTrainingStats.chartView.pie')}
            </button>
          </div>
        </div>
      </div>

      <div className="rounded-xl border border-neutral-200 dark:border-neutral-800 bg-white dark:bg-neutral-900 overflow-hidden">
        <div className="relative h-[280px]">
          {isLoading && (
            <div className="absolute inset-0 flex items-center justify-center text-sm text-neutral-400">
              {t('analyticsTrainingStats.zoneDistribution.loading')}
            </div>
          )}
          {!isLoading && isError && (
            <div className="absolute inset-0 flex items-center justify-center text-sm text-neutral-400">
              {t('analyticsTrainingStats.states.loadError')}
            </div>
          )}
          {!isLoading && !isError && !hasData && (
            <div className="absolute inset-0 flex flex-col items-center justify-center gap-2 text-neutral-400">
              <span className="text-sm">{t('analyticsTrainingStats.zoneDistribution.emptyTitle')}</span>
              <span className="text-xs">
                {t('analyticsTrainingStats.zoneDistribution.emptyDescription', { zoneType: zoneTypeLabel[zoneType] })}
              </span>
            </div>
          )}
          <div ref={containerRef} className={cn('w-full h-full', { invisible: isLoading || isError || !hasData })} />
        </div>
      </div>
    </div>
  )
}
