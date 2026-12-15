import { useMemo, useCallback } from 'react'
import { useTranslation } from 'react-i18next'
import { useECharts } from '@/hooks/useECharts'
import { getSegmentGroup } from '@/lib/sportTaxonomy'
import { paceDisplayUnit, paceToDisplayValue, speedDisplayUnit, speedToDisplayValue } from '@/lib/units'
import { escapeHtml } from '@/lib/html'
import { hasValidData } from './chartData'
import { getChartAxis, buildSplitMarkLines } from './timeline'
import { setupChartInteractions, type TimelinePanelProps } from './chartInteractions'
import { buildTooltipPosLine, timelineOptions, indexedTooltip, lineMarkers } from './chartOptions'

/** 30-sample simple moving average — smooths noisy per-second pace data. */
function sma(arr: number[], window = 30): number[] {
  const result = new Array(arr.length).fill(NaN)
  let sum = 0,
    count = 0
  for (let i = 0; i < arr.length; i++) {
    if (!isNaN(arr[i])) {
      sum += arr[i]
      count++
    }
    if (i >= window) {
      if (!isNaN(arr[i - window])) {
        sum -= arr[i - window]
        count--
      }
    }
    if (count > 0) result[i] = sum / count
  }
  return result
}

/** Format a pace value as "m:ss unit" for tooltip display. */
function formatMinutePace(minutes: number, unit: string): string {
  if (isNaN(minutes) || !isFinite(minutes) || minutes <= 0) return '—'
  const min = Math.floor(minutes)
  const sec = Math.round((minutes - min) * 60)
  if (sec >= 60) {
    return `${min + 1}:00\u202f${unit}`
  }
  return `${min}:${sec.toString().padStart(2, '0')}\u202f${unit}`
}

const COLOR_PACE = '#3B82F6'
const COLOR_GARMIN_GAP = '#F59E0B'
const COLOR_RE3_GAP = '#10B981'
const COLOR_COROS_EFFORT = '#06B6D4'

interface SpeedPaceChartPanelProps extends TimelinePanelProps {
  speedMode: 'speed' | 'pace'
  onSpeedModeChange: (mode: 'speed' | 'pace') => void
  sportType: string
}

export function SpeedPaceChartPanel(props: SpeedPaceChartPanelProps) {
  const { data, speedMode, onSpeedModeChange, sportType, xMode, unitOptions, splitMarkers } = props
  const { t } = useTranslation()
  const segGroup = getSegmentGroup(sportType)
  const isRowingSport = sportType === 'rowing'
  const isSwimSport = segGroup === 'swim'
  const paceDistanceM = isRowingSport ? 500 : isSwimSport ? 100 : 1000
  const paceSmoothed = useMemo(() => {
    if (speedMode !== 'pace') return null
    const maxPace = 30
    const raw = data.speedMs.map(ms => {
      if (!ms || ms <= 0 || !isFinite(ms)) return NaN
      const p = paceDistanceM / ms / 60
      return p > maxPace ? NaN : p
    })
    return sma(raw)
  }, [data, speedMode, paceDistanceM])

  const comparisons = useMemo(() => {
    if (speedMode !== 'pace') return []
    return [
      { name: 'Garmin GAP', color: COLOR_GARMIN_GAP, values: data.garminGapMinKm },
      { name: 'RE3 GAP', color: COLOR_RE3_GAP, values: data.re3Gap },
      { name: 'Stryd NGP', color: '#a855f7', values: data.strydNgpMinKm, style: { symbol: 'none', z: 1 } },
      { name: 'Coros Effort Pace', color: COLOR_COROS_EFFORT, values: data.corosEffortPaceMinKm },
    ]
      .filter(line => hasValidData(line.values))
      .map(line => {
        // Comparisons arrive in min/km. Match the primary series before scaling the axis or formatting tooltips.
        const values = sma(line.values)
        if (paceDistanceM !== 1000) {
          for (let i = 0; i < values.length; i++) values[i] *= paceDistanceM / 1000
        }
        return { ...line, values }
      })
  }, [data, speedMode, paceDistanceM])

  const displaySpeedUnit = speedDisplayUnit(unitOptions.units)
  const paceUnit = isRowingSport ? 'min/500m' : isSwimSport ? 'min/100m' : paceDisplayUnit(unitOptions.units)
  const displayPaceMinutes = useCallback(
    (minutes: number) => (isRowingSport || isSwimSport ? minutes : paceToDisplayValue(minutes * 60, unitOptions.units)),
    [isRowingSport, isSwimSport, unitOptions],
  )
  const speedLabel = t('activityCharts.labels.speed')
  const paceLabel = t('activityCharts.labels.pace')

  const containerRef = useECharts(
    () => {
      const { xData } = getChartAxis(data, xMode)

      const mlData = buildSplitMarkLines(splitMarkers, xMode)

      if (speedMode === 'speed') {
        const speedAt = (idx: number) =>
          Number.isFinite(data.speedMs[idx])
            ? speedToDisplayValue(data.speedMs[idx], unitOptions.units)
            : data.speed[idx]

        return {
          ...timelineOptions(props, t, { imageName: speedLabel, title: `${speedLabel} (${displaySpeedUnit})` }),
          tooltip: indexedTooltip(idx => {
            const v = speedAt(idx)
            const posLine = buildTooltipPosLine(xData[idx], xMode, data, unitOptions)
            let html = `<div style="line-height:1.75;min-width:130px">`
            html += `<div style="color:#888;font-size:11px;margin-bottom:1px">${posLine}</div>`
            if (!isNaN(v))
              html += `<div style="font-size:13px;color:#3b82f6"><strong>${v.toFixed(1)}\u202f${escapeHtml(displaySpeedUnit)}</strong></div>`
            return html + '</div>'
          }),

          yAxis: {
            type: 'value',
            axisLabel: { fontSize: 11, color: '#666', margin: 8 },
            splitLine: { lineStyle: { color: '#eee', type: 'dashed' } },
            axisLine: { show: false },
            axisTick: { show: false },
          },

          series: [
            {
              type: 'line',
              data: xData.map((x, i) => [x, speedAt(i)]),
              showSymbol: false,
              sampling: 'lttb',
              lineStyle: { width: 1.5, color: '#3b82f6' },
              itemStyle: { color: '#3b82f6' },
              connectNulls: false,
              ...lineMarkers(mlData),
            },
          ],
        }
      }

      // Pace mode
      const primary = paceSmoothed!

      // Compute y-axis range WITHOUT spreading arrays into Math.min/max.
      // Concatenated smoothed arrays can easily exceed 100k entries (24h activity × 5 series).
      let pmMin = Infinity
      let pmMax = -Infinity
      const includeRange = (arr: number[]) => {
        for (let i = 0; i < arr.length; i++) {
          const v = Number.isFinite(arr[i]) ? displayPaceMinutes(arr[i]) : arr[i]
          if (Number.isFinite(v) && v > 0 && v < 30) {
            if (v < pmMin) pmMin = v
            if (v > pmMax) pmMax = v
          }
        }
      }
      includeRange(primary)
      for (const comparison of comparisons) includeRange(comparison.values)
      const hasAnyPm = pmMin !== Infinity
      const yMin = hasAnyPm ? Math.max(0, Math.floor(pmMin * 10) / 10 - 0.5) : 0
      const yMax = hasAnyPm ? Math.ceil(pmMax * 10) / 10 + 0.5 : 15

      const xy = (values: number[]) => values.map((v, i) => [xData[i], Number.isFinite(v) ? displayPaceMinutes(v) : v])

      const paceLine = (name: string, color: string, values: number[]) => ({
        type: 'line',
        name,
        data: xy(values),
        showSymbol: false,
        sampling: 'lttb',
        lineStyle: { width: 1.5, color },
        itemStyle: { color },
        connectNulls: false,
      })
      const series = [
        { ...paceLine(paceLabel, COLOR_PACE, primary), ...lineMarkers(mlData) },
        ...comparisons.map(({ name, color, values, style }) => ({ ...paceLine(name, color, values), ...style })),
      ]

      return {
        ...timelineOptions(props, t, { imageName: `${paceLabel} (${paceUnit})`, title: `${paceLabel} (${paceUnit})` }),
        tooltip: indexedTooltip(idx => {
          const posLine = buildTooltipPosLine(xData[idx], xMode, data, unitOptions)
          let html = `<div style="line-height:1.75;min-width:180px">`
          html += `<div style="color:#888;font-size:11px;margin-bottom:1px">${posLine}</div>`
          const pv = displayPaceMinutes(primary[idx])
          if (!isNaN(pv)) {
            // Primary pace: sport-specific unit
            let min = Math.floor(pv)
            let sec = Math.round((pv - min) * 60)
            if (sec >= 60) {
              min += 1
              sec = 0
            }
            html += `<div style="font-size:13px;color:${COLOR_PACE}"><strong>${min}:${sec.toString().padStart(2, '0')}\u202f${escapeHtml(paceUnit)}</strong> ${escapeHtml(paceLabel)}</div>`
          }
          for (const { name, color, values } of comparisons) {
            if (isNaN(values[idx])) continue
            const pace = formatMinutePace(displayPaceMinutes(values[idx]), paceUnit)
            html += `<div style="font-size:13px;color:${color}"><strong>${escapeHtml(pace)}</strong> ${escapeHtml(name)}</div>`
          }
          return html + '</div>'
        }),

        yAxis: {
          type: 'value',
          inverse: true,
          min: yMin,
          max: yMax,
          axisLabel: {
            fontSize: 11,
            color: '#666',
            margin: 8,
            formatter: (v: number) => {
              const min = Math.floor(v)
              const sec = Math.round((v - min) * 60)
              return `${min}:${sec.toString().padStart(2, '0')}`
            },
          },
          splitLine: { lineStyle: { color: '#eee', type: 'dashed' } },
          axisLine: { show: false },
          axisTick: { show: false },
        },

        series,
      }
    },
    [data, speedMode, sportType, xMode, splitMarkers, paceSmoothed, comparisons, paceLabel, speedLabel, unitOptions, t],
    chart => setupChartInteractions(chart, props),
  )

  return (
    <div className="rounded-xl border border-neutral-200 dark:border-neutral-800 overflow-hidden">
      <div className="flex items-center gap-3 px-3 py-1.5 border-b border-neutral-100 dark:border-neutral-800/60">
        {speedMode === 'pace' ? (
          <>
            <div className="flex items-center gap-1.5">
              <span
                className="inline-block w-2.5 h-2.5 rounded-full flex-shrink-0"
                style={{ backgroundColor: COLOR_PACE }}
              />
              <span className="text-xs font-medium text-neutral-600 dark:text-neutral-400">{paceLabel}</span>
            </div>
            {comparisons.map(({ name, color }) => (
              <div key={name} className="flex items-center gap-1.5">
                <span
                  className="inline-block w-2.5 h-2.5 rounded-full flex-shrink-0"
                  style={{ backgroundColor: color }}
                />
                <span className="text-xs font-medium text-neutral-600 dark:text-neutral-400">{name}</span>
              </div>
            ))}
          </>
        ) : (
          <div className="flex items-center gap-1.5">
            <span
              className="inline-block w-2.5 h-2.5 rounded-full flex-shrink-0"
              style={{ backgroundColor: '#3b82f6' }}
            />
            <span className="text-xs font-medium text-neutral-600 dark:text-neutral-400">
              {speedLabel}{' '}
              <span className="font-normal text-neutral-400 dark:text-neutral-600">({displaySpeedUnit})</span>
            </span>
          </div>
        )}
        <div
          role="radiogroup"
          aria-label={t('activityCharts.speedFormat')}
          className="ml-auto inline-flex rounded-lg border border-neutral-200 dark:border-neutral-700 text-xs overflow-hidden"
        >
          <button
            role="radio"
            aria-checked={speedMode === 'pace'}
            onClick={() => onSpeedModeChange('pace')}
            className={`px-2.5 py-0.5 cursor-pointer transition-colors ${
              speedMode === 'pace'
                ? 'bg-accent-DEFAULT text-white'
                : 'hover:bg-neutral-100 dark:hover:bg-neutral-800 text-neutral-600 dark:text-neutral-400'
            }`}
          >
            {paceLabel}
          </button>
          <button
            role="radio"
            aria-checked={speedMode === 'speed'}
            onClick={() => onSpeedModeChange('speed')}
            className={`px-2.5 py-0.5 cursor-pointer transition-colors ${
              speedMode === 'speed'
                ? 'bg-accent-DEFAULT text-white'
                : 'hover:bg-neutral-100 dark:hover:bg-neutral-800 text-neutral-600 dark:text-neutral-400'
            }`}
          >
            {t('activityCharts.labels.speed')}
          </button>
        </div>
      </div>
      <div ref={containerRef} className="h-[180px] w-full" />
    </div>
  )
}
