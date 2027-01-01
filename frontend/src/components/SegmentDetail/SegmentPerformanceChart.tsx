import { useMemo } from 'react'
import { useNavigate } from 'react-router-dom'
import { useTranslation } from 'react-i18next'
import * as echarts from 'echarts/core'
import type { EChartsCoreOption } from 'echarts/core'
import { ScatterChart, LineChart } from 'echarts/charts'
import { GridComponent, MarkLineComponent, TooltipComponent } from 'echarts/components'
import { CanvasRenderer } from 'echarts/renderers'

echarts.use([ScatterChart, LineChart, GridComponent, MarkLineComponent, TooltipComponent, CanvasRenderer])
import { fmtDuration, fmtDate } from '@/lib/format'
import { type ComparedPerformance, fmtPerformanceDay, ownBestTime } from '@/lib/segmentOwnTimes'
import { formatVersionInstant } from '@/lib/segmentVersionPeriod'
import { escapeHtml } from '@/lib/html'
import { sportLabel } from '@/lib/sportTaxonomy'
import { useECharts } from '@/hooks/useECharts'
import { localeForLanguage } from '@/i18n/languages'
import { supportedLanguageFrom } from '@/i18n/localizedString'

interface SegmentPerformanceChartProps {
  performances: ComparedPerformance[]
  versionChanges: number[]
  /** All version start timestamps of the segment, used to detect same-day version starts. */
  versionStarts?: number[]
  /** Whether a period or a filter applies. */
  isFiltered: boolean
}

const UNRANKED_REASONS = ['otherVersion', 'notCounted'] as const

function averageTime(rides: ComparedPerformance[]) {
  return rides.reduce((sum, p) => sum + p.elapsed_time_s, 0) / rides.length
}

function timeTrend(rides: ComparedPerformance[]) {
  if (rides.length < 3) return null
  const split = rides.length - Math.min(5, Math.ceil(rides.length / 2))
  const change = averageTime(rides.slice(split)) - averageTime(rides.slice(0, split))
  if (change === 0) return null
  return change < 0 ? 'improving' : 'declining'
}

function isBestTime(ride: ComparedPerformance, best: number | null) {
  return ride.counts && ride.elapsed_time_s === best
}

function performancePoint(p: ComparedPerformance, bestTime: number | null, textColor: string) {
  const isBest = isBestTime(p, bestTime)
  return {
    value: [new Date(p.started_at).getTime(), p.elapsed_time_s],
    symbol: 'circle',
    symbolSize: isBest ? 12 : 10,
    itemStyle: p.counts
      ? { color: isBest ? '#FFD700' : textColor }
      : { color: 'transparent', borderColor: textColor, borderWidth: 2 },
    emphasis: {
      symbolSize: isBest ? 15 : 13,
      itemStyle: {
        color: isBest ? '#FFD700' : '#ef4444',
        borderWidth: isBest ? 1.5 : 0,
        borderColor: isBest ? '#d97706' : 'transparent',
      },
    },
  }
}

export function SegmentPerformanceChart({
  performances,
  versionChanges,
  versionStarts,
  isFiltered,
}: SegmentPerformanceChartProps) {
  const navigate = useNavigate()
  const { t, i18n } = useTranslation()
  const language = supportedLanguageFrom(i18n.language)
  const locale = localeForLanguage(language)

  const sorted = useMemo(() => {
    return [...performances].sort((a, b) => new Date(a.started_at).getTime() - new Date(b.started_at).getTime())
  }, [performances])

  const counting = useMemo(() => sorted.filter(p => p.counts), [sorted])
  const bestTime = useMemo(() => ownBestTime(counting), [counting])
  const avgTime = counting.length ? Math.round(averageTime(counting)) : null
  const trend = timeTrend(counting)
  const openPoints = UNRANKED_REASONS.filter(reason => sorted.some(p => p.unranked === reason))
  const changes = useMemo(() => {
    const [first, last] = [sorted.at(0), sorted.at(-1)].map(p => Date.parse(p?.started_at ?? ''))
    return versionChanges.filter(ts => ts >= first && ts <= last)
  }, [sorted, versionChanges])

  const containerRef = useECharts(
    theme => {
      if (sorted.length === 0) return {}

      const timeData = sorted.map(p => performancePoint(p, bestTime, theme.textColor))
      const minTime = timeData[0].value[0]
      const maxTime = timeData[timeData.length - 1].value[0]
      // Within half a year several ticks fall into the same month.
      const tickFormat: Intl.DateTimeFormatOptions =
        maxTime - minTime < 180 * 24 * 60 * 60 * 1000
          ? { day: 'numeric', month: 'short' }
          : { month: 'short', year: '2-digit' }

      return {
        tooltip: {
          trigger: 'item',
          confine: true,
          formatter: (params: { seriesIndex: number; dataIndex: number }) => {
            if (params.seriesIndex !== 0) return ''
            const perf = sorted[params.dataIndex]
            if (!perf) return ''
            const dateStr = fmtPerformanceDay(perf, locale)
            const title = perf.title || sportLabel(perf.sport_type, perf.sub_type, { language })
            const label = perf.unranked
              ? t(`segmentDetail.comparison.${perf.unranked}`)
              : isBestTime(perf, bestTime)
                ? t('segmentsList.performance.best')
                : ''
            return [dateStr, `<b>${fmtDuration(perf.elapsed_time_s)}</b>`, escapeHtml(title), escapeHtml(label)]
              .filter(Boolean)
              .join('<br/>')
          },
        },
        grid: { left: 60, right: 20, top: 20, bottom: 50 },
        xAxis: {
          type: 'time',
          min: minTime,
          max: maxTime,
          axisLabel: {
            formatter: (v: number) => fmtDate(v, tickFormat, undefined, locale),
            fontSize: 10,
            rotate: 30,
            hideOverlap: true,
          },
        },
        yAxis: {
          type: 'value',
          name: t('segmentsList.leaderboard.columns.time'),
          axisLabel: { formatter: (v: number) => fmtDuration(v) },
          splitLine: { lineStyle: { color: theme.gridLineColor } },
        },
        series: [
          {
            type: 'scatter',
            data: timeData,
            markLine: {
              symbol: 'none',
              silent: true,
              lineStyle: { type: 'dashed', color: theme.textColor },
              label: { show: false },
              data: changes.map(ts => ({ xAxis: ts })),
            },
            symbolSize: 10,
            emphasis: { scale: false },
          },
          {
            type: 'line',
            data:
              avgTime === null
                ? []
                : [
                    [minTime, avgTime],
                    [maxTime, avgTime],
                  ],
            lineStyle: {
              type: 'dashed',
              color:
                getComputedStyle(document.documentElement).getPropertyValue('--color-accent-DEFAULT').trim() ||
                '#f97316',
              width: 1.5,
            },
            symbol: 'none',
            tooltip: { show: false },
          },
        ],
      } as EChartsCoreOption
    },
    [sorted, bestTime, avgTime, changes, locale, language, t],
    chart => {
      const handler = (params: any) => {
        if (params.seriesIndex === 0) {
          const perf = sorted[params.dataIndex]
          if (perf) navigate(`/activities/${perf.activity_id}`)
        }
      }
      chart.on('click', handler)
      return () => chart.off('click', handler)
    },
  )

  return (
    <div className="h-full border border-neutral-200 dark:border-neutral-800 rounded-lg p-4">
      <div className="flex flex-wrap justify-between items-center gap-2 mb-4">
        <h3 className="text-lg font-semibold text-neutral-900 dark:text-neutral-100">
          {t('segmentsList.performance.title')}
        </h3>
        {bestTime !== null && avgTime !== null ? (
          <div className="flex flex-wrap items-center gap-x-4 gap-y-1 text-sm text-neutral-500 dark:text-neutral-400">
            {trend === 'improving' && (
              <span className="text-green-600 dark:text-green-400">
                &#8599; {t('segmentsList.performance.improving')}
              </span>
            )}
            {trend === 'declining' && (
              <span className="text-orange-500">&#8600; {t('segmentsList.performance.declining')}</span>
            )}
            <span>
              {t('segmentsList.performance.best')}:{' '}
              <b className="text-yellow-600 dark:text-yellow-400">{fmtDuration(bestTime)}</b>
            </span>
            <span>&#216; {fmtDuration(avgTime)}</span>
          </div>
        ) : (
          <p className="text-sm text-neutral-500 dark:text-neutral-400">
            {isFiltered ? t('segmentDetail.comparison.emptySelection') : t('segmentDetail.comparison.empty')}
          </p>
        )}
      </div>
      {sorted.length > 0 && <div ref={containerRef} className="h-80 w-full lg:h-60" />}
      {(changes.length > 0 || openPoints.length > 0) && (
        <div className="mt-2 flex flex-wrap gap-x-4 gap-y-1 text-xs text-neutral-500 dark:text-neutral-400">
          {openPoints.map(reason => (
            <span key={reason} className="inline-flex items-center gap-1.5">
              <span aria-hidden className="h-2.5 w-2.5 rounded-full border-2 border-current" />
              {t(`segmentDetail.comparison.${reason}`)}
            </span>
          ))}
          {changes.length > 0 && (
            <span className="inline-flex items-center gap-1.5">
              <span aria-hidden className="h-3 border-l border-dashed border-current" />
              {t('segmentDetail.comparison.change', {
                date: changes
                  .map(ts => formatVersionInstant(ts, versionStarts ?? versionChanges, { locale }))
                  .join(', '),
              })}
            </span>
          )}
        </div>
      )}
    </div>
  )
}
