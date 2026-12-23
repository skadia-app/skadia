import { useQuery } from '@tanstack/react-query'
import * as echarts from 'echarts/core'
import { LineChart } from 'echarts/charts'
import { GridComponent, TooltipComponent, LegendComponent, DataZoomComponent } from 'echarts/components'
import { CanvasRenderer } from 'echarts/renderers'
import { useTranslation } from 'react-i18next'
import { fetchHealthBloodPressure } from '@/api/analytics'
import { useHealthRange } from '@/components/analytics/filters/HealthRangeContext'
import HealthSection from '@/components/analytics/health/HealthSection'
import { dailyMeans, dayAxis, dayTooltip, seriesLine, valueAxis } from '@/components/analytics/health/healthChart'
import { useECharts } from '@/hooks/useECharts'

echarts.use([LineChart, GridComponent, TooltipComponent, LegendComponent, DataZoomComponent, CanvasRenderer])

export default function BloodPressureChart() {
  const { t } = useTranslation()
  const { from, to } = useHealthRange()
  const systolicLabel = t('analyticsHealthInsights.bloodPressure.systolic')
  const diastolicLabel = t('analyticsHealthInsights.bloodPressure.diastolic')
  const pulseLabel = t('analyticsHealthInsights.bloodPressure.pulse')

  const { data, isLoading, isError } = useQuery({
    queryKey: ['health', 'blood-pressure', from, to],
    queryFn: () => fetchHealthBloodPressure(from, to),
    staleTime: 5 * 60 * 1000,
    retry: 1,
  })

  const containerRef = useECharts(
    theme => {
      if (!data || data.length === 0) return { series: [] }

      const means = (['systolic', 'diastolic', 'pulse'] as const).map(field =>
        dailyMeans(
          data,
          entry => entry.calendar_date,
          entry => entry[field],
        ),
      )
      // A pulse alone is no blood pressure reading.
      const dates = [...new Set([...means[0].keys(), ...means[1].keys()])].sort()
      const [systolicValues, diastolicValues, pulseValues] = means.map(byDay =>
        dates.map(day => {
          const mean = byDay.get(day)
          return mean == null ? null : Math.round(mean)
        }),
      )

      const hasPulse = pulseValues.some(v => v != null)

      return {
        backgroundColor: 'transparent',
        grid: { left: 52, right: 20, top: 44, bottom: 40 },
        legend: {
          data: hasPulse ? [systolicLabel, diastolicLabel, pulseLabel] : [systolicLabel, diastolicLabel],
          top: 8,
          textStyle: { fontSize: 10, color: '#9ca3af' },
          itemHeight: 8,
          itemWidth: 14,
        },
        tooltip: dayTooltip(item =>
          seriesLine(item, `${item.value} ${item.seriesName === pulseLabel ? 'bpm' : 'mmHg'}`),
        ),
        xAxis: dayAxis(theme, dates),
        yAxis: valueAxis(theme),
        dataZoom: [{ type: 'inside', xAxisIndex: 0, filterMode: 'none' }],
        series: [
          {
            name: systolicLabel,
            type: 'line',
            data: systolicValues,
            showSymbol: true,
            symbolSize: 6,
            smooth: 0.3,
            lineStyle: { width: 2, color: '#ef4444' },
            itemStyle: { color: '#ef4444' },
          },
          {
            name: diastolicLabel,
            type: 'line',
            data: diastolicValues,
            showSymbol: true,
            symbolSize: 6,
            smooth: 0.3,
            lineStyle: { width: 2, color: '#3b82f6' },
            itemStyle: { color: '#3b82f6' },
          },
          ...(hasPulse
            ? [
                {
                  name: pulseLabel,
                  type: 'line' as const,
                  data: pulseValues,
                  showSymbol: false,
                  smooth: 0.3,
                  lineStyle: { width: 1.5, color: '#a855f7', type: 'dashed' as const },
                  itemStyle: { color: '#a855f7' },
                },
              ]
            : []),
        ],
      }
    },
    [data, systolicLabel, diastolicLabel, pulseLabel],
  )

  return (
    <HealthSection
      title={t('analyticsHealthInsights.bloodPressure.title')}
      isLoading={isLoading}
      isError={isError}
      isEmpty={!data?.some(e => e.systolic != null || e.diastolic != null)}
      texts={{
        loading: t('analyticsHealthInsights.bloodPressure.loading'),
        loadFailed: t('analyticsHealthInsights.bloodPressure.loadFailed'),
        noData: t('analyticsHealthInsights.bloodPressure.noData'),
      }}
      height="h-[280px]"
    >
      <div ref={containerRef} className="h-full w-full" />
    </HealthSection>
  )
}
