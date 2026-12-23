import { useQuery } from '@tanstack/react-query'
import * as echarts from 'echarts/core'
import { LineChart } from 'echarts/charts'
import { GridComponent, TooltipComponent, DataZoomComponent } from 'echarts/components'
import { CanvasRenderer } from 'echarts/renderers'
import { useTranslation } from 'react-i18next'
import { fetchHealthStress } from '@/api/analytics'
import { useHealthRange } from '@/components/analytics/filters/HealthRangeContext'
import HealthSection from '@/components/analytics/health/HealthSection'
import { dailyMeans, dayAxis, dayTooltip, valueAxis, valueLine } from '@/components/analytics/health/healthChart'
import { useECharts } from '@/hooks/useECharts'

echarts.use([LineChart, GridComponent, TooltipComponent, DataZoomComponent, CanvasRenderer])

export default function StressChart() {
  const { t } = useTranslation()
  const { from, to } = useHealthRange()
  const lowLabel = t('analyticsHealthInsights.common.status.low')
  const mediumLabel = t('analyticsHealthInsights.common.status.medium')
  const highLabel = t('analyticsHealthInsights.common.status.high')
  const veryHighLabel = t('analyticsHealthInsights.common.status.veryHigh')

  const { data, isLoading, isError } = useQuery({
    queryKey: ['health', 'stress', from, to],
    queryFn: () => fetchHealthStress(from, to),
    staleTime: 5 * 60 * 1000,
    retry: 1,
  })

  const containerRef = useECharts(
    theme => {
      if (!data || data.length === 0) return { series: [] }

      const means = dailyMeans(
        data,
        entry => entry.measured_at_utc.split('T')[0],
        entry => entry.stress_level,
      )
      const dates = [...means.keys()]
      const values = [...means.values()].map(Math.round)

      return {
        backgroundColor: 'transparent',
        grid: { left: 52, right: 20, top: 20, bottom: 40 },
        tooltip: dayTooltip(({ value }) => {
          let level = lowLabel
          if (value >= 75) level = veryHighLabel
          else if (value >= 50) level = highLabel
          else if (value >= 25) level = mediumLabel
          return valueLine(String(value), `(${level})`)
        }),
        xAxis: dayAxis(theme, dates),
        yAxis: { ...valueAxis(theme), min: 0, max: 100 },
        dataZoom: [{ type: 'inside', xAxisIndex: 0, filterMode: 'none' }],
        series: [
          {
            type: 'line',
            data: values,
            showSymbol: false,
            smooth: 0.3,
            lineStyle: { width: 2, color: '#f97316' },
            itemStyle: { color: '#f97316' },
            areaStyle: {
              color: new echarts.graphic.LinearGradient(0, 0, 0, 1, [
                { offset: 0, color: 'rgba(249,115,22,0.25)' },
                { offset: 1, color: 'rgba(249,115,22,0.02)' },
              ]),
            },
          },
        ],
      }
    },
    [data, lowLabel, mediumLabel, highLabel, veryHighLabel],
  )

  return (
    <HealthSection
      title={t('analyticsHealthInsights.stress.title')}
      isLoading={isLoading}
      isError={isError}
      isEmpty={!data?.some(e => e.stress_level != null)}
      texts={{
        loading: t('analyticsHealthInsights.stress.loading'),
        loadFailed: t('analyticsHealthInsights.stress.loadFailed'),
        noData: t('analyticsHealthInsights.stress.noData'),
      }}
      height="h-[280px]"
    >
      <div ref={containerRef} className="h-full w-full" />
    </HealthSection>
  )
}
