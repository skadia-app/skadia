import * as echarts from 'echarts/core'
import { useRef, useEffect, useCallback, useState } from 'react'
import { findClosestIdx } from '@/lib/utils'
import { type ChartData } from './chartData'
import { type XMode, getChartAxis } from './timeline'
import { enableBrush } from './chartInteractions'

export interface ZoomRange {
  startKm: number
  endKm: number
  /** Value-based percentage (0–100) of the X-axis range */
  startPct: number
  /** Value-based percentage (0–100) of the X-axis range */
  endPct: number
  /** Index into the streams array where the zoomed range starts */
  startIdx: number
  /** Index into the streams array where the zoomed range ends */
  endIdx: number
}

export function useChartZoom(
  data: ChartData,
  defaultXMode?: XMode,
  onZoomChange?: (range: ZoomRange | null) => void,
  highlightRange?: { startKm: number; endKm: number } | null,
) {
  const [isZoomed, setIsZoomed] = useState(false)
  const [xMode, setXMode] = useState<XMode>(defaultXMode ?? 'distance')

  const chartInstancesRef = useRef<Map<string, echarts.ECharts>>(new Map())
  // The altitude instance can be recreated while the pinned range stays unchanged.
  const [altChart, setAltChart] = useState<echarts.ECharts | null>(null)
  const isSyncingRef = useRef(false)
  // Shared lock across all ChartPanel instances to prevent cascading brushEnd
  // events from echarts.connect propagation (see brushEnd handler comment).
  const brushZoomLockRef = useRef(false)

  const registerChart = useCallback((id: string, chart: echarts.ECharts) => {
    chartInstancesRef.current.set(id, chart)
    if (id === 'altitude') setAltChart(chart)
    chart.group = 'activity-charts'
    echarts.connect('activity-charts')
  }, [])

  const unregisterChart = useCallback((id: string) => {
    chartInstancesRef.current.delete(id)
    if (id === 'altitude') setAltChart(null)
  }, [])

  // ── Climb highlight: markArea on altitude chart ─────────────────────────────
  // With showGradeColor there are two series: series[0] = colored area, series[1] = green line.
  // markArea goes on the last series (which carries markLine/markPoint decorations).
  useEffect(() => {
    if (!altChart || altChart !== chartInstancesRef.current.get('altitude')) return
    // Climbs are stored in kilometres. Use the same nearest-sample rule as the map zoom.
    const axisValue = (km: number) => (xMode === 'distance' ? km : data.elapsedMin[findClosestIdx(data.distanceKm, km)])
    const opt = altChart.getOption() as { series?: unknown[] }
    const seriesCount = opt.series?.length ?? 1
    const markAreaSeries = Array.from({ length: seriesCount }, (_, i) =>
      i === seriesCount - 1
        ? {
            markArea: highlightRange
              ? {
                  silent: true,
                  itemStyle: { color: 'rgba(249, 115, 22, 0.3)' },
                  data: [[{ xAxis: axisValue(highlightRange.startKm) }, { xAxis: axisValue(highlightRange.endKm) }]],
                }
              : { data: [] },
          }
        : {},
    )
    altChart.setOption({ series: markAreaSeries })
  }, [altChart, data, xMode, highlightRange])

  const { xData, xMax } = getChartAxis(data, xMode)
  // Brushes supply exact axis values. Wheel and pan events only supply percentages.
  const zoomRange = useCallback(
    (
      startPct: number,
      endPct: number,
      startVal = (startPct / 100) * xMax,
      endVal = (endPct / 100) * xMax,
    ): ZoomRange => {
      const startIdx = findClosestIdx(xData, startVal)
      const endIdx = findClosestIdx(xData, endVal)

      let startKm: number, endKm: number
      if (xMode === 'distance') {
        startKm = startVal
        endKm = endVal
      } else {
        startKm = data.distanceKm[startIdx] ?? 0
        endKm = data.distanceKm[endIdx] ?? data.maxDist
      }
      return { startKm, endKm, startPct, endPct, startIdx, endIdx }
    },
    [xMode, data, xData, xMax],
  )

  // Dedup guard — prevents cascading renders from echarts.connect propagation
  const lastSyncRef = useRef<{ s: number; e: number } | null>(null)

  // ── Sync zoom across charts (mouse wheel / pan) ──────────────────────────
  const syncZoom = useCallback(
    (start: number, end: number, sourceId: string) => {
      if (isSyncingRef.current) return
      // Dedup: skip if same values (echarts.connect fires events on all connected charts)
      const rs = Math.round(start * 100)
      const re = Math.round(end * 100)
      if (lastSyncRef.current && lastSyncRef.current.s === rs && lastSyncRef.current.e === re) return
      lastSyncRef.current = { s: rs, e: re }

      isSyncingRef.current = true
      chartInstancesRef.current.forEach((chart, id) => {
        if (id !== sourceId) {
          chart.dispatchAction({ type: 'dataZoom', dataZoomIndex: 0, start, end })
        }
      })

      const zoomed = start > 0.5 || end < 99.5
      setIsZoomed(zoomed)
      onZoomChange?.(zoomed ? zoomRange(start, end) : null)

      isSyncingRef.current = false
    },
    [onZoomChange, zoomRange],
  )

  // ── Brush zoom: receives DATA VALUES, converts to percentage start/end ────
  // Percentage-based dispatch is reliable with filterMode:'none' on value axes.
  // After zooming, brush mode is deactivated so drag-to-pan works.
  const handleBrushZoomFn = useCallback(
    (startVal: number, endVal: number) => {
      if (xMax <= 0) return

      const startPct = Math.max(0, (startVal / xMax) * 100)
      const endPct = Math.min(100, (endVal / xMax) * 100)
      if (endPct - startPct < 0.5) return // ignore tiny selections

      // Set dedup guard BEFORE dispatching so echarts.connect echoes are skipped
      lastSyncRef.current = { s: Math.round(startPct * 100), e: Math.round(endPct * 100) }

      isSyncingRef.current = true
      chartInstancesRef.current.forEach(chart => {
        chart.dispatchAction({ type: 'dataZoom', dataZoomIndex: 0, start: startPct, end: endPct })
        chart.dispatchAction({ type: 'brush', command: 'clear', areas: [] })
        chart.dispatchAction({
          type: 'takeGlobalCursor',
          key: 'brush',
          brushOption: { brushType: false },
        })
      })
      isSyncingRef.current = false

      setIsZoomed(true)

      onZoomChange?.(zoomRange(startPct, endPct, startVal, endVal))
    },
    [xMax, zoomRange, onZoomChange],
  )

  // Stable ref so ChartPanel closures always call the latest version
  const brushHandlerRef = useRef(handleBrushZoomFn)
  useEffect(() => {
    brushHandlerRef.current = handleBrushZoomFn
  }, [handleBrushZoomFn])
  const stableBrushZoom = useCallback((s: number, e: number) => brushHandlerRef.current(s, e), [])

  // ── Reset zoom: restore full view, reactivate brush ─────────────────────
  const handleResetZoom = useCallback(() => {
    lastSyncRef.current = null
    isSyncingRef.current = true
    chartInstancesRef.current.forEach(chart => {
      chart.dispatchAction({ type: 'dataZoom', dataZoomIndex: 0, start: 0, end: 100 })
      enableBrush(chart)
    })
    isSyncingRef.current = false
    setIsZoomed(false)
    onZoomChange?.(null)
  }, [onZoomChange])

  function switchXMode(mode: XMode) {
    if (isZoomed) handleResetZoom()
    setXMode(mode)
  }

  return {
    isZoomed,
    xMode,
    switchXMode,
    handleResetZoom,
    registerChart,
    unregisterChart,
    brushZoomLockRef,
    syncZoom,
    stableBrushZoom,
  }
}
