import { useTranslation } from 'react-i18next'
import { useECharts } from '@/hooks/useECharts'
import { escapeHtml } from '@/lib/html'
import { getChartAxis, buildSplitMarkLines } from './timeline'
import { setupChartInteractions, type TimelinePanelProps } from './chartInteractions'
import { buildTooltipPosLine, timelineOptions, indexedTooltip, lineMarkers } from './chartOptions'
import { fmtNumber } from '@/lib/format'

interface PedalDualChartPanelProps extends TimelinePanelProps {
  leftValues: number[]
  rightValues: number[]
  leftLabel: string
  rightLabel: string
  leftColor: string
  rightColor: string
  tooltipTitle: string
  /** Suffix shown after each value in the tooltip */
  leftTooltipSuffix: string
  rightTooltipSuffix: string
  /** Unit string shown in the header after label (default: "%") */
  headerUnit?: string
}

export function PedalDualChartPanel(props: PedalDualChartPanelProps) {
  const {
    data,
    leftValues,
    rightValues,
    leftLabel,
    rightLabel,
    leftColor,
    rightColor,
    tooltipTitle,
    leftTooltipSuffix,
    rightTooltipSuffix,
    headerUnit = '%',
    xMode,
    unitOptions,
    splitMarkers,
  } = props
  const { t } = useTranslation()
  const containerRef = useECharts(
    () => {
      const { xData } = getChartAxis(data, xMode)

      const mlData = buildSplitMarkLines(splitMarkers, xMode)

      return {
        ...timelineOptions(props, t, { imageName: tooltipTitle, title: `${tooltipTitle} (${headerUnit})` }),
        tooltip: indexedTooltip(idx => {
          const posLine = buildTooltipPosLine(xData[idx], xMode, data, unitOptions)
          let html = `<div style="line-height:1.75;min-width:160px">`
          html += `<div style="color:#888;font-size:11px;margin-bottom:1px">${posLine}</div>`
          html += `<div style="font-size:11px;color:#888;margin-bottom:2px">${escapeHtml(tooltipTitle)}</div>`
          const lv = leftValues[idx]
          if (!isNaN(lv))
            html += `<div style="font-size:13px;color:${leftColor}"><strong>${fmtNumber(lv, 1)}\u202f${escapeHtml(headerUnit)}</strong> ${leftTooltipSuffix}</div>`
          const rv = rightValues[idx]
          if (!isNaN(rv))
            html += `<div style="font-size:13px;color:${rightColor}"><strong>${fmtNumber(rv, 1)}\u202f${escapeHtml(headerUnit)}</strong> ${rightTooltipSuffix}</div>`
          return html + '</div>'
        }),

        yAxis: {
          type: 'value',
          min: 0,
          max: 100,
          name: '%',
          nameTextStyle: { fontSize: 10, color: '#666' },
          axisLabel: { fontSize: 11, color: '#666', margin: 8, formatter: (v: number) => `${v}` },
          splitLine: { lineStyle: { color: '#eee', type: 'dashed' } },
          axisLine: { show: false },
          axisTick: { show: false },
        },

        series: [
          {
            type: 'line',
            data: xData.map((x, i) => [x, leftValues[i]]),
            showSymbol: false,
            sampling: 'lttb',
            lineStyle: { width: 1.5, color: leftColor },
            itemStyle: { color: leftColor },
            connectNulls: false,
            ...lineMarkers(mlData),
          },
          {
            type: 'line',
            data: xData.map((x, i) => [x, rightValues[i]]),
            showSymbol: false,
            sampling: 'lttb',
            lineStyle: { width: 1.5, color: rightColor },
            itemStyle: { color: rightColor },
            connectNulls: false,
          },
        ],
      }
    },
    [
      data,
      xMode,
      splitMarkers,
      unitOptions,
      leftValues,
      rightValues,
      leftColor,
      rightColor,
      tooltipTitle,
      leftTooltipSuffix,
      rightTooltipSuffix,
      headerUnit,
      t,
    ],
    chart => setupChartInteractions(chart, props),
  )

  return (
    <div className="rounded-xl border border-neutral-200 dark:border-neutral-800 overflow-hidden">
      <div className="flex items-center gap-4 px-3 py-1.5 border-b border-neutral-100 dark:border-neutral-800/60">
        <div className="flex items-center gap-2">
          <span
            className="inline-block w-2.5 h-2.5 rounded-full flex-shrink-0"
            style={{ backgroundColor: leftColor }}
          />
          <span className="text-xs font-medium text-neutral-600 dark:text-neutral-400">
            {leftLabel}
            {headerUnit ? (
              <span className="font-normal text-neutral-400 dark:text-neutral-600"> ({headerUnit})</span>
            ) : null}
          </span>
        </div>
        <div className="flex items-center gap-2">
          <span
            className="inline-block w-2.5 h-2.5 rounded-full flex-shrink-0"
            style={{ backgroundColor: rightColor }}
          />
          <span className="text-xs font-medium text-neutral-600 dark:text-neutral-400">
            {rightLabel}
            {headerUnit ? (
              <span className="font-normal text-neutral-400 dark:text-neutral-600"> ({headerUnit})</span>
            ) : null}
          </span>
        </div>
      </div>
      <div ref={containerRef} className="h-[180px] w-full" />
    </div>
  )
}
