import { useMemo } from 'react'
import { useTranslation } from 'react-i18next'
import { useQuery } from '@tanstack/react-query'
import { useECharts } from '@/hooks/useECharts'
import { getDevFieldLabel, getDevFieldUnit } from '@/lib/developerFieldUnits'
import { type StreamPoint, type DeveloperFieldInfo } from '@/api/types'
import { fetchDeveloperFields } from '@/api/activities'
import { escapeHtml } from '@/lib/html'
import { getChartAxis } from './timeline'
import { setupChartInteractions, type TimelinePanelProps } from './chartInteractions'
import { buildTooltipPosLine, timelineOptions, indexedTooltip } from './chartOptions'
import { fmtNumber } from '@/lib/format'

const DEV_FIELD_MEANINGFUL_UNITS = new Set([
  'Watts',
  'kN/m',
  'Milliseconds',
  'Centimeters',
  'bw/s',
  'C',
  'deg C',
  '°C',
  '°',
  'm/s',
  'N',
  'rpm',
  '',
])
const DEV_FIELD_SKIP_KEYS = new Set(['Sat', 'hdop', 'idx', 'ehdop', 'evdop', 'vdop', 'Effort Pace'])
const DEV_FIELD_COLORS: Record<string, string> = {
  'Form Power': '#f59e0b',
  'Air Power': '#0ea5e9',
  'Leg Spring Stiffness': '#10b981',
  Power: '#a855f7',
  'Ground Time': '#f97316',
  'Vertical Oscillation': '#06b6d4',
  Cadence: '#3b82f6',
  ngp: '#8b5cf6',
}
const DEV_FIELD_PALETTE = [
  '#5470c6',
  '#91cc75',
  '#fac858',
  '#ee6666',
  '#73c0de',
  '#3ba272',
  '#fc8452',
  '#9a60b4',
  '#ea7ccc',
]

function groupDevFieldsByUnit(fields: DeveloperFieldInfo[]): Map<string, DeveloperFieldInfo[]> {
  const map = new Map<string, DeveloperFieldInfo[]>()
  for (const f of fields) {
    const existing = map.get(f.units)
    if (existing) existing.push(f)
    else map.set(f.units, [f])
  }
  return map
}

export const DEV_FIELD_COLOR = '#8b5cf6'

interface DeveloperFieldChartProps extends TimelinePanelProps {
  activityId: string
  streams: StreamPoint[]
}

export function DeveloperFieldChart(props: DeveloperFieldChartProps) {
  const { activityId, streams, data, xMode, unitOptions } = props
  const { t } = useTranslation()
  const { data: devFieldInfos, isLoading } = useQuery<DeveloperFieldInfo[]>({
    queryKey: ['developer-fields', activityId],
    queryFn: () => fetchDeveloperFields(activityId),
    staleTime: 5 * 60 * 1000,
  })

  const fields = useMemo(() => {
    if (!devFieldInfos) return []
    return devFieldInfos.filter(f => {
      const displayName = getDevFieldLabel(f.field_key, f.field_name)
      return (
        DEV_FIELD_MEANINGFUL_UNITS.has(f.units) &&
        !DEV_FIELD_SKIP_KEYS.has(f.field_key) &&
        !DEV_FIELD_SKIP_KEYS.has(displayName)
      )
    })
  }, [devFieldInfos])

  // Flat per-field value arrays (same length as streams). Stored flat (not as [x,y] pairs)
  // to keep memory low — the [x,y] mapping happens once inside the option builder below.
  const fieldValues = useMemo(() => {
    const map = new Map<string, (number | null)[]>()
    for (const field of fields) {
      map.set(
        field.field_key,
        streams.map(s => {
          const v = s.developer_fields?.[field.field_key]
          if (v == null || typeof v !== 'number' || isNaN(v) || !isFinite(v)) return null
          return v
        }),
      )
    }
    return map
  }, [streams, fields])

  const containerRef = useECharts(
    () => {
      const { xData } = getChartAxis(data, xMode)

      const unitGroups = groupDevFieldsByUnit(fields)
      const yAxes: Record<string, unknown>[] = []
      const fieldYAxisIndex = new Map<string, number>()
      let axisIdx = 0
      for (const [unit, groupFields] of unitGroups) {
        for (const f of groupFields) fieldYAxisIndex.set(f.field_key, axisIdx)
        const resolvedUnit = groupFields.length > 0 ? getDevFieldUnit(groupFields[0].field_key, unit) : unit
        yAxes.push({
          type: 'value',
          name: resolvedUnit || '',
          nameTextStyle: { fontSize: 10, color: '#666' },
          axisLabel: { fontSize: 11, color: '#666', margin: 8 },
          splitLine: axisIdx === 0 ? { lineStyle: { color: '#eee', type: 'dashed' } } : { show: false },
          axisLine: { show: false },
          axisTick: { show: false },
          position: axisIdx % 2 === 0 ? 'left' : 'right',
          offset: axisIdx > 1 ? Math.floor(axisIdx / 2) * 50 : 0,
        })
        axisIdx++
      }

      // Resolve a single color per field ONCE, so the tooltip and the series-line match.
      // The fallback palette is consumed incrementally — only fields without a well-known
      // color advance the palette index.
      const fieldColors = new Map<string, string>()
      {
        let paletteIdx = 0
        for (const field of fields) {
          const displayName = getDevFieldLabel(field.field_key, field.field_name)
          if (DEV_FIELD_COLORS[displayName]) {
            fieldColors.set(field.field_key, DEV_FIELD_COLORS[displayName])
          } else {
            fieldColors.set(field.field_key, DEV_FIELD_PALETTE[paletteIdx % DEV_FIELD_PALETTE.length])
            paletteIdx++
          }
        }
      }

      const series: Record<string, unknown>[] = []
      for (const field of fields) {
        const displayName = getDevFieldLabel(field.field_key, field.field_name)
        const vals = fieldValues.get(field.field_key) ?? []
        const color = fieldColors.get(field.field_key) ?? DEV_FIELD_COLOR
        series.push({
          type: 'line',
          name: displayName,
          data: xData.map((x, i) => [x, vals[i] ?? null]),
          showSymbol: false,
          sampling: 'lttb',
          lineStyle: { width: 1.5, color },
          itemStyle: { color },
          connectNulls: false,
          yAxisIndex: fieldYAxisIndex.get(field.field_key) ?? 0,
        })
      }

      return {
        ...timelineOptions(props, t, {
          imageName: t('activityCharts.labels.developerFields'),
          right: unitGroups.size > 1 ? 76 : 52,
          variant: 'developer',
        }),
        tooltip: indexedTooltip(idx => {
          const posStr = buildTooltipPosLine(xData[idx] ?? 0, xMode, data, unitOptions)
          let html = `<div style="line-height:1.75;min-width:150px">`
          html += `<div style="color:#888;font-size:11px;margin-bottom:2px">${posStr}</div>`
          for (const field of fields) {
            const displayName = getDevFieldLabel(field.field_key, field.field_name)
            const v = fieldValues.get(field.field_key)?.[idx]
            if (v == null || isNaN(v)) continue
            const unit = getDevFieldUnit(field.field_key, field.units)
            const color = fieldColors.get(field.field_key) ?? DEV_FIELD_COLOR
            html += `<div style="font-size:13px;color:${color}"><strong>${fmtNumber(v, 1)}\u202f${escapeHtml(unit)}</strong> ${escapeHtml(displayName)}</div>`
          }
          return html + '</div>'
        }, 'developer'),
        legend: {
          type: 'scroll',
          bottom: 4,
          textStyle: { fontSize: 11, color: '#666' },
          pageTextStyle: { color: '#666' },
        },
        yAxis: yAxes,
        series,
      }
    },
    [fields, fieldValues, data, xMode, unitOptions, t],
    chart => setupChartInteractions(chart, props),
  )

  return (
    <div className="rounded-xl border border-neutral-200 dark:border-neutral-800 overflow-hidden">
      <div className="flex items-center gap-2 px-3 py-1.5 border-b border-neutral-100 dark:border-neutral-800/60">
        <span className="w-2 h-2 rounded-full shrink-0" style={{ backgroundColor: DEV_FIELD_COLOR }} />
        <span className="text-xs font-medium text-neutral-500 dark:text-neutral-400">
          {t('activityCharts.labels.developerFields')}
        </span>
      </div>
      {isLoading ? (
        <div className="h-[240px] flex items-center justify-center text-sm text-neutral-400 dark:text-neutral-600">
          {t('common.loading')}
        </div>
      ) : fields.length === 0 ? (
        <div className="h-[240px] flex items-center justify-center text-sm text-neutral-400 dark:text-neutral-600">
          {t('activityCharts.noDeveloperFields')}
        </div>
      ) : (
        <div ref={containerRef} className="h-[240px] w-full" />
      )}
    </div>
  )
}
