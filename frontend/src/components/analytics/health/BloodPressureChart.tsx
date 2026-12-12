import { useQuery } from '@tanstack/react-query'
import * as echarts from 'echarts/core'
import { LineChart } from 'echarts/charts'
import { GridComponent, TooltipComponent, LegendComponent, DataZoomComponent } from 'echarts/components'
import { CanvasRenderer } from 'echarts/renderers'
import { useTranslation } from 'react-i18next'
import { fetchHealthBloodPressure } from '@/api/analytics'
import { useHealthRange } from '@/components/analytics/filters/HealthRangeContext'
import { useECharts } from '@/hooks/useECharts'
import { escapeHtml } from '@/lib/html'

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

  const containerRef = useECharts(() => {
    if (!data || data.length === 0) return { series: [] }

    const byDate = new Map<
      string,
      { sysSum: number; diaSum: number; pulseSum: number; count: number; pulseCount: number }
    >()
    for (const entry of data) {
      if (entry.systolic == null && entry.diastolic == null) continue
      const date = entry.measured_at_utc.split('T')[0]
      const existing = byDate.get(date)
      if (existing) {
        if (entry.systolic != null) {
          existing.sysSum += entry.systolic
          existing.count++
        }
        if (entry.diastolic != null) existing.diaSum += entry.diastolic
        if (entry.pulse != null) {
          existing.pulseSum += entry.pulse
          existing.pulseCount++
        }
      } else {
        byDate.set(date, {
          sysSum: entry.systolic ?? 0,
          diaSum: entry.diastolic ?? 0,
          pulseSum: entry.pulse ?? 0,
          count: entry.systolic != null ? 1 : 0,
          pulseCount: entry.pulse != null ? 1 : 0,
        })
      }
    }

    const dates = Array.from(byDate.keys()).sort()
    const systolicValues = dates.map(d => {
      const e = byDate.get(d)!
      return e.count > 0 ? Math.round(e.sysSum / e.count) : null
    })
    const diastolicValues = dates.map(d => {
      const e = byDate.get(d)!
      return e.count > 0 ? Math.round(e.diaSum / e.count) : null
    })
    const pulseValues = dates.map(d => {
      const e = byDate.get(d)!
      return e.pulseCount > 0 ? Math.round(e.pulseSum / e.pulseCount) : null
    })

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
      tooltip: {
        confine: true,
        trigger: 'axis',
        axisPointer: { type: 'cross' },
        backgroundColor: 'rgba(17,24,39,0.92)',
        borderColor: '#374151',
        textStyle: { color: '#f3f4f6', fontSize: 12 },
        formatter: (params: unknown) => {
          const items = params as Array<{
            seriesName: string
            value: number | null
            axisValueLabel: string
            color: string
          }>
          if (!Array.isArray(items) || items.length === 0) return ''
          let html = `<div style="font-size:11px;color:#9ca3af;margin-bottom:4px">${escapeHtml(items[0].axisValueLabel)}</div>`
          for (const p of items) {
            if (p.value == null) continue
            const unit = p.seriesName === pulseLabel ? ' bpm' : ' mmHg'
            html += `<div style="display:flex;align-items:center;gap:6px">
                <span style="display:inline-block;width:8px;height:8px;border-radius:50%;background:${p.color}"></span>
                <span style="color:#d1d5db">${escapeHtml(p.seriesName)}:</span>
                <strong style="color:#f9fafb">${p.value}${escapeHtml(unit)}</strong>
              </div>`
          }
          return html
        },
      },
      xAxis: {
        type: 'category',
        data: dates,
        axisLabel: { fontSize: 10, color: '#6b7280' },
        splitLine: { show: false },
        axisLine: { lineStyle: { color: '#374151' } },
      },
      yAxis: {
        type: 'value',
        axisLabel: { fontSize: 10, color: '#6b7280' },
        splitLine: { lineStyle: { color: '#1f2937', type: 'dashed' } },
      },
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
  }, [data, systolicLabel, diastolicLabel, pulseLabel])

  return (
    <div className="space-y-3">
      <div className="flex items-center justify-between gap-3 flex-wrap">
        <h2 className="text-base font-semibold text-neutral-900 dark:text-neutral-100">
          {t('analyticsHealthInsights.bloodPressure.title')}
        </h2>
      </div>

      <div className="rounded-xl border border-neutral-200 dark:border-neutral-800 overflow-hidden bg-white dark:bg-neutral-900">
        {isLoading ? (
          <div className="flex items-center justify-center h-[280px] text-sm text-neutral-400">
            {t('analyticsHealthInsights.bloodPressure.loading')}
          </div>
        ) : isError ? (
          <div className="flex items-center justify-center h-[280px] text-sm text-neutral-400">
            {t('analyticsHealthInsights.bloodPressure.loadFailed')}
          </div>
        ) : !data || data.length === 0 ? (
          <div className="flex flex-col items-center justify-center h-[280px] gap-3 text-neutral-400">
            <svg className="w-8 h-8 opacity-40" fill="none" viewBox="0 0 24 24" stroke="currentColor">
              <path
                strokeLinecap="round"
                strokeLinejoin="round"
                strokeWidth={1.5}
                d="M4.318 6.318a4.5 4.5 0 000 6.364L12 20.364l7.682-7.682a4.5 4.5 0 00-6.364-6.364L12 7.636l-1.318-1.318a4.5 4.5 0 00-6.364 0z"
              />
            </svg>
            <span className="text-sm">{t('analyticsHealthInsights.bloodPressure.noData')}</span>
          </div>
        ) : (
          <div ref={containerRef} className="h-[280px] w-full" />
        )}
      </div>
    </div>
  )
}
