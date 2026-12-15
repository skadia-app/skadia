import { useTranslation } from 'react-i18next'
import { useECharts } from '@/hooks/useECharts'
import { elevationInputUnit, elevationToDisplayValue } from '@/lib/units'
import { escapeHtml } from '@/lib/html'
import { convertFiniteValues, hasValidData } from './chartData'
import { getChartAxis, buildSplitMarkLines } from './timeline'
import { setupChartInteractions, type TimelinePanelProps } from './chartInteractions'
import { buildTooltipPosLine, timelineOptions, indexedTooltip } from './chartOptions'

export function DecoChartPanel(props: TimelinePanelProps) {
  const { data, xMode, unitOptions, splitMarkers } = props
  const { t } = useTranslation()
  const hasNdl = hasValidData(data.ndlMin)
  const hasCns = hasValidData(data.cnsPct)
  const hasN2 = hasValidData(data.n2Pct)
  const hasDecoStop = hasValidData(data.decoStopM)
  const decoStopUnit = unitOptions ? elevationInputUnit(unitOptions.units) : 'm'

  const containerRef = useECharts(
    () => {
      const { xData } = getChartAxis(data, xMode)

      const mlData = buildSplitMarkLines(splitMarkers, xMode)

      // Map to [x, y] pairs — required for type:'value' xAxis
      const xy = (values: number[]) => values.map((v, i) => [xData[i], v])

      const series: Record<string, unknown>[] = []
      if (hasNdl)
        series.push({
          name: 'NDL',
          type: 'line',
          data: xy(data.ndlMin),
          symbol: 'none',
          sampling: 'lttb',
          lineStyle: { color: '#22c55e', width: 2 },
          itemStyle: { color: '#22c55e' },
          yAxisIndex: 0,
          markLine: mlData.length > 0 ? { data: mlData, silent: true } : undefined,
        })
      if (hasCns)
        series.push({
          name: 'CNS%',
          type: 'line',
          data: xy(data.cnsPct),
          symbol: 'none',
          sampling: 'lttb',
          lineStyle: { color: '#ef4444', width: 2 },
          itemStyle: { color: '#ef4444' },
          yAxisIndex: 1,
        })
      if (hasN2)
        series.push({
          name: 'N₂%',
          type: 'line',
          data: xy(data.n2Pct),
          symbol: 'none',
          sampling: 'lttb',
          lineStyle: { color: '#3b82f6', width: 2 },
          itemStyle: { color: '#3b82f6' },
          yAxisIndex: 2,
        })
      const decoStopValues = unitOptions
        ? convertFiniteValues(data.decoStopM, value => elevationToDisplayValue(value, unitOptions.units))
        : data.decoStopM
      if (hasDecoStop)
        series.push({
          name: t('activityCharts.labels.decoStop'),
          type: 'line',
          data: xy(decoStopValues),
          symbol: 'none',
          step: 'end',
          sampling: 'lttb',
          lineStyle: { color: '#f97316', width: 2, type: 'dashed' },
          itemStyle: { color: '#f97316' },
          yAxisIndex: 3,
        })

      return {
        ...timelineOptions(props, t, {
          imageName: t('activityCharts.labels.decoTimeSeries'),
          right: 110,
          variant: 'deco',
        }),
        tooltip: indexedTooltip(idx => {
          const posLine = buildTooltipPosLine(xData[idx], xMode, data, unitOptions)
          const decoStopLabel = t('activityCharts.labels.decoStop')
          const units: Record<string, string> = {
            NDL: ' min',
            'CNS%': ' %',
            'N₂%': ' %',
            [decoStopLabel]: ` ${decoStopUnit}`,
          }
          const rows: Array<{ name: string; value: number; color: string }> = []
          if (hasNdl && !isNaN(data.ndlMin[idx])) rows.push({ name: 'NDL', value: data.ndlMin[idx], color: '#22c55e' })
          if (hasCns && !isNaN(data.cnsPct[idx])) rows.push({ name: 'CNS%', value: data.cnsPct[idx], color: '#ef4444' })
          if (hasN2 && !isNaN(data.n2Pct[idx])) rows.push({ name: 'N₂%', value: data.n2Pct[idx], color: '#3b82f6' })
          if (hasDecoStop && !isNaN(decoStopValues[idx]))
            rows.push({ name: decoStopLabel, value: decoStopValues[idx], color: '#f97316' })
          let html = `<div style="line-height:1.75;min-width:150px">`
          html += `<div style="color:#888;font-size:11px;margin-bottom:1px">${posLine}</div>`
          for (const r of rows) {
            const u = units[r.name] ?? ''
            const marker = `<span style="display:inline-block;width:10px;height:10px;border-radius:50%;background:${r.color};margin-right:4px"></span>`
            html += `<div style="font-size:12px">${marker}${escapeHtml(r.name)} <strong style="float:right;margin-left:12px">${Math.round(r.value)}${u}</strong></div>`
          }
          return html + '</div>'
        }),

        yAxis: [
          {
            type: 'value',
            name: 'min',
            nameTextStyle: { fontSize: 10, color: '#9ca3af' },
            axisLabel: { fontSize: 10, color: '#9ca3af' },
            splitLine: { lineStyle: { color: '#f5f5f5', type: 'dashed' } },
            min: 0,
            max: 60,
          },
          {
            type: 'value',
            name: '%',
            nameTextStyle: { fontSize: 10, color: '#9ca3af' },
            axisLabel: { fontSize: 10, color: '#9ca3af' },
            splitLine: { show: false },
            min: 0,
            max: 100,
            position: 'right',
          },
          {
            type: 'value',
            axisLabel: { show: false },
            nameTextStyle: { show: false },
            splitLine: { show: false },
            min: 0,
            position: 'right',
          },
          {
            type: 'value',
            name: decoStopUnit,
            nameTextStyle: { fontSize: 10, color: '#9ca3af' },
            axisLabel: { fontSize: 10, color: '#f97316' },
            splitLine: { show: false },
            position: 'right',
            offset: 40,
          },
        ],

        series,
      }
    },
    [data, xMode, splitMarkers, unitOptions, hasNdl, hasCns, hasN2, hasDecoStop, t],
    chart => setupChartInteractions(chart, props),
  )

  return (
    <div className="rounded-xl border border-neutral-200 dark:border-neutral-800 overflow-hidden">
      <div className="flex items-center gap-4 px-3 py-1.5 border-b border-neutral-100 dark:border-neutral-800/60 flex-wrap">
        {hasNdl && (
          <div className="flex items-center gap-2">
            <span
              className="inline-block w-2.5 h-2.5 rounded-full flex-shrink-0"
              style={{ backgroundColor: '#22c55e' }}
            />
            <span className="text-xs font-medium text-neutral-600 dark:text-neutral-400">
              NDL <span className="font-normal text-neutral-400 dark:text-neutral-600">(min)</span>
            </span>
          </div>
        )}
        {hasCns && (
          <div className="flex items-center gap-2">
            <span
              className="inline-block w-2.5 h-2.5 rounded-full flex-shrink-0"
              style={{ backgroundColor: '#ef4444' }}
            />
            <span className="text-xs font-medium text-neutral-600 dark:text-neutral-400">
              CNS <span className="font-normal text-neutral-400 dark:text-neutral-600">(%)</span>
            </span>
          </div>
        )}
        {hasN2 && (
          <div className="flex items-center gap-2">
            <span
              className="inline-block w-2.5 h-2.5 rounded-full flex-shrink-0"
              style={{ backgroundColor: '#3b82f6' }}
            />
            <span className="text-xs font-medium text-neutral-600 dark:text-neutral-400">
              {t('activityCharts.labels.n2Loading')}{' '}
              <span className="font-normal text-neutral-400 dark:text-neutral-600">(%)</span>
            </span>
          </div>
        )}
        {hasDecoStop && (
          <div className="flex items-center gap-2">
            <span
              className="inline-block w-2.5 h-2.5 rounded-full flex-shrink-0"
              style={{ backgroundColor: '#f97316' }}
            />
            <span className="text-xs font-medium text-neutral-600 dark:text-neutral-400">
              {t('activityCharts.labels.decoStop')}{' '}
              <span className="font-normal text-neutral-400 dark:text-neutral-600">({decoStopUnit})</span>
            </span>
          </div>
        )}
      </div>
      <div ref={containerRef} className="h-[180px] w-full" />
    </div>
  )
}
