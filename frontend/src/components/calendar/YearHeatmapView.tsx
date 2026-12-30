import { useMemo, useRef, useEffect } from 'react'
import { useTranslation } from 'react-i18next'
import * as echarts from 'echarts/core'
import type { EChartsCoreOption } from 'echarts/core'
import { HeatmapChart } from 'echarts/charts'
import { CalendarComponent, TooltipComponent, VisualMapComponent } from 'echarts/components'
import { CanvasRenderer } from 'echarts/renderers'
import type { PMCDataPoint } from '@/api/stats'
import { useTheme } from '@/lib/theme'
import { fmtDay, fmtNumber } from '@/lib/format'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { dateKey } from './calendarDates'

echarts.use([HeatmapChart, CalendarComponent, TooltipComponent, VisualMapComponent, CanvasRenderer])

interface YearHeatmapProps {
  load: PMCDataPoint[]
  year: number
}

export default function YearHeatmapView({ load, year }: YearHeatmapProps) {
  const isDark = useTheme().theme === 'dark'
  const { t, i18n } = useTranslation()
  const containerRef = useRef<HTMLDivElement>(null)
  const language = supportedLanguageFrom(i18n.language)

  // Compute daily TSS sums for the year
  const heatmapData = useMemo(() => {
    const loadByDate = new Map(load.map(day => [day.date, day.tss]))
    const data: [string, number][] = []
    const start = new Date(year, 0, 1)
    const end = new Date(year, 11, 31)
    const current = new Date(start)
    while (current <= end) {
      const key = dateKey(current)
      data.push([key, Math.round(loadByDate.get(key) ?? 0)])
      current.setDate(current.getDate() + 1)
    }
    return data
  }, [load, year])

  const maxTSS = useMemo(() => {
    let max = 0
    for (const [, val] of heatmapData) {
      if (val > max) max = val
    }
    return Math.max(max, 100)
  }, [heatmapData])

  useEffect(() => {
    if (!containerRef.current) return

    const chart = echarts.init(containerRef.current, undefined, { renderer: 'canvas' })

    const textColor = isDark ? '#999' : '#666'
    const borderColor = isDark ? '#262626' : '#fff'

    const option: EChartsCoreOption = {
      tooltip: {
        position: 'top',
        formatter: (params: unknown) => {
          const p = params as { value: [string, number] }
          if (!p.value) return ''
          return `${fmtDay(p.value[0])}<br/>TSS: <strong>${fmtNumber(p.value[1], 0)}</strong>`
        },
      },
      visualMap: {
        min: 0,
        max: maxTSS,
        calculable: true,
        orient: 'horizontal',
        left: 'center',
        top: 0,
        inRange: {
          color: isDark ? ['#1a1a2e', '#f97316', '#ef4444'] : ['#fef3c7', '#f97316', '#dc2626'],
        },
        textStyle: { color: textColor, fontSize: 11 },
      },
      calendar: {
        top: 60,
        left: 40,
        right: 20,
        cellSize: ['auto', 16],
        range: String(year),
        itemStyle: {
          borderWidth: 2,
          borderColor: borderColor,
        },
        dayLabel: {
          nameMap: Object.values(
            t('calendar.weekdaysShortSundayFirst', { returnObjects: true }) as Record<string, string>,
          ),
          color: textColor,
          fontSize: 10,
        },
        monthLabel: {
          nameMap: Object.values(t('calendar.monthsShort', { returnObjects: true }) as Record<string, string>),
          color: textColor,
          fontSize: 11,
        },
        yearLabel: { show: false },
        splitLine: {
          lineStyle: { color: isDark ? '#404040' : '#d4d4d4' },
        },
      },
      series: [
        {
          type: 'heatmap',
          coordinateSystem: 'calendar',
          data: heatmapData,
        },
      ],
    }

    chart.setOption(option)

    const observer = new ResizeObserver(() => chart.resize())
    observer.observe(containerRef.current)

    return () => {
      observer.disconnect()
      chart.dispose()
    }
  }, [heatmapData, maxTSS, year, t, language, isDark])

  return (
    <div className="rounded-xl border border-neutral-200 dark:border-neutral-800 overflow-hidden">
      <div className="p-4">
        <h2 className="text-sm font-medium text-neutral-700 dark:text-neutral-300 mb-1">
          {t('calendar.heatmap.title', { year })}
        </h2>
        {/* TSS info text */}
        <p className="text-[10px] text-neutral-400 dark:text-neutral-500 mb-3">{t('calendar.heatmap.description')}</p>
        <div ref={containerRef} className="h-[220px] w-full" />
      </div>
    </div>
  )
}
