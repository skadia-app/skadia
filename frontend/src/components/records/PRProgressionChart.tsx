import { useMemo } from 'react'
import { useNavigate } from 'react-router-dom'
import { useTranslation } from 'react-i18next'
import { useQuery } from '@tanstack/react-query'
import * as echarts from 'echarts/core'
import type { ECElementEvent } from 'echarts/core'
import { ScatterChart } from 'echarts/charts'
import { GridComponent, TooltipComponent } from 'echarts/components'
import { CanvasRenderer } from 'echarts/renderers'
import { useECharts } from '@/hooks/useECharts'
import { fetchPRHistory, type PRHistoryEntry } from '@/api/bestEfforts'
import { fmtDuration, fmtDate } from '@/lib/format'
import { escapeHtml } from '@/lib/html'
import { categoryLabel } from '@/lib/bestEffortLabels'
import { localeForLanguage } from '@/i18n/languages'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import type { SupportedLanguage } from '@/i18n/languages'
import { formatPower as formatUnitPower } from '@/lib/units'

echarts.use([ScatterChart, GridComponent, TooltipComponent, CanvasRenderer])

// ── Rank colors ────────────────────────────────────────────────────────────

/** Color per rank: gold / silver / bronze / gray. */
function rankColor(rank: number): string {
  if (rank === 1) return '#f59e0b' // gold
  if (rank === 2) return '#94a3b8' // silver
  if (rank === 3) return '#d97706' // bronze
  return '#6b7280' // rest
}

/** A probable measurement error gets no medal, even without a better effort. */
function isMedal(entry: PRHistoryEntry): boolean {
  return entry.rank <= 3 && !entry.suspicious
}

function entryColor(entry: PRHistoryEntry): string {
  return isMedal(entry) ? rankColor(entry.rank) : rankColor(4)
}

// ── Value formatting ───────────────────────────────────────────────────────

/** Format a y-axis value for display. Power categories use Watts, otherwise mm:ss. */
function formatYValue(category: string, value: number, locale: string): string {
  if (category.startsWith('power_')) return formatUnitPower(value, { locale })
  return fmtDuration(value)
}

// ── Props ──────────────────────────────────────────────────────────────────

interface PRProgressionChartProps {
  /** Best-effort category key, e.g. "dist_5km", "power_5min" */
  category: string
  /** Sport group, e.g. "running", "cycling" */
  sportGroup: string
  /** Only fetch and render when this is true (lazy loading). */
  isExpanded: boolean
  height?: number
  language?: SupportedLanguage
}

// ── Component ──────────────────────────────────────────────────────────────

export function PRProgressionChart({
  category,
  sportGroup,
  isExpanded,
  height = 220,
  language,
}: PRProgressionChartProps) {
  const navigate = useNavigate()
  const { i18n, t } = useTranslation()
  const locale = localeForLanguage(language ?? supportedLanguageFrom(i18n.language))

  const {
    data: history = [],
    isLoading,
    isError,
  } = useQuery({
    queryKey: ['pr-history', category, sportGroup],
    queryFn: () => fetchPRHistory(category, sportGroup),
    enabled: isExpanded,
    staleTime: 5 * 60 * 1000,
  })

  // Build scatter data sorted by date for the chart
  const scatterData = useMemo<Array<[number, number, PRHistoryEntry]>>(() => {
    return history
      .map((entry): [number, number, PRHistoryEntry] | null => {
        const yVal = category.startsWith('power_') ? entry.value_numeric : entry.elapsed_time_s
        if (yVal == null) return null
        const ts = new Date(entry.achieved_at).getTime()
        return [ts, yVal, entry]
      })
      .filter((d): d is [number, number, PRHistoryEntry] => d !== null)
      .sort((a, b) => a[0] - b[0])
  }, [history, category])

  const containerRef = useECharts(
    theme => ({
      backgroundColor: 'transparent',
      tooltip: {
        trigger: 'item' as const,
        backgroundColor: 'rgba(17,24,39,0.95)',
        borderColor: '#374151',
        textStyle: { color: '#f3f4f6', fontSize: 11 },
        formatter: (params: { data: [number, number, PRHistoryEntry] }) => {
          const [ts, yVal, entry] = params.data
          const date = fmtDate(
            ts,
            {
              day: '2-digit',
              month: 'short',
              year: 'numeric',
            },
            undefined,
            locale,
          )
          const val = formatYValue(category, yVal, locale)
          const activityLine = entry.activity_name
            ? `<br/><span style="opacity:0.7">${escapeHtml(entry.activity_name)}</span>`
            : ''
          const rankBadge = isMedal(entry)
            ? `<span style="color:${entryColor(entry)};font-weight:600"> #${entry.rank}</span>`
            : ` #${entry.rank}`
          const suspiciousLine = entry.suspicious ? `<br/>${escapeHtml(t('records.suspicious'))}` : ''
          return `${date}${rankBadge}<br/><b>${val}</b>${suspiciousLine}${activityLine}`
        },
      },
      grid: { left: 58, right: 16, top: 12, bottom: 36 },
      xAxis: {
        type: 'time' as const,
        axisLabel: {
          color: theme.textColor,
          fontSize: 10,
          formatter: (val: number) => fmtDate(val, { month: 'short', year: '2-digit' }, undefined, locale),
        },
        axisLine: { lineStyle: { color: '#374151' } },
        splitLine: { show: false },
      },
      yAxis: {
        type: 'value' as const,
        inverse: !category.startsWith('power_'), // lower time = better → invert for time-based
        axisLabel: {
          color: theme.textColor,
          fontSize: 10,
          formatter: (val: number) => formatYValue(category, val, locale),
        },
        splitLine: {
          lineStyle: { color: theme.gridLineColor, type: 'dashed' as const },
        },
      },
      series: [
        {
          type: 'scatter' as const,
          data: scatterData,
          symbolSize: (data: [number, number, PRHistoryEntry]) => (isMedal(data[2]) ? 10 : 7),
          itemStyle: {
            color: (params: { data: [number, number, PRHistoryEntry] }) => entryColor(params.data[2]),
            opacity: 0.9,
          },
        },
      ],
    }),
    [scatterData, category, locale, t],
    chart => {
      const handler = (params: ECElementEvent) => {
        const data = params.data as [number, number, PRHistoryEntry] | undefined
        const activityId = data?.[2]?.activity_id
        if (activityId) navigate(`/activities/${activityId}`)
      }
      chart.on('click', handler)
      return () => chart.off('click', handler)
    },
  )

  // ── Render states ──────────────────────────────────────────────────────

  if (!isExpanded) return null

  if (isLoading) {
    return (
      <div className="flex items-center justify-center py-8 text-xs text-neutral-400">
        <div className="h-4 w-4 animate-spin rounded-full border-2 border-neutral-300 border-t-orange-500 mr-2" />
        {t('records.chart.loading')}
      </div>
    )
  }

  if (isError) {
    return (
      <div className="flex items-center justify-center py-6 text-xs text-rose-500 dark:text-rose-400">
        {t('records.chart.loadError')}
      </div>
    )
  }

  if (scatterData.length === 0) {
    return (
      <div className="flex items-center justify-center py-6 text-xs text-neutral-400 dark:text-neutral-600">
        {t('records.chart.noDataForCategory', { category: categoryLabel(category, language) })}
      </div>
    )
  }

  return (
    <div className="px-4 pb-4 pt-2">
      {/* Legend */}
      <div className="flex items-center gap-4 mb-2">
        {[
          { rank: 1, label: '#1' },
          { rank: 2, label: '#2' },
          { rank: 3, label: '#3' },
          { rank: 4, label: t('records.chart.rest') },
        ].map(({ rank, label }) => (
          <span key={rank} className="flex items-center gap-1 text-[10px] text-neutral-500 dark:text-neutral-500">
            <span className="w-2 h-2 rounded-full inline-block" style={{ backgroundColor: rankColor(rank) }} />
            {label}
          </span>
        ))}
        <span className="ml-auto text-[10px] text-neutral-400 dark:text-neutral-600">
          {t('records.chart.entryHint', { count: scatterData.length })}
        </span>
      </div>
      <div ref={containerRef} style={{ width: '100%', height }} className="cursor-pointer" />
    </div>
  )
}
