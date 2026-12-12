import * as echarts from 'echarts/core'
import { LineChart } from 'echarts/charts'
import { GridComponent, TooltipComponent, LegendComponent, VisualMapComponent } from 'echarts/components'
import { CanvasRenderer } from 'echarts/renderers'
import { useTranslation } from 'react-i18next'
import { useECharts } from '@/hooks/useECharts'
import type { HealthTrainingLoad } from '@/api/health'
import { escapeHtml } from '@/lib/html'

echarts.use([LineChart, GridComponent, TooltipComponent, LegendComponent, VisualMapComponent, CanvasRenderer])

interface Props {
  data: HealthTrainingLoad[]
}

function acwrStatusColor(status: string | null): string {
  switch (status) {
    case 'BALANCED':
      return '#22c55e'
    case 'HIGH':
      return '#f59e0b'
    case 'OVERREACHING':
      return '#ef4444'
    case 'LOW':
      return '#6b7280'
    default:
      return '#6b7280'
  }
}

function acwrStatusLabel(status: string | null, t: ReturnType<typeof useTranslation>['t']): string {
  switch (status) {
    case 'BALANCED':
      return t('healthCharts.acwrStatus.BALANCED')
    case 'HIGH':
      return t('healthCharts.acwrStatus.HIGH')
    case 'OVERREACHING':
      return t('healthCharts.acwrStatus.OVERREACHING')
    case 'LOW':
      return t('healthCharts.acwrStatus.LOW')
    default:
      return status ?? ''
  }
}

export default function TrainingLoadChart({ data }: Props) {
  const { t } = useTranslation()
  const atlLabel = t('healthCharts.atlShortTerm')
  const ctlLabel = t('healthCharts.ctlLongTerm')
  const containerRef = useECharts(
    theme => {
      const sorted = [...data].sort((a, b) => a.calendar_date.localeCompare(b.calendar_date))
      const dates = sorted.map(d => d.calendar_date)
      const atl = sorted.map(d => d.atl_acute)
      const ctl = sorted.map(d => d.ctl_chronic)

      return {
        backgroundColor: 'transparent',
        grid: { left: 50, right: 16, top: 40, bottom: 40 },
        legend: {
          data: [atlLabel, ctlLabel],
          top: 8,
          textStyle: { fontSize: 10, color: theme.textColor },
          itemHeight: 8,
          itemWidth: 16,
        },
        tooltip: {
          trigger: 'axis',
          axisPointer: { type: 'cross' },
          formatter: (params: unknown) => {
            const items = params as Array<{
              seriesName: string
              value: number | null
              axisValueLabel: string
              color: string
              dataIndex: number
            }>
            if (!Array.isArray(items) || items.length === 0) return ''
            const idx = items[0].dataIndex
            const entry = sorted[idx]
            let html = `<div style="font-size:12px;margin-bottom:4px"><strong>${escapeHtml(items[0].axisValueLabel)}</strong>`
            if (entry?.acwr_status) {
              const color = acwrStatusColor(entry.acwr_status)
              html += ` <span style="color:${color};font-size:10px">${escapeHtml(acwrStatusLabel(entry.acwr_status, t))}</span>`
            }
            html += `</div>`
            for (const p of items) {
              if (p.value != null) {
                html += `<div style="display:flex;align-items:center;gap:6px"><span style="display:inline-block;width:8px;height:8px;border-radius:50%;background:${p.color}"></span>${escapeHtml(p.seriesName)}: <strong>${p.value.toFixed(1)}</strong></div>`
              }
            }
            if (entry?.acwr_pct != null) {
              html += `<div style="margin-top:4px;font-size:11px;color:${theme.textColor}">ACWR: ${entry.acwr_pct.toFixed(1)}%</div>`
            }
            return html
          },
        },
        xAxis: {
          type: 'category',
          data: dates,
          axisLabel: { fontSize: 10, color: theme.textColor, rotate: 30 },
          splitLine: { show: false },
        },
        yAxis: {
          type: 'value',
          axisLabel: { fontSize: 10, color: theme.textColor },
          splitLine: { lineStyle: { color: theme.gridLineColor, type: 'dashed' } },
        },
        series: [
          {
            name: atlLabel,
            type: 'line',
            data: atl,
            showSymbol: false,
            lineStyle: { width: 2, color: '#f97316' },
            itemStyle: { color: '#f97316' },
            areaStyle: { color: 'rgba(249,115,22,0.08)' },
          },
          {
            name: ctlLabel,
            type: 'line',
            data: ctl,
            showSymbol: false,
            lineStyle: { width: 2.5, color: '#3b82f6' },
            itemStyle: { color: '#3b82f6' },
          },
        ],
      }
    },
    [data, atlLabel, ctlLabel, t],
  )

  if (data.length === 0) {
    return (
      <div className="flex items-center justify-center h-[220px] text-sm text-neutral-400">
        {t('healthCharts.noTrainingLoadData')}
      </div>
    )
  }

  return <div ref={containerRef} className="h-[220px] w-full" />
}
