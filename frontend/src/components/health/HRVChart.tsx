import { useMemo } from 'react'
import * as echarts from 'echarts/core'
import { LineChart, ScatterChart } from 'echarts/charts'
import { GridComponent, TooltipComponent, LegendComponent } from 'echarts/components'
import { CanvasRenderer } from 'echarts/renderers'
import { useTranslation } from 'react-i18next'
import { useECharts } from '@/hooks/useECharts'
import type { HealthHRVEntry } from '@/api/health'
import { readHrvEntry, sevenDayAverages } from '@/lib/healthHrv'
import { escapeHtml } from '@/lib/html'

echarts.use([LineChart, ScatterChart, GridComponent, TooltipComponent, LegendComponent, CanvasRenderer])

interface Props {
  data: HealthHRVEntry[]
}

export default function HRVChart({ data }: Props) {
  const { t } = useTranslation()
  const chart = useMemo(() => {
    const dayValues = new Map<string, number>()
    const weekly = new Map<string, number>()
    const others: [string, number][] = []
    for (const entry of data) {
      const { day, value } = readHrvEntry(entry)
      if (value == null) continue
      if (entry.series_kind === 'weekly_avg') weekly.set(day, value)
      else if (entry.is_day_value) dayValues.set(day, value)
      else others.push([day, value])
    }
    const days = [...new Set([...dayValues.keys(), ...weekly.keys(), ...others.map(([day]) => day)])].sort()
    return { days, dayValues, weekly, others, average: sevenDayAverages(days, dayValues) }
  }, [data])

  const containerRef = useECharts(
    theme => {
      const { days, dayValues, weekly, others, average } = chart
      const series = [
        {
          name: t('healthCharts.hrvDayValue'),
          type: 'line',
          data: days.map(day => dayValues.get(day) ?? null),
          connectNulls: true,
          showSymbol: dayValues.size < 15,
          symbolSize: 4,
          lineStyle: { width: 2, color: '#6366f1' },
          itemStyle: { color: '#6366f1' },
          areaStyle: { color: 'rgba(99,102,241,0.08)' },
        },
        {
          name: t('healthCharts.sevenDayAverage'),
          type: 'line',
          data: average,
          showSymbol: false,
          lineStyle: { width: 2, color: '#f97316', type: 'dashed' },
          itemStyle: { color: '#f97316' },
        },
        {
          name: t('healthCharts.hrvKinds.weeklyAverage'),
          type: 'line',
          data: days.map(day => weekly.get(day) ?? null),
          connectNulls: true,
          showSymbol: weekly.size === 1,
          symbolSize: 4,
          lineStyle: { width: 2, color: '#14b8a6', type: 'dotted' },
          itemStyle: { color: '#14b8a6' },
        },
        {
          name: t('healthCharts.hrvOtherReadings'),
          type: 'scatter',
          data: others,
          symbolSize: 5,
          itemStyle: { color: '#6366f1', opacity: 0.45 },
        },
      ].filter(s => s.data.some(point => point != null))

      return {
        backgroundColor: 'transparent',
        grid: { left: 50, right: 16, top: 40, bottom: 40 },
        legend: {
          type: 'scroll',
          data: series.map(s => s.name),
          top: 8,
          textStyle: { fontSize: 10, color: theme.textColor },
          itemHeight: 8,
          itemWidth: 16,
        },
        tooltip: {
          trigger: 'axis',
          axisPointer: { type: 'cross' },
          formatter: (params: unknown) => {
            // Line points carry the value, scatter points the pair of day and value.
            const items = params as Array<{
              seriesName: string
              value: number | null | [string, number]
              axisValueLabel: string
              color: string
            }>
            if (!Array.isArray(items) || items.length === 0) return ''
            let html = `<div style="font-size:12px;margin-bottom:4px"><strong>${escapeHtml(items[0].axisValueLabel)}</strong></div>`
            for (const p of items) {
              const value = Array.isArray(p.value) ? p.value[1] : p.value
              if (value != null) {
                html += `<div style="display:flex;align-items:center;gap:6px"><span style="display:inline-block;width:8px;height:8px;border-radius:50%;background:${p.color}"></span>${escapeHtml(p.seriesName)}: <strong>${value.toFixed(1)} ms</strong></div>`
              }
            }
            return html
          },
        },
        xAxis: {
          type: 'category',
          data: days,
          axisLabel: { fontSize: 10, color: theme.textColor, rotate: 30 },
          splitLine: { show: false },
        },
        yAxis: {
          type: 'value',
          axisLabel: {
            fontSize: 10,
            color: theme.textColor,
            formatter: (v: number) => `${v}ms`,
          },
          splitLine: { lineStyle: { color: theme.gridLineColor, type: 'dashed' } },
        },
        series,
      }
    },
    [chart, t],
  )

  if (chart.days.length === 0) {
    return (
      <div className="flex items-center justify-center h-[220px] text-sm text-neutral-400">
        {t('healthCharts.noHrvData')}
      </div>
    )
  }

  return <div ref={containerRef} className="h-[220px] w-full" />
}
