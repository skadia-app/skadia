import { useQuery } from '@tanstack/react-query'
import * as echarts from 'echarts/core'
import { LineChart } from 'echarts/charts'
import { GridComponent, TooltipComponent, DataZoomComponent } from 'echarts/components'
import { CanvasRenderer } from 'echarts/renderers'
import { useTranslation } from 'react-i18next'
import { fetchHealthSpO2 } from '@/api/analytics'
import { useHealthRange } from '@/components/analytics/filters/HealthRangeContext'
import HealthSection from '@/components/analytics/health/HealthSection'
import { dailyMeans, dayAxis, dayTooltip, valueAxis, valueLine } from '@/components/analytics/health/healthChart'
import { useECharts } from '@/hooks/useECharts'
import { formatPercent } from '@/lib/units'
import { useUnitFormatters } from '@/lib/useUnitFormatters'

echarts.use([LineChart, GridComponent, TooltipComponent, DataZoomComponent, CanvasRenderer])

export default function SpO2Chart() {
  const { t } = useTranslation()
  const { from, to } = useHealthRange()
  const { options: unitOptions } = useUnitFormatters()
  const normalLabel = t('analyticsHealthInsights.common.status.normal')
  const lowLabel = t('analyticsHealthInsights.common.status.low')
  const slightlyReducedLabel = t('analyticsHealthInsights.spo2.slightlyReduced')

  const { data, isLoading, isError } = useQuery({
    queryKey: ['health', 'spo2', from, to],
    queryFn: () => fetchHealthSpO2(from, to),
    staleTime: 5 * 60 * 1000,
    retry: 1,
  })

  const containerRef = useECharts(
    theme => {
      if (!data || data.length === 0) return { series: [] }

      const means = dailyMeans(
        data,
        entry => entry.calendar_date,
        entry => entry.spo2_pct,
      )
      const dates = [...means.keys()]
      const values = [...means.values()].map(v => Math.round(v * 10) / 10)

      return {
        backgroundColor: 'transparent',
        grid: { left: 52, right: 20, top: 20, bottom: 40 },
        tooltip: dayTooltip(({ value }) => {
          let status = normalLabel
          if (value < 90) status = lowLabel
          else if (value < 95) status = slightlyReducedLabel
          return valueLine(formatPercent(value, unitOptions), `(${status})`)
        }),
        xAxis: dayAxis(theme, dates),
        yAxis: {
          ...valueAxis(theme, {
            formatter: v => formatPercent(v, unitOptions, 0),
            crosshair: v => formatPercent(v, unitOptions),
          }),
          min: 85,
          max: 100,
        },
        dataZoom: [{ type: 'inside', xAxisIndex: 0, filterMode: 'none' }],
        series: [
          {
            type: 'line',
            data: values,
            showSymbol: false,
            smooth: 0.3,
            lineStyle: { width: 2, color: '#3b82f6' },
            itemStyle: { color: '#3b82f6' },
            areaStyle: {
              color: new echarts.graphic.LinearGradient(0, 0, 0, 1, [
                { offset: 0, color: 'rgba(59,130,246,0.25)' },
                { offset: 1, color: 'rgba(59,130,246,0.02)' },
              ]),
            },
          },
        ],
      }
    },
    [data, normalLabel, lowLabel, slightlyReducedLabel, unitOptions],
  )

  return (
    <HealthSection
      title={t('analyticsHealthInsights.spo2.title')}
      isLoading={isLoading}
      isError={isError}
      isEmpty={!data?.some(e => e.spo2_pct != null)}
      texts={{
        loading: t('analyticsHealthInsights.spo2.loading'),
        loadFailed: t('analyticsHealthInsights.spo2.loadFailed'),
        noData: t('analyticsHealthInsights.spo2.noData'),
      }}
      height="h-[280px]"
    >
      <div ref={containerRef} className="h-full w-full" />
    </HealthSection>
  )
}
