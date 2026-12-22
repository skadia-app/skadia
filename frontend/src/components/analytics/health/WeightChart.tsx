import { useMemo } from 'react'
import { useQuery } from '@tanstack/react-query'
import * as echarts from 'echarts/core'
import { LineChart, BarChart } from 'echarts/charts'
import { GridComponent, TooltipComponent, LegendComponent } from 'echarts/components'
import { CanvasRenderer } from 'echarts/renderers'
import { useTranslation } from 'react-i18next'
import { fetchWeightAnalysis } from '@/api/analytics'
import { useHealthRange } from '@/components/analytics/filters/HealthRangeContext'
import HealthSection from '@/components/analytics/health/HealthSection'
import { dayAxis, dayTooltip, seriesLine, valueAxis } from '@/components/analytics/health/healthChart'
import { useECharts } from '@/hooks/useECharts'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { formatPercent, formatWeight } from '@/lib/units'

echarts.use([LineChart, BarChart, GridComponent, TooltipComponent, LegendComponent, CanvasRenderer])

export default function WeightChart() {
  const { t } = useTranslation()
  const { from, to } = useHealthRange()
  const { options: unitOptions } = useUnitFormatters()
  const weightLabel = t('analyticsHealthInsights.weight.series.weight')
  const bodyFatLabel = t('analyticsHealthInsights.weight.series.bodyFat')
  const formatSignedWeight = (kg: number) => `${kg > 0 ? '+' : ''}${formatWeight(kg, unitOptions)}`

  const queryParams = useMemo(() => {
    const params = new URLSearchParams()
    params.set('from', from)
    params.set('to', to)
    return params.toString()
  }, [from, to])

  const { data, isLoading, isError } = useQuery({
    queryKey: ['analytics', 'weight-analysis', queryParams],
    queryFn: () => fetchWeightAnalysis(queryParams),
    staleTime: 5 * 60 * 1000,
    retry: 1,
  })

  const containerRef = useECharts(
    theme => {
      if (!data) return { series: [] }

      const points = data.points ?? []
      if (points.length === 0) return { series: [] }

      const dates = points.map(p => p.date)
      const weights = points.map(p => p.weight_kg)
      const hasFatData = points.some(p => p.body_fat_pct != null)
      const fatData = points.map(p => p.body_fat_pct)

      const weightAxis = { ...valueAxis(theme, { formatter: v => formatWeight(v, unitOptions) }), scale: true }
      const fatAxis = {
        ...valueAxis(theme, { formatter: v => formatPercent(v, unitOptions), grid: false }),
        scale: true,
      }

      // eslint-disable-next-line @typescript-eslint/no-explicit-any
      const series: any[] = [
        {
          name: weightLabel,
          type: 'line',
          yAxisIndex: 0,
          data: weights,
          showSymbol: points.length < 30,
          symbolSize: 5,
          lineStyle: { width: 2.5, color: '#22c55e' },
          itemStyle: { color: '#22c55e' },
          areaStyle: { color: 'rgba(34,197,94,0.06)' },
          smooth: 0.2,
          z: 2,
        },
      ]

      if (hasFatData) {
        series.push({
          name: bodyFatLabel,
          type: 'bar',
          yAxisIndex: 1,
          data: fatData,
          barMaxWidth: 12,
          itemStyle: { color: 'rgba(251,146,60,0.5)' },
          z: 1,
        })
      }

      return {
        backgroundColor: 'transparent',
        grid: { left: 55, right: hasFatData ? 50 : 20, top: hasFatData ? 44 : 24, bottom: 40 },
        legend: hasFatData
          ? {
              data: [weightLabel, bodyFatLabel],
              top: 8,
              textStyle: { fontSize: 10, color: '#9ca3af' },
              itemHeight: 8,
              itemWidth: 14,
            }
          : undefined,
        tooltip: dayTooltip(item =>
          seriesLine(
            item,
            item.seriesName === bodyFatLabel
              ? formatPercent(item.value, unitOptions)
              : formatWeight(item.value, unitOptions),
          ),
        ),
        xAxis: dayAxis(theme, dates),
        yAxis: hasFatData ? [weightAxis, fatAxis] : weightAxis,
        series,
      }
    },
    [data, weightLabel, bodyFatLabel, unitOptions],
  )

  const changeColor =
    data && data.change_30d !== 0 ? (data.change_30d < 0 ? 'text-emerald-500' : 'text-rose-500') : 'text-neutral-400'

  return (
    <HealthSection
      title={t('analyticsHealthInsights.weight.title')}
      titleExtra={
        data?.points?.length ? (
          <div className="ml-auto flex items-center gap-2">
            <span className="text-lg font-bold tabular-nums text-emerald-500">
              {formatWeight(data.current_kg, unitOptions)}
            </span>
            {data.change_30d !== 0 && (
              <span className={`text-sm font-medium tabular-nums ${changeColor}`}>
                {t('analyticsHealthInsights.weight.changeLast30Days', { value: formatSignedWeight(data.change_30d) })}
              </span>
            )}
          </div>
        ) : undefined
      }
      isLoading={isLoading}
      isError={isError}
      isEmpty={!data?.points?.length}
      texts={{
        loading: t('analyticsHealthInsights.weight.loading'),
        loadFailed: t('analyticsHealthInsights.weight.loadFailed'),
        noData: t('analyticsHealthInsights.weight.noData'),
      }}
      height="h-[260px]"
    >
      <div ref={containerRef} className="h-full w-full" />
    </HealthSection>
  )
}
