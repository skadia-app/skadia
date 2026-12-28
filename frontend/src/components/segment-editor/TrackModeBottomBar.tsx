// frontend/src/components/segment-editor/TrackModeBottomBar.tsx
import { useEffect, useMemo, useRef, useState } from 'react'
import * as echarts from 'echarts/core'
import { useTranslation } from 'react-i18next'
import { LineChart } from 'echarts/charts'
import {
  GridComponent,
  BrushComponent,
  ToolboxComponent,
  TooltipComponent,
  DataZoomComponent,
} from 'echarts/components'
import { CanvasRenderer } from 'echarts/renderers'
import { ArrowLeftRight, ZoomOut } from 'lucide-react'
import { useECharts, type EChartsTheme } from '@/hooks/useECharts'
import { useRangeBrush } from '@/hooks/useRangeBrush'
import { haversineM } from '@/lib/geoUtils'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { cn, findClosestIdx } from '@/lib/utils'
import { DualRangeSlider } from './DualRangeSlider'
import { EDIT_COLOR } from './editorColors'
import { BarButton, SegmentEditorBar, type SegmentEditorBarActions } from './SegmentEditorBar'

echarts.use([
  LineChart,
  GridComponent,
  BrushComponent,
  ToolboxComponent,
  TooltipComponent,
  DataZoomComponent,
  CanvasRenderer,
])

export interface TrackPoint {
  lat: number
  lng: number
  time?: string
  elevation?: number | null
}

export interface TrackModeBottomBarProps extends SegmentEditorBarActions {
  trackPoints: TrackPoint[]
  range: [number, number]
  onRangeChange: (r: [number, number]) => void
  onCommitRange: (r: [number, number]) => void // Fires on mouse-up or keyboard commit and triggers map fitBounds.
  onReverse: () => void
  /** Selects the whole track again. The details stay. */
  onReset: () => void
  /** Resets selection, direction and all details. */
  onResetAll: () => void
  /** Fired when the hover position on the chart changes. index = track-point index (0-based), null = no hover. */
  onHover?: (index: number | null) => void
}

export function useTrackRange({
  trackPoints,
  range,
  onRangeChange,
  onCommitRange,
  onHover,
}: Pick<TrackModeBottomBarProps, 'trackPoints' | 'range' | 'onRangeChange' | 'onCommitRange' | 'onHover'>) {
  const { t } = useTranslation()
  const { formatDistanceCompact, formatElevation } = useUnitFormatters()
  const chartInstanceRef = useRef<echarts.ECharts | null>(null)
  // Whether the X-axis is currently zoomed.
  const [isZoomed, setIsZoomed] = useState(false)

  // Compute elevation series and cumulative distance-per-index for chart coordinates.
  const { elevationSeries, hasElevation, cumulativeKm } = useMemo(() => {
    const elev = trackPoints.map(p => p.elevation ?? null)
    const has = elev.some(e => e != null)
    const km: number[] = [0]
    for (let i = 1; i < trackPoints.length; i++) {
      const a = trackPoints[i - 1]
      const b = trackPoints[i]
      km.push(km[i - 1] + haversineM(a.lat, a.lng, b.lat, b.lng) / 1000)
    }
    return { elevationSeries: elev, hasElevation: has, cumulativeKm: km }
  }, [trackPoints])

  // The listeners of the chart stay attached while these change.
  const onCommitRangeRef = useRef(onCommitRange)
  onCommitRangeRef.current = onCommitRange
  const onHoverRef = useRef(onHover)
  onHoverRef.current = onHover

  const { setRange, moveEnd } = useRangeBrush({ totalPoints: trackPoints.length, range, onChange: onRangeChange })

  /** Shows the range as the selection of the chart. */
  const showRange = (chart: echarts.ECharts) =>
    chart.dispatchAction({
      type: 'brush',
      areas: [
        {
          brushType: 'lineX',
          coordRange: [cumulativeKm[range[0]] ?? range[0], cumulativeKm[range[1]] ?? range[1]],
          xAxisIndex: 0,
        },
      ],
    })

  const totalKm = cumulativeKm[trackPoints.length - 1] ?? 1
  const chartOption = ({ textColor, gridLineColor }: EChartsTheme): echarts.EChartsCoreOption => {
    // Y-axis range: tight auto-scale so small elevation changes are visible.
    // Padding = 5 % of the actual elevation range (min 2 m) so even flat tracks
    // get a sensible band instead of a 40-m fixed window.
    const validElev = elevationSeries.filter((e): e is number => e != null)
    const rawMin = validElev.length > 0 ? validElev.reduce((a, b) => Math.min(a, b)) : 0
    const rawMax = validElev.length > 0 ? validElev.reduce((a, b) => Math.max(a, b)) : 10
    const rangePad = Math.max(2, (rawMax - rawMin) * 0.05)
    const yMin = validElev.length > 0 ? Math.floor(rawMin - rangePad) : 0
    const yMax = validElev.length > 0 ? Math.ceil(rawMax + rangePad) : 10

    return {
      backgroundColor: 'transparent',
      animation: false,
      grid: { top: 8, right: 12, bottom: 22, left: 44, containLabel: false },
      xAxis: {
        type: 'value',
        min: 0,
        max: totalKm,
        axisLabel: {
          fontSize: 10,
          color: textColor,
          formatter: (v: number) => formatDistanceCompact(v * 1000),
          showMinLabel: true,
          showMaxLabel: true,
        },
        axisLine: { lineStyle: { color: gridLineColor } },
        splitLine: { show: false },
        axisTick: { show: false },
      },
      yAxis: {
        type: 'value',
        show: hasElevation,
        min: yMin,
        max: yMax,
        axisLabel: {
          fontSize: 10,
          color: textColor,
          formatter: (v: number) => formatElevation(v),
          showMinLabel: false,
          showMaxLabel: true,
        },
        splitLine: { lineStyle: { color: gridLineColor, type: 'dashed' } },
        axisTick: { show: false },
      },
      tooltip: {
        trigger: 'axis',
        axisPointer: {
          type: 'line',
          lineStyle: { color: '#6b7280', width: 1, type: 'dashed' },
        },
        backgroundColor: 'rgba(17,24,39,0.92)',
        borderColor: '#374151',
        borderWidth: 1,
        textStyle: { color: '#f3f4f6', fontSize: 11 },
        formatter: (params: unknown) => {
          const p = params as Array<{ dataIndex: number; value: [number, number] }>
          if (!p || !p[0]) return ''
          const idx = p[0].dataIndex
          const elevVal = elevationSeries[idx]
          const kmVal = cumulativeKm[idx]
          const distanceStr = kmVal != null ? formatDistanceCompact(kmVal * 1000) : '—'
          const elevationStr = elevVal != null ? formatElevation(elevVal) : '—'
          return `<div style="font-size:11px;line-height:1.7"><div style="color:#9ca3af">${distanceStr}</div><div><strong style="color:#f9fafb">${elevationStr}</strong></div></div>`
        },
      },
      brush: {
        xAxisIndex: 0,
        throttleType: 'debounce',
        throttleDelay: 30,
        // transformable: true allows the brush selection to be dragged and resized
        transformable: true,
        brushType: 'lineX',
        brushMode: 'single',
        // inBrush/outOfBrush: while dragging, the selected area stays fully
        // opaque and the rest dims to 30 % — gives clear
        // "dimming" feedback analogous to ActivityCharts brush behaviour.
        inBrush: { colorAlpha: 1, color: EDIT_COLOR },
        outOfBrush: { colorAlpha: 0.25 },
        brushStyle: {
          // Raised border contrast (1→2 px, full opacity) so the brush
          // selection is clearly visible even on very short track segments.
          borderWidth: 2,
          borderColor: EDIT_COLOR,
          color: `${EDIT_COLOR}2E`,
        },
      },
      // The chart zooms to the selection after a drag. Wheel and fingers do not zoom it.
      dataZoom: [{ type: 'inside', xAxisIndex: 0, filterMode: 'none', disabled: true }],
      toolbox: { show: false },
      series: [
        {
          type: 'line',
          data: elevationSeries.map((y, i) => [cumulativeKm[i] ?? i, y ?? 0]),
          showSymbol: false,
          smooth: 0.2,
          lineStyle: { color: EDIT_COLOR, width: 2.0 },
          areaStyle: {
            color: new echarts.graphic.LinearGradient(0, 0, 0, 1, [
              { offset: 0, color: `${EDIT_COLOR}59` },
              { offset: 0.6, color: `${EDIT_COLOR}1F` },
              { offset: 1, color: `${EDIT_COLOR}05` },
            ]),
          },
          emphasis: { disabled: true },
        },
      ],
    }
  }

  const connectChart = (ec: echarts.ECharts) => {
    chartInstanceRef.current = ec
    setIsZoomed(false)
    showRange(ec)

    // Comes once the pointer is lifted. The chart then zooms to the selection.
    ec.on('brushEnd', (p: unknown) => {
      const [startKm, endKm] = (p as { areas?: Array<{ coordRange?: [number, number] }> }).areas?.[0]?.coordRange ?? []
      if (startKm === undefined || endKm === undefined) return
      // A small padding, so that the borders of the selection stay visible.
      const pad = (endKm - startKm) * 0.08
      const start = Math.max(0, ((startKm - pad) / totalKm) * 100)
      const end = Math.min(100, ((endKm + pad) / totalKm) * 100)
      ec.dispatchAction({ type: 'dataZoom', dataZoomIndex: 0, start, end })
      setIsZoomed(start > 0 || end < 100)
      onCommitRangeRef.current(setRange([findClosestIdx(cumulativeKm, startKm), findClosestIdx(cumulativeKm, endKm)]))
    })

    // ── Hover-point sync ───────────────────────────────────────────────────
    // Pattern adapted from ActivityCharts.tsx `setupChartInteractions`:
    // use the ZRenderer low-level events so we get pixel coords and can map
    // them to the nearest track-point index via findClosestIdx on cumulativeKm.
    // onHoverRef keeps the closure stable so we never need to re-register the ZR
    // listeners when the prop reference changes between renders.
    const zr = ec.getZr()
    let lastHoverIdx: number | null = null

    const zrMouseMove = (e: unknown) => {
      const evt = e as { offsetX?: number; offsetY?: number }
      if (evt.offsetX == null || evt.offsetY == null) return
      const inGrid = ec.containPixel({ gridIndex: 0 }, [evt.offsetX, evt.offsetY])
      if (!inGrid) {
        if (lastHoverIdx !== null) {
          lastHoverIdx = null
          onHoverRef.current?.(null)
        }
        return
      }
      const xVal = ec.convertFromPixel({ xAxisIndex: 0 }, evt.offsetX) as number | null
      if (xVal == null) {
        if (lastHoverIdx !== null) {
          lastHoverIdx = null
          onHoverRef.current?.(null)
        }
        return
      }
      const idx = findClosestIdx(cumulativeKm, xVal)
      if (idx !== lastHoverIdx) {
        lastHoverIdx = idx
        onHoverRef.current?.(idx)
      }
    }

    const zrMouseOut = () => {
      if (lastHoverIdx !== null) {
        lastHoverIdx = null
        onHoverRef.current?.(null)
      }
    }

    // A finger leaves no other sign that it is gone. Waits for the events of the chart itself.
    const onTouchEnd = () => {
      setTimeout(() => {
        if (ec.isDisposed()) return
        ec.dispatchAction({ type: 'hideTip' })
        ec.dispatchAction({ type: 'updateAxisPointer', currTrigger: 'leave' })
        zrMouseOut()
      })
    }

    zr.on('mousemove', zrMouseMove)
    zr.on('mouseout', zrMouseOut)
    ec.getDom().addEventListener('touchend', onTouchEnd)
    ec.getDom().addEventListener('touchcancel', onTouchEnd)

    return () => {
      zr.off('mousemove', zrMouseMove)
      zr.off('mouseout', zrMouseOut)
      ec.getDom().removeEventListener('touchend', onTouchEnd)
      ec.getDom().removeEventListener('touchcancel', onTouchEnd)
      chartInstanceRef.current = null
    }
  }

  const chartRef = useECharts(
    chartOption,
    [trackPoints, hasElevation, elevationSeries, cumulativeKm, formatDistanceCompact, formatElevation],
    connectChart,
  )

  // A new track draws a new chart, which shows the range itself.
  useEffect(() => {
    if (chartInstanceRef.current) showRange(chartInstanceRef.current)
  }, [range])

  // Reset X-axis zoom back to full view
  const handleZoomReset = () => {
    chartInstanceRef.current?.dispatchAction({ type: 'dataZoom', dataZoomIndex: 0, start: 0, end: 100 })
    setIsZoomed(false)
  }

  const startDistance = formatDistanceCompact((cumulativeKm[range[0]] ?? 0) * 1000)
  const endDistance = formatDistanceCompact((cumulativeKm[range[1]] ?? 0) * 1000)

  const profile = (
    <>
      {/* Row 1 — Elevation brush chart */}
      <div className="mb-1.5">
        <div className="flex items-center gap-2 px-0 pb-1 compact:h-9">
          <span className="text-[10px] font-semibold tracking-wider text-neutral-500 dark:text-neutral-400 uppercase compact:sr-only">
            {t('segmentEditor.sidebar.fields.elevationProfile')}
          </span>
          <span className="text-[10px] text-neutral-500 dark:text-neutral-400 compact:flex-1">
            {t('segmentEditor.track.brushHint')}
          </span>
          <div className="flex-1 compact:hidden" />
          {isZoomed && (
            <button
              type="button"
              onClick={handleZoomReset}
              title={t('segmentEditor.track.resetZoomTitle')}
              className={cn(
                'flex items-center justify-center gap-1 rounded px-1.5 py-0.5 text-[10px] compact:-my-1',
                'bg-neutral-200 dark:bg-neutral-700 text-neutral-600 dark:text-neutral-300',
                'hover:bg-neutral-300 dark:hover:bg-neutral-600 transition-colors',
              )}
            >
              <ZoomOut className="size-2.5 compact:size-4" />
              <span className="compact:sr-only">{t('segmentEditor.track.resetZoom')}</span>
            </button>
          )}
        </div>
        <div className="relative">
          <div ref={chartRef} className="h-[116px] w-full compact:h-20" />
          {!hasElevation && (
            <div className="pointer-events-none absolute inset-0 flex items-center justify-center">
              <span className="text-xs text-neutral-400 dark:text-neutral-600">
                {t('segmentEditor.track.noElevation')}
              </span>
            </div>
          )}
        </div>
      </div>

      <div className="mb-2 flex items-center gap-2">
        <span className="w-14 shrink-0 font-mono text-xs text-neutral-500 dark:text-neutral-500">{startDistance}</span>
        <DualRangeSlider max={trackPoints.length - 1} range={range} onMove={moveEnd} onCommit={onCommitRange} />
        <span className="w-14 shrink-0 text-right font-mono text-xs text-neutral-500 dark:text-neutral-500">
          {endDistance}
        </span>
      </div>
    </>
  )
  // Keyboard handler: arrow-keys on focused handle buttons.
  const startRef = useRef<HTMLButtonElement>(null)
  const endRef = useRef<HTMLButtonElement>(null)
  const handleKeyDown = (which: 'start' | 'end') => (e: React.KeyboardEvent) => {
    const current = range[which === 'start' ? 0 : 1]
    const step = e.shiftKey ? 10 : e.key === 'PageUp' || e.key === 'PageDown' ? 100 : 1
    const targets: Partial<Record<string, number>> = {
      ArrowLeft: current - step,
      PageUp: current - step,
      ArrowRight: current + step,
      PageDown: current + step,
      Home: 0,
      End: trackPoints.length - 1,
    }
    const target = targets[e.key]
    if (target === undefined) return
    e.preventDefault()
    onCommitRange(moveEnd(which, target))
  }

  const steps = (
    <>
      <PillGroup
        label={t('segmentDetail.controls.start')}
        value={range[0]}
        totalPoints={trackPoints.length}
        onPrev={() => moveEnd('start', range[0] - 1)}
        onNext={() => moveEnd('start', range[0] + 1)}
        handleRef={startRef}
        onKeyDown={handleKeyDown('start')}
      />
      <PillGroup
        label={t('segmentEditor.track.end')}
        value={range[1]}
        totalPoints={trackPoints.length}
        onPrev={() => moveEnd('end', range[1] - 1)}
        onNext={() => moveEnd('end', range[1] + 1)}
        handleRef={endRef}
        onKeyDown={handleKeyDown('end')}
      />
      <span className="ml-1 text-xs text-neutral-400 dark:text-neutral-600 compact:hidden pointer-coarse:hidden">
        {t('segmentEditor.track.keyboardHint')}
      </span>
    </>
  )
  return { profile, steps, startRef, handleZoomReset }
}

export function TrackModeBottomBar(props: TrackModeBottomBarProps) {
  const { t } = useTranslation()
  const { trackPoints, range, onRangeChange, onCommitRange, onReverse, onReset, onResetAll, onHover, ...actions } =
    props
  // Inline confirmation state for the full reset action.
  const [confirmResetAll, setConfirmResetAll] = useState(false)
  const { profile, steps, handleZoomReset } = useTrackRange({
    trackPoints,
    range,
    onRangeChange,
    onCommitRange,
    onHover,
  })
  return (
    <SegmentEditorBar {...actions} canSave header={profile}>
      {steps}
      <div className="flex-1 compact:hidden" />

      <BarButton
        icon={<ArrowLeftRight />}
        label={t('segmentEditor.common.reverse')}
        title={t('segmentEditor.common.reverseDirection')}
        iconOnPhone
        onClick={onReverse}
      />
      <BarButton
        label={t('segmentEditor.track.resetSelection')}
        title={t('segmentEditor.track.resetSelectionTitle')}
        onClick={() => {
          handleZoomReset()
          onReset()
        }}
      />

      {/* Asks first. */}
      {confirmResetAll ? (
        <span className="flex items-center gap-1 text-xs">
          <span className="shrink-0 text-neutral-600 dark:text-neutral-300">
            {t('segmentEditor.track.resetAllConfirm')}
          </span>
          <button
            type="button"
            onClick={() => {
              setConfirmResetAll(false)
              handleZoomReset()
              onResetAll()
            }}
            className="rounded-md border border-red-300 dark:border-red-700 bg-red-50 dark:bg-red-900/40 px-2 py-1 text-xs font-medium text-red-700 dark:text-red-300 transition-colors hover:bg-red-100 dark:hover:bg-red-900/60"
          >
            {t('common.yes')}
          </button>
          <button
            type="button"
            onClick={() => setConfirmResetAll(false)}
            className="rounded-md border border-neutral-200 dark:border-neutral-700 bg-neutral-100 dark:bg-neutral-800 px-2 py-1 text-xs text-neutral-600 dark:text-neutral-300 transition-colors hover:bg-neutral-200 dark:hover:bg-neutral-700"
          >
            {t('common.no')}
          </button>
        </span>
      ) : (
        <BarButton
          label={t('segmentEditor.track.resetAll')}
          title={t('segmentEditor.track.resetAllTitle')}
          onClick={() => setConfirmResetAll(true)}
        />
      )}
    </SegmentEditorBar>
  )
}

function PillGroup({
  label,
  value,
  totalPoints,
  onPrev,
  onNext,
  handleRef,
  onKeyDown,
}: {
  label: string
  value: number
  totalPoints: number
  onPrev: () => void
  onNext: () => void
  handleRef: React.RefObject<HTMLButtonElement | null>
  onKeyDown: (e: React.KeyboardEvent) => void
}) {
  const { t } = useTranslation()
  return (
    <div className="flex items-center gap-0.5 rounded-md border border-neutral-200 dark:border-neutral-700 bg-neutral-100 dark:bg-neutral-800 px-1.5 py-1 pointer-coarse:py-0 compact:flex-1 compact:justify-between compact:pr-0">
      <span className="mr-1 text-xs text-neutral-500 dark:text-neutral-500">{label}</span>
      <button
        type="button"
        onClick={onPrev}
        aria-label={t('segmentEditor.track.decrement', { label })}
        className="flex size-5 items-center justify-center rounded text-neutral-500 dark:text-neutral-400 transition-colors hover:bg-neutral-200 dark:hover:bg-neutral-700 hover:text-neutral-900 dark:hover:text-white focus-visible:ring-1 focus-visible:ring-accent-DEFAULT focus-visible:outline-none"
      >
        ‹
      </button>
      <button
        ref={handleRef}
        type="button"
        onKeyDown={onKeyDown}
        className="min-w-[3.5ch] px-0.5 text-center font-mono text-xs text-neutral-700 dark:text-neutral-200 focus:outline-none focus-visible:ring-1 focus-visible:ring-accent-DEFAULT"
      >
        {value}
        <span className="text-neutral-400 dark:text-neutral-600 compact:hidden"> / {totalPoints}</span>
      </button>
      <button
        type="button"
        onClick={onNext}
        aria-label={t('segmentEditor.track.increment', { label })}
        className="flex size-5 items-center justify-center rounded text-neutral-500 dark:text-neutral-400 transition-colors hover:bg-neutral-200 dark:hover:bg-neutral-700 hover:text-neutral-900 dark:hover:text-white focus-visible:ring-1 focus-visible:ring-accent-DEFAULT focus-visible:outline-none"
      >
        ›
      </button>
    </div>
  )
}
