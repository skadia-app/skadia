import { useMemo } from 'react'
import { useTranslation } from 'react-i18next'
import { useECharts } from '@/hooks/useECharts'
import { type StreamPoint } from '@/api/types'
import { fmtNumber } from '@/lib/format'

// Power phase averages for gauge diagram (pedal analytics)
// Uses circular mean (atan2) because start angles cluster around 350°/0° boundary —
// arithmetic mean of [350°, 5°] = 177° (wrong), circular mean = 357° (correct).
export function computePowerPhaseAvg(streams: StreamPoint[]): PowerPhaseAvg | null {
  const pts = streams.filter(s => s.left_power_phase_start_deg != null && s.right_power_phase_start_deg != null)
  if (pts.length === 0) return null
  const circAvg = (arr: (number | undefined | null)[]) => {
    const valid = arr.filter((v): v is number => v != null)
    if (valid.length === 0) return 0
    const sinSum = valid.reduce((s, a) => s + Math.sin((a * Math.PI) / 180), 0)
    const cosSum = valid.reduce((s, a) => s + Math.cos((a * Math.PI) / 180), 0)
    let mean = (Math.atan2(sinSum / valid.length, cosSum / valid.length) * 180) / Math.PI
    if (mean < 0) mean += 360
    return mean
  }
  // Balance: arithmetic mean is fine (0-100 range, no wrap)
  const balances = pts.map(s => s.left_right_balance).filter((v): v is number => v != null)
  const avgBal = balances.length > 0 ? balances.reduce((a, b) => a + b, 0) / balances.length : null
  return {
    leftStart: circAvg(pts.map(s => s.left_power_phase_start_deg)),
    leftEnd: circAvg(pts.map(s => s.left_power_phase_end_deg)),
    leftPeakStart: circAvg(pts.map(s => s.left_power_phase_peak_start_deg)),
    leftPeakEnd: circAvg(pts.map(s => s.left_power_phase_peak_end_deg)),
    rightStart: circAvg(pts.map(s => s.right_power_phase_start_deg)),
    rightEnd: circAvg(pts.map(s => s.right_power_phase_end_deg)),
    rightPeakStart: circAvg(pts.map(s => s.right_power_phase_peak_start_deg)),
    rightPeakEnd: circAvg(pts.map(s => s.right_power_phase_peak_end_deg)),
    leftBalance: avgBal,
  }
}

interface PowerPhaseAvg {
  leftStart: number
  leftEnd: number
  leftPeakStart: number
  leftPeakEnd: number
  rightStart: number
  rightEnd: number
  rightPeakStart: number
  rightPeakEnd: number
  leftBalance: number | null
}

type GaugeOption = Record<string, unknown>

/**
 * Build a single gauge series option. For the power-phase visualization we build
 * TWO overlayed series per side (full ring width:22, peak ring width:16) — the caller
 * invokes this twice and passes `isPeakOverlay:true` for the inner one.
 */
function buildGaugeOption(
  startDeg: number,
  endDeg: number,
  fullColor: string,
  ringColor: string,
  label: string,
  balance: string | null,
  isPeakOverlay: boolean = false,
): GaugeOption {
  return {
    type: 'gauge',
    center: ['50%', '50%'],
    radius: '90%',
    startAngle: 90,
    endAngle: -270,
    min: 0,
    max: 360,
    splitNumber: 4,
    pointer: { show: false },
    progress: { show: false },
    axisTick: { show: false },
    splitLine: isPeakOverlay
      ? { show: false }
      : {
          show: true,
          length: 8,
          distance: 2,
          lineStyle: { width: 2, color: '#737373' },
        },
    axisLabel: isPeakOverlay
      ? { show: false }
      : {
          show: true,
          distance: 35,
          fontSize: 10,
          color: '#a3a3a3',
          formatter: (value: number) => {
            if (value === 0) return 'TDC'
            if (value === 180) return 'BDC'
            return ''
          },
        },
    title: isPeakOverlay
      ? { show: false }
      : {
          show: true,
          offsetCenter: [0, balance ? '-15%' : '0%'],
          fontSize: 13,
          fontWeight: 'bold',
          color: '#737373',
        },
    detail:
      balance && !isPeakOverlay
        ? {
            show: true,
            offsetCenter: [0, '10%'],
            fontSize: 12,
            color: '#a3a3a3',
            formatter: balance,
          }
        : { show: false },
    data: [{ name: label, value: 0 }],
    axisLine: {
      lineStyle: {
        width: isPeakOverlay ? 16 : 22,
        color: buildGaugeColors(startDeg, endDeg, fullColor, ringColor),
      },
    },
  }
}

function buildGaugeColors(startDeg: number, endDeg: number, color: string, ring: string): [number, string][] {
  // Handle wrap-around (e.g. 346° → 201°)
  const s = startDeg / 360
  const e = endDeg > startDeg ? endDeg / 360 : 1 // if wraps, fill to end
  const colors: [number, string][] = []

  if (endDeg > startDeg) {
    // No wrap: ring → active → ring
    if (s > 0) colors.push([s, ring])
    colors.push([e, color])
    if (e < 1) colors.push([1, ring])
  } else {
    // Wrap-around: active → ring → active
    colors.push([endDeg / 360, color])
    if (endDeg / 360 < s) colors.push([s, ring])
    colors.push([1, color])
  }
  return colors
}

export function PowerPhaseGaugePanel({
  phaseData,
  streams,
  hoverIdx,
}: {
  phaseData: PowerPhaseAvg
  streams: StreamPoint[]
  hoverIdx: number | null
}) {
  const { t } = useTranslation()
  // Live data: use hovered stream point, or fall back to averages
  const liveData = useMemo<PowerPhaseAvg>(() => {
    if (hoverIdx == null || hoverIdx < 0 || hoverIdx >= streams.length) return phaseData
    const s = streams[hoverIdx]
    if (s.left_power_phase_start_deg == null) return phaseData
    return {
      leftStart: s.left_power_phase_start_deg ?? phaseData.leftStart,
      leftEnd: s.left_power_phase_end_deg ?? phaseData.leftEnd,
      leftPeakStart: s.left_power_phase_peak_start_deg ?? phaseData.leftPeakStart,
      leftPeakEnd: s.left_power_phase_peak_end_deg ?? phaseData.leftPeakEnd,
      rightStart: s.right_power_phase_start_deg ?? phaseData.rightStart,
      rightEnd: s.right_power_phase_end_deg ?? phaseData.rightEnd,
      rightPeakStart: s.right_power_phase_peak_start_deg ?? phaseData.rightPeakStart,
      rightPeakEnd: s.right_power_phase_peak_end_deg ?? phaseData.rightPeakEnd,
      leftBalance: s.left_right_balance ?? phaseData.leftBalance,
    }
  }, [hoverIdx, streams, phaseData])

  const containerRef = useECharts(() => {
    const d = liveData
    const isDark = document.documentElement.classList.contains('dark')
    const ringColor = isDark ? '#404040' : '#e5e5e5'
    const balL = d.leftBalance != null ? `${fmtNumber(d.leftBalance, 0)}%` : null
    const balR = d.leftBalance != null ? `${fmtNumber(100 - d.leftBalance, 0)}%` : null
    const isLive = hoverIdx != null

    const leftFull = buildGaugeOption(
      d.leftStart,
      d.leftEnd,
      '#34d399',
      ringColor,
      t('activityCharts.sides.leftShort'),
      balL,
    )
    const leftPeak = buildGaugeOption(d.leftPeakStart, d.leftPeakEnd, '#10b981', 'transparent', '', null, true)
    const rightFull = buildGaugeOption(
      d.rightStart,
      d.rightEnd,
      '#60a5fa',
      ringColor,
      t('activityCharts.sides.rightShort'),
      balR,
    )
    const rightPeak = buildGaugeOption(d.rightPeakStart, d.rightPeakEnd, '#3b82f6', 'transparent', '', null, true)

    // Two gauges side by side — center in upper 75% to leave room for labels below
    const cy = '44%'
    const r = '70%'
    leftFull.center = ['25%', cy]
    leftFull.radius = r
    leftPeak.center = ['25%', cy]
    leftPeak.radius = r
    rightFull.center = ['75%', cy]
    rightFull.radius = r
    rightPeak.center = ['75%', cy]
    rightPeak.radius = r

    return {
      animation: false,
      title: {
        text: isLive ? t('activityCharts.powerPhasesLive') : t('activityCharts.powerPhasesAverage'),
        left: 4,
        top: 4,
        textStyle: { fontSize: 11, fontWeight: 500, color: isLive ? '#10b981' : '#888' },
      },
      toolbox: {
        feature: {
          saveAsImage: {
            title: t('activityCharts.saveAsImage'),
            pixelRatio: 2,
            name: t('activityCharts.labels.powerPhase'),
          },
        },
      },
      series: [leftFull, leftPeak, rightFull, rightPeak],
    }
  }, [liveData, hoverIdx, t])

  const d = liveData
  const ppLabel = t('activityCharts.powerPhaseLabels.pp')
  const peakLabel = t('activityCharts.powerPhaseLabels.peak')

  return (
    <div className="rounded-xl border border-neutral-200 dark:border-neutral-800 overflow-hidden">
      <div ref={containerRef} className="h-[240px] w-full" />
      {/* Degree labels below */}
      <div className="flex justify-around text-center -mt-1 mb-1">
        <div className="text-xs text-neutral-500 dark:text-neutral-400">
          <div>
            {ppLabel} {fmtNumber(d.leftStart, 0)}°–{fmtNumber(d.leftEnd, 0)}°
          </div>
          <div className="text-[10px] text-neutral-400 dark:text-neutral-500">
            {peakLabel} {fmtNumber(d.leftPeakStart, 0)}°–{fmtNumber(d.leftPeakEnd, 0)}°
          </div>
        </div>
        <div className="text-xs text-neutral-500 dark:text-neutral-400">
          <div>
            {ppLabel} {fmtNumber(d.rightStart, 0)}°–{fmtNumber(d.rightEnd, 0)}°
          </div>
          <div className="text-[10px] text-neutral-400 dark:text-neutral-500">
            {peakLabel} {fmtNumber(d.rightPeakStart, 0)}°–{fmtNumber(d.rightPeakEnd, 0)}°
          </div>
        </div>
      </div>
      {/* Legend */}
      <div className="flex justify-center gap-6 text-xs text-neutral-500">
        <div className="flex items-center gap-1.5">
          <span className="inline-block w-3 h-3 rounded-sm" style={{ background: '#10b981' }} />
          {t('activityCharts.powerPhaseLegend.left')}
        </div>
        <div className="flex items-center gap-1.5">
          <span className="inline-block w-3 h-3 rounded-sm" style={{ background: '#3b82f6' }} />
          {t('activityCharts.powerPhaseLegend.right')}
        </div>
      </div>
    </div>
  )
}
