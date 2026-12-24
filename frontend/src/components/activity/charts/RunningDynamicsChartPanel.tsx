import { useTranslation } from 'react-i18next'
import { useECharts } from '@/hooks/useECharts'
import { fieldLabel } from '@/lib/sportFieldLabels'
import { escapeHtml } from '@/lib/html'
import { getChartAxis, buildSplitMarkLines } from './timeline'
import { setupChartInteractions, type TimelinePanelProps } from './chartInteractions'
import { currentLanguage, buildTooltipPosLine, timelineOptions, indexedTooltip, lineMarkers } from './chartOptions'
import { fmtNumber } from '@/lib/format'

export function RunningDynamicsChartPanel(props: TimelinePanelProps) {
  const { data, xMode, unitOptions, splitMarkers } = props
  const { t, i18n } = useTranslation()
  const language = currentLanguage(i18n.language)
  const gctLabel = fieldLabel('groundContactTime', '', language)
  const verticalOscillationLabel = fieldLabel('verticalOscillation', '', language)
  const containerRef = useECharts(
    () => {
      const { xData } = getChartAxis(data, xMode)
      const gctValues = data.groundContactTime
      const voValues = data.verticalOscillation

      const mlData = buildSplitMarkLines(splitMarkers, xMode)

      return {
        ...timelineOptions(props, t, {
          imageName: t('activityCharts.labels.runningDynamics'),
          title: t('activityCharts.runningDynamicsTitle'),
        }),
        tooltip: indexedTooltip(idx => {
          const posLine = buildTooltipPosLine(xData[idx], xMode, data, unitOptions)
          let html = `<div style="line-height:1.75;min-width:150px">`
          html += `<div style="color:#888;font-size:11px;margin-bottom:1px">${posLine}</div>`
          const gct = gctValues[idx]
          if (!isNaN(gct))
            html += `<div style="font-size:13px;color:#10B981"><strong>${Math.round(gct)}\u202fms</strong> ${escapeHtml(gctLabel)}</div>`
          const vo = voValues[idx]
          if (!isNaN(vo))
            html += `<div style="font-size:13px;color:#06B6D4"><strong>${fmtNumber(vo, 1)}\u202fcm</strong> ${escapeHtml(verticalOscillationLabel)}</div>`
          return html + '</div>'
        }),

        yAxis: [
          {
            type: 'value',
            name: 'GCT\n(ms)',
            nameTextStyle: { fontSize: 10, color: '#10B981' },
            axisLabel: { fontSize: 11, color: '#10B981', margin: 8 },
            splitLine: { lineStyle: { color: '#eee', type: 'dashed' } },
            axisLine: { show: false },
            axisTick: { show: false },
          },
          {
            type: 'value',
            name: 'VO\n(cm)',
            nameTextStyle: { fontSize: 10, color: '#06B6D4' },
            axisLabel: { fontSize: 11, color: '#06B6D4', margin: 8 },
            splitLine: { show: false },
            axisLine: { show: false },
            axisTick: { show: false },
          },
        ],

        series: [
          {
            type: 'line',
            yAxisIndex: 0,
            data: xData.map((x, i) => [x, gctValues[i]]),
            showSymbol: false,
            sampling: 'lttb',
            lineStyle: { width: 1.5, color: '#10B981' },
            itemStyle: { color: '#10B981' },
            connectNulls: false,
            ...lineMarkers(mlData),
          },
          {
            type: 'line',
            yAxisIndex: 1,
            data: xData.map((x, i) => [x, voValues[i]]),
            showSymbol: false,
            sampling: 'lttb',
            lineStyle: { width: 1.5, color: '#06B6D4' },
            itemStyle: { color: '#06B6D4' },
            connectNulls: false,
          },
        ],
      }
    },
    [data, xMode, splitMarkers, unitOptions, gctLabel, verticalOscillationLabel, t],
    chart => setupChartInteractions(chart, props),
  )

  return (
    <div className="rounded-xl border border-neutral-200 dark:border-neutral-800 overflow-hidden">
      <div className="flex items-center gap-4 px-3 py-1.5 border-b border-neutral-100 dark:border-neutral-800/60">
        <div className="flex items-center gap-2">
          <span
            className="inline-block w-2.5 h-2.5 rounded-full flex-shrink-0"
            style={{ backgroundColor: '#10B981' }}
          />
          <span className="text-xs font-medium text-neutral-600 dark:text-neutral-400">
            {gctLabel} <span className="font-normal text-neutral-400 dark:text-neutral-600">(ms)</span>
          </span>
        </div>
        <div className="flex items-center gap-2">
          <span
            className="inline-block w-2.5 h-2.5 rounded-full flex-shrink-0"
            style={{ backgroundColor: '#06B6D4' }}
          />
          <span className="text-xs font-medium text-neutral-600 dark:text-neutral-400">
            {verticalOscillationLabel} <span className="font-normal text-neutral-400 dark:text-neutral-600">(cm)</span>
          </span>
        </div>
      </div>
      <div ref={containerRef} className="h-[180px] w-full" />
    </div>
  )
}
