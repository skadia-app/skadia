import { useMemo } from 'react'
import { useQuery } from '@tanstack/react-query'
import * as echarts from 'echarts/core'
import { LineChart } from 'echarts/charts'
import { GridComponent, TooltipComponent, DataZoomComponent } from 'echarts/components'
import { CanvasRenderer } from 'echarts/renderers'
import { useTranslation } from 'react-i18next'
import { fetchHealthFitnessAge } from '@/api/analytics'
import HealthSection from '@/components/analytics/health/HealthSection'
import { dayAxis, dayTooltip, valueAxis, valueLine } from '@/components/analytics/health/healthChart'
import { activeLocale } from '@/lib/format'
import { useECharts } from '@/hooks/useECharts'
import { useHealthRange } from '@/components/analytics/filters/HealthRangeContext'

echarts.use([LineChart, GridComponent, TooltipComponent, DataZoomComponent, CanvasRenderer])

export default function FitnessAgeChart() {
  const { t } = useTranslation()
  const { from, to } = useHealthRange()
  const yearsLabel = t('analyticsHealthInsights.common.years')

  const { data, isLoading, isError } = useQuery({
    queryKey: ['health', 'fitness-age', from, to],
    queryFn: () => fetchHealthFitnessAge(from, to),
    staleTime: 5 * 60 * 1000,
    retry: 1,
  })

  const validEntries = useMemo(() => {
    if (!data) return []
    return data.filter(e => e.fitness_age != null)
  }, [data])

  const latestAge = validEntries.length > 0 ? validEntries[validEntries.length - 1].fitness_age : null

  const containerRef = useECharts(
    theme => {
      if (validEntries.length === 0) return { series: [] }

      const dates = validEntries.map(e => e.calendar_date)
      const values = validEntries.map(e => e.fitness_age!)

      return {
        backgroundColor: 'transparent',
        grid: { left: 52, right: 20, top: 32, bottom: 40 },
        tooltip: dayTooltip(({ value }) => valueLine(value.toLocaleString(activeLocale()), yearsLabel)),
        xAxis: dayAxis(theme, dates),
        yAxis: {
          ...valueAxis(theme),
          name: yearsLabel,
          scale: true,
          minInterval: 1,
        },
        dataZoom: [{ type: 'inside', xAxisIndex: 0, filterMode: 'none' }],
        series: [
          {
            type: 'line',
            data: values,
            showSymbol: true,
            symbolSize: 6,
            smooth: 0.3,
            lineStyle: { width: 2, color: '#22c55e' },
            itemStyle: { color: '#22c55e' },
            areaStyle: {
              color: new echarts.graphic.LinearGradient(0, 0, 0, 1, [
                { offset: 0, color: 'rgba(34,197,94,0.25)' },
                { offset: 1, color: 'rgba(34,197,94,0.02)' },
              ]),
            },
          },
        ],
      }
    },
    [validEntries, yearsLabel],
  )

  return (
    <HealthSection
      title={t('analyticsHealthInsights.fitnessAge.title')}
      titleExtra={
        latestAge != null && (
          <span className="inline-flex items-center rounded-full bg-emerald-100 px-2.5 py-1 text-xs font-medium text-emerald-700 dark:bg-emerald-900/30 dark:text-emerald-300">
            {t('analyticsHealthInsights.fitnessAge.current', { age: latestAge })}
          </span>
        )
      }
      isLoading={isLoading}
      isError={isError}
      isEmpty={validEntries.length === 0}
      texts={{
        loading: t('analyticsHealthInsights.fitnessAge.loading'),
        loadFailed: t('analyticsHealthInsights.fitnessAge.loadFailed'),
        noData: t('analyticsHealthInsights.fitnessAge.noData'),
      }}
      height="h-[240px]"
    >
      <div ref={containerRef} className="h-full w-full" />
    </HealthSection>
  )
}
