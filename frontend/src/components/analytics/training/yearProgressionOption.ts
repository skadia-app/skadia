import type { TFunction } from 'i18next'
import { escapeHtml } from '@/lib/html'
import { lineXBrush, lineXBrushToolboxFeature } from './chartBrushZoom'
import { metricAxis, type MetricDisplay } from './trainingMetricDisplay'

interface YearProgression {
  years: number[]
  /** Along the x axis, for example the months. */
  steps: string[]
  metric: MetricDisplay
  /** The heading of the tooltip, by default the step itself. */
  stepTitle?: (step: string) => string
}

/** What all charts that compare years have in common. They add their series, their grid and more of the x axis. */
export function yearProgressionOption(t: TFunction, { years, steps, metric, stepTitle }: YearProgression) {
  const tooltipFormatter = (params: unknown) => {
    const items = params as Array<{ seriesName: string; value: number | null; axisValueLabel: string; color: string }>
    if (!Array.isArray(items) || items.length === 0) return ''
    const step = items[0].axisValueLabel
    let html = `<div style="font-size:11px;color:#9ca3af;margin-bottom:4px">${escapeHtml(stepTitle?.(step) ?? step)}</div>`
    for (const p of items) {
      if (p.value == null) continue
      html += `<div style="display:flex;align-items:center;gap:6px;margin-bottom:2px">
        <span style="display:inline-block;width:8px;height:8px;border-radius:50%;background:${p.color}"></span>
        <span style="color:#d1d5db">${escapeHtml(p.seriesName)}:</span>
        <strong style="color:#f9fafb">${escapeHtml(metric.formatLabel(p.value))}</strong>
      </div>`
    }
    return html
  }

  return {
    backgroundColor: 'transparent',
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
    legend: { data: years.map(String), top: 4, textStyle: { fontSize: 11, color: '#9ca3af' } },
    tooltip: {
      confine: true,
      trigger: 'axis',
      axisPointer: { type: 'cross' },
      backgroundColor: 'rgba(17,24,39,0.92)',
      borderColor: '#374151',
      textStyle: { color: '#f3f4f6', fontSize: 12 },
      formatter: tooltipFormatter,
    },
    xAxis: {
      type: 'category',
      data: steps,
      axisLabel: { fontSize: 10, color: '#6b7280' },
      axisLine: { lineStyle: { color: '#374151' } },
      splitLine: { show: false },
    },
    yAxis: metricAxis(metric),
  }
}
