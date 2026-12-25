import { finiteMinMax, paddedAxisRange } from './chartData'
import { useMemo } from 'react'
import { useTranslation } from 'react-i18next'
import { useECharts } from '@/hooks/useECharts'
import { type GearPoint, getChartAxis, buildSplitMarkLines } from './timeline'
import { setupChartInteractions, type TimelinePanelProps } from './chartInteractions'
import { buildTooltipPosLine, timelineOptions, axisTooltip, lineMarkers } from './chartOptions'
import { fmtNumber } from '@/lib/format'

interface GearChartPanelProps extends TimelinePanelProps {
  gearPoints: GearPoint[]
}

export function GearChartPanel(props: GearChartPanelProps) {
  const { data, gearPoints, xMode, unitOptions, splitMarkers } = props
  const { t } = useTranslation()
  const { xMax } = getChartAxis(data, xMode)

  // Build step-chart series: [xVal, ratio] pairs for ECharts step:'start' line
  const stepData = useMemo(() => {
    if (gearPoints.length === 0) return []
    const result: [number, number][] = []
    for (const pt of gearPoints) {
      if (pt.rearGear === 0) continue
      result.push([pt.xVal, pt.frontGear / pt.rearGear])
    }
    // Extend the last step to the end of the activity
    if (result.length > 0) {
      result.push([xMax, result[result.length - 1][1]])
    }
    return result
  }, [gearPoints, xMax])

  const containerRef = useECharts(
    () => {
      if (stepData.length === 0) return {}

      const mlData = buildSplitMarkLines(splitMarkers, xMode)

      // Y range from actual ratios
      const range = finiteMinMax(stepData.map(([, ratio]) => ratio))
      if (!range) return {}

      return {
        ...timelineOptions(props, t, {
          imageName: t('activityCharts.labels.gearShifting'),
          title: t('activityCharts.gearTitle'),
        }),
        tooltip: axisTooltip((params: unknown) => {
          const arr = Array.isArray(params) ? params : [params]
          const p = arr[0] as { data?: [number, number] }
          if (!p?.data) return ''
          const xVal = p.data[0]
          const ratio = p.data[1]
          if (isNaN(ratio) || !isFinite(ratio)) return ''

          // Find the active gear at this X position (last event at or before xVal)
          let activeGear: GearPoint | null = null
          for (let i = gearPoints.length - 1; i >= 0; i--) {
            if (gearPoints[i].xVal <= xVal && gearPoints[i].rearGear > 0) {
              activeGear = gearPoints[i]
              break
            }
          }

          const posLine = buildTooltipPosLine(xVal, xMode, data, unitOptions)

          let html = `<div style="line-height:1.75;min-width:140px">`
          html += `<div style="color:#888;font-size:11px;margin-bottom:1px">${posLine}</div>`
          if (activeGear) {
            html += `<div style="font-size:14px;font-weight:600;color:#6366f1">${activeGear.frontGear}\u00d7${activeGear.rearGear}</div>`
            html += `<div style="font-size:11px;color:#888">${t('activityCharts.gearRatio')}: ${fmtNumber(ratio, 2)}</div>`
          } else {
            html += `<div style="font-size:13px;color:#6366f1"><strong>${t('activityCharts.gearRatio')} ${fmtNumber(ratio, 2)}</strong></div>`
          }
          return html + '</div>'
        }),

        yAxis: {
          type: 'value',
          ...paddedAxisRange(range.min, range.max, 1),
          name: t('activityCharts.labels.gearAxis'),
          nameTextStyle: { fontSize: 10, color: '#666' },
          axisLabel: {
            fontSize: 11,
            color: '#666',
            margin: 8,
            formatter: (v: number) => fmtNumber(v, 1),
          },
          splitLine: { lineStyle: { color: '#eee', type: 'dashed' } },
          axisLine: { show: false },
          axisTick: { show: false },
        },

        series: [
          {
            // Step-chart: typically only a few dozen gear-change events — no sampling needed.
            type: 'line',
            data: stepData,
            step: 'start',
            showSymbol: false,
            lineStyle: { width: 2, color: '#6366f1' },
            itemStyle: { color: '#6366f1' },
            areaStyle: { color: 'rgba(99,102,241,0.12)' },
            connectNulls: false,
            ...lineMarkers(mlData),
          },
        ],
      }
    },
    [data, stepData, gearPoints, xMode, splitMarkers, unitOptions, xMax, t],
    chart => setupChartInteractions(chart, props),
  )

  if (stepData.length === 0) return null

  return (
    <div className="rounded-xl border border-neutral-200 dark:border-neutral-800 overflow-hidden">
      <div className="flex items-center gap-2 px-3 py-1.5 border-b border-neutral-100 dark:border-neutral-800/60">
        <span className="inline-block w-2.5 h-2.5 rounded-full flex-shrink-0" style={{ backgroundColor: '#6366f1' }} />
        <span className="text-xs font-medium text-neutral-600 dark:text-neutral-400">
          {t('activityCharts.labels.gearShifting')}{' '}
          <span className="font-normal text-neutral-400 dark:text-neutral-600">
            ({t('activityCharts.gearRatioLong')})
          </span>
        </span>
      </div>
      <div ref={containerRef} className="h-[180px] w-full" />
    </div>
  )
}
