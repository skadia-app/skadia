import { useTranslation } from 'react-i18next'
import { useECharts } from '@/hooks/useECharts'
import { getChartAxis, buildSplitMarkLines } from './timeline'
import { setupChartInteractions, type TimelinePanelProps } from './chartInteractions'
import { buildTooltipPosLine, timelineOptions, indexedTooltip, lineMarkers } from './chartOptions'

export function RunningSmoothnessChartPanel(props: TimelinePanelProps) {
  const { data, xMode, unitOptions, splitMarkers } = props
  const { t } = useTranslation()
  const containerRef = useECharts(
    () => {
      const { xData } = getChartAxis(data, xMode)
      const values = data.runningSmoothness

      const mlData = buildSplitMarkLines(splitMarkers, xMode)

      return {
        ...timelineOptions(props, t, {
          imageName: t('activityCharts.labels.runningSmoothness'),
          title: t('activityCharts.labels.runningSmoothness'),
          right: 16,
          variant: 'smoothness',
        }),
        tooltip: indexedTooltip(idx => {
          const posLine = buildTooltipPosLine(xData[idx], xMode, data, unitOptions)
          let html = `<div style="line-height:1.75;min-width:150px">`
          html += `<div style="color:#888;font-size:11px;margin-bottom:1px">${posLine}</div>`
          const v = values[idx]
          if (!isNaN(v))
            html += `<div style="font-size:13px;color:#8B5CF6"><strong>${Math.round(v)}\u202f%</strong> ${t('activityCharts.labels.runningSmoothness')}</div>`
          return html + '</div>'
        }, 'smoothness'),

        yAxis: {
          type: 'value',
          name: '%',
          nameTextStyle: { fontSize: 10, color: '#8B5CF6' },
          min: 0,
          max: 100,
          axisLabel: { fontSize: 11, color: '#8B5CF6', margin: 8 },
          splitLine: { lineStyle: { color: '#eee', type: 'dashed' } },
          axisLine: { show: false },
          axisTick: { show: false },
        },

        series: [
          {
            type: 'line',
            data: xData.map((x, i) => [x, values[i]]),
            showSymbol: false,
            sampling: 'lttb',
            lineStyle: { width: 1.5, color: '#8B5CF6' },
            itemStyle: { color: '#8B5CF6' },
            areaStyle: { color: 'rgba(139,92,246,0.08)' },
            connectNulls: false,
            ...lineMarkers(mlData),
          },
        ],
      }
    },
    [data, xMode, splitMarkers, unitOptions, t],
    chart => setupChartInteractions(chart, props),
  )

  return (
    <div className="rounded-xl border border-neutral-200 dark:border-neutral-800 overflow-hidden">
      <div className="flex items-center gap-4 px-3 py-1.5 border-b border-neutral-100 dark:border-neutral-800/60">
        <div className="flex items-center gap-2">
          <span
            className="inline-block w-2.5 h-2.5 rounded-full flex-shrink-0"
            style={{ backgroundColor: '#8B5CF6' }}
          />
          <span className="text-xs font-medium text-neutral-600 dark:text-neutral-400">
            {t('activityCharts.labels.runningSmoothness')}{' '}
            <span className="font-normal text-neutral-400 dark:text-neutral-600">(%)</span>
          </span>
        </div>
      </div>
      <div ref={containerRef} className="h-[180px] w-full" />
    </div>
  )
}
