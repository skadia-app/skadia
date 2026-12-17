import { buildFullscreenChartOptions } from './chartOptions'
import {
  buildAllStreams,
  buildChartData,
  hasValidData,
  findNearestIdx,
  type XMode,
  type MetricFieldKey,
} from './chartData'
import * as echarts from 'echarts/core'
import { useECharts } from '@/hooks/useECharts'
import { LineChart } from 'echarts/charts'
import {
  GridComponent,
  TooltipComponent,
  DataZoomComponent,
  AxisPointerComponent,
  BrushComponent,
  ToolboxComponent,
  LegendComponent,
} from 'echarts/components'
import { CanvasRenderer } from 'echarts/renderers'
import { useRef, useMemo, useEffect, useState, useCallback } from 'react'
import { useTranslation } from 'react-i18next'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { motionProfileForSport } from '@/lib/colorScaleRanges'
import { elevationInputUnit, speedDisplayUnit, temperatureDisplayUnit } from '@/lib/units'
import { findClosestIdx } from '@/lib/utils'
import type { StreamPoint } from '@/api/types'
import type { ZoomRange } from '@/components/ActivityCharts'

echarts.use([
  LineChart,
  GridComponent,
  TooltipComponent,
  DataZoomComponent,
  AxisPointerComponent,
  BrushComponent,
  ToolboxComponent,
  LegendComponent,
  CanvasRenderer,
])

interface FullscreenChartInput {
  streams: StreamPoint[]
  sportType: string
  subType?: string | null
  setZoomRange: (range: ZoomRange | null) => void
  moveMarker: (index: number | null) => void
  highlightMapSegment: (start: number, end: number) => void
  clearMapHighlight: () => void
}

export function useFullscreenChart({
  streams,
  sportType,
  subType,
  setZoomRange,
  moveMarker,
  highlightMapSegment,
  clearMapHighlight,
}: FullscreenChartInput) {
  const { t } = useTranslation()
  const { options: unitOptions, formatDistance, formatElevation } = useUnitFormatters()
  const chartInstanceRef = useRef<echarts.ECharts | null>(null)
  const [xMode, setXMode] = useState<XMode>('distance')
  const [isZoomed, setIsZoomed] = useState(false)
  const [enabledStreams, setEnabledStreams] = useState<Set<MetricFieldKey>>(() => {
    // Preselect every MetricFieldKey; ECharts automatically hides series without data.
    return new Set<MetricFieldKey>(['altitude', 'heartRate', 'power', 'cadence', 'speed', 'temperature'])
  })

  const data = useMemo(() => buildChartData(streams, xMode), [streams, xMode])

  // Auto-switch to time axis for stationary recordings (all distance_m=0):
  // maxDist=0 means a distance axis would show only one position.
  useEffect(() => {
    if (data.maxDist === 0) {
      setXMode('time')
    }
  }, [data.maxDist])

  // Filter to only streams with actual data
  const availableStreams = useMemo(() => {
    const motionProfile = motionProfileForSport(sportType, subType)
    const all = buildAllStreams(
      motionProfile,
      {
        cadenceFoot: t('components.mapFullscreen.metrics.cadenceFoot'),
        cadencePaddle: t('components.mapFullscreen.metrics.cadencePaddle'),
        cadenceDefault: t('components.mapFullscreen.metrics.cadenceDefault'),
        altitude: t('components.mapFullscreen.metrics.altitude'),
        heartRate: t('components.mapFullscreen.metrics.heartRate'),
        power: t('components.mapFullscreen.metrics.power'),
        speed: t('components.mapFullscreen.metrics.speed'),
        temperature: t('components.mapFullscreen.metrics.temperature'),
      },
      {
        elevation: elevationInputUnit(unitOptions.units),
        speed: speedDisplayUnit(unitOptions.units),
        temperature: temperatureDisplayUnit(unitOptions.units),
      },
    )
    return all.filter(s => hasValidData(data[s.key]))
  }, [data, sportType, subType, t, unitOptions.units])

  // ── Initialize + update ECharts ───────────────────────────────────────────
  const chartContainerRef = useECharts(
    () => {
      return buildFullscreenChartOptions({
        data,
        xMode,
        enabledStreams,
        availableStreams,
        units: unitOptions.units,
        formatDistance,
        t,
      })
    },
    [data, xMode, enabledStreams, availableStreams, unitOptions.units, formatDistance, formatElevation], // eslint-disable-line react-hooks/exhaustive-deps
    chart => {
      chartInstanceRef.current = chart
      // A replacement chart starts at its full extent; the persistent map must agree.
      if (isZoomed) {
        setIsZoomed(false)
        setZoomRange(null)
        clearMapHighlight()
      }

      const xData = xMode === 'distance' ? data.distanceKm : data.elapsedMin
      const xMax = xMode === 'distance' ? data.maxDist : data.maxElapsed

      // Activate brush cursor
      chart.dispatchAction({
        type: 'takeGlobalCursor',
        key: 'brush',
        brushOption: { brushType: 'lineX', brushMode: 'single' },
      })

      // Use ZRender for reliable hover-to-map-marker sync
      // (type:'value' xAxis showTip does not include dataIndex for real hover)
      const zr = chart.getZr()
      const chartXData = xMode === 'distance' ? data.distanceKm : data.elapsedMin
      let lastMarkerIdx: number | null = null

      const zrMarkerMove = (e: unknown) => {
        const event = e as { offsetX?: number; offsetY?: number }
        if (event.offsetX == null || event.offsetY == null) return
        if (!chart.containPixel({ gridIndex: 0 }, [event.offsetX, event.offsetY])) {
          if (lastMarkerIdx !== null) {
            lastMarkerIdx = null
            moveMarker(null)
          }
          return
        }
        const xVal = chart.convertFromPixel({ xAxisIndex: 0 }, event.offsetX) as number | null
        if (xVal == null) {
          if (lastMarkerIdx !== null) {
            lastMarkerIdx = null
            moveMarker(null)
          }
          return
        }
        const idx = findClosestIdx(chartXData, xVal)
        if (idx !== lastMarkerIdx) {
          lastMarkerIdx = idx
          moveMarker(data.sourceIndices[idx] ?? null)
        }
      }
      const zrMarkerOut = () => {
        if (lastMarkerIdx !== null) {
          lastMarkerIdx = null
          moveMarker(null)
        }
      }
      zr.on('mousemove', zrMarkerMove)
      zr.on('mouseout', zrMarkerOut)

      // Legend toggle -> update enabledStreams
      chart.on('legendselectchanged', (params: unknown) => {
        const typed = params as { selected: Record<string, boolean> }
        const next = new Set<MetricFieldKey>()
        availableStreams.forEach(s => {
          if (typed.selected[s.label]) next.add(s.key)
        })
        setEnabledStreams(next)
      })

      // Brush handling (same pattern as ActivityCharts)
      type BrushArea = { range?: [number, number]; coordRange?: [number, number] }
      let brushZoomLock = false

      chart.on('brushEnd', (params: unknown) => {
        if (brushZoomLock) return
        brushZoomLock = true

        const p = params as {
          areas?: BrushArea[]
          batch?: Array<{ areas?: BrushArea[] }>
        }
        const areas = p.areas ?? p.batch?.[0]?.areas
        if (!areas || areas.length === 0) {
          brushZoomLock = false
          return
        }

        const area = areas[0]
        let startData: number
        let endData: number

        if (area.coordRange) {
          ;[startData, endData] = area.coordRange
        } else if (area.range) {
          const s = chart.convertFromPixel({ xAxisIndex: 0 }, area.range[0])
          const e = chart.convertFromPixel({ xAxisIndex: 0 }, area.range[1])
          if (s == null || e == null) {
            brushZoomLock = false
            return
          }
          startData = s as number
          endData = e as number
        } else {
          brushZoomLock = false
          return
        }

        if (endData <= startData) {
          brushZoomLock = false
          return
        }

        const sv = Math.max(0, startData)
        const ev = Math.min(xMax, endData)

        const startPct = Math.max(0, (sv / xMax) * 100)
        const endPct = Math.min(100, (ev / xMax) * 100)
        if (endPct - startPct < 0.5) {
          brushZoomLock = false
          return
        }

        chart.dispatchAction({ type: 'dataZoom', dataZoomIndex: 0, start: startPct, end: endPct })
        chart.dispatchAction({ type: 'brush', command: 'clear', areas: [] })
        chart.dispatchAction({
          type: 'takeGlobalCursor',
          key: 'brush',
          brushOption: { brushType: false },
        })

        setIsZoomed(true)

        const xArr = xMode === 'distance' ? data.distanceKm : data.elapsedMin
        const startChartIdx = findNearestIdx(xArr, sv)
        const endChartIdx = findNearestIdx(xArr, ev)
        const startIdx = data.sourceIndices[startChartIdx]
        const endIdx = data.sourceIndices[endChartIdx]
        highlightMapSegment(startIdx, endIdx)

        const startKm = xMode === 'distance' ? sv : (data.distanceKm[startChartIdx] ?? 0)
        const endKm = xMode === 'distance' ? ev : (data.distanceKm[endChartIdx] ?? data.maxDist)
        setZoomRange({ startKm, endKm, startPct, endPct, startIdx, endIdx })

        requestAnimationFrame(() => {
          brushZoomLock = false
        })
      })

      // Mouse-wheel / pan zoom
      chart.on('dataZoom', (params: unknown) => {
        const p = params as {
          batch?: Array<{ start: number; end: number }>
          start?: number
          end?: number
        }
        const z = p.batch?.[0] ?? (p.start != null && p.end != null ? (p as { start: number; end: number }) : null)
        if (z == null) return

        const zoomed = z.start > 0.5 || z.end < 99.5
        setIsZoomed(zoomed)

        if (zoomed) {
          const startVal = (z.start / 100) * xMax
          const endVal = (z.end / 100) * xMax
          const startChartIdx = findNearestIdx(xData, startVal)
          const endChartIdx = findNearestIdx(xData, endVal)
          const startIdx = data.sourceIndices[startChartIdx]
          const endIdx = data.sourceIndices[endChartIdx]
          highlightMapSegment(startIdx, endIdx)
          const startKm = xMode === 'distance' ? startVal : (data.distanceKm[startChartIdx] ?? 0)
          const endKm = xMode === 'distance' ? endVal : (data.distanceKm[endChartIdx] ?? data.maxDist)
          setZoomRange({ startKm, endKm, startPct: z.start, endPct: z.end, startIdx, endIdx })
        } else {
          clearMapHighlight()
          setZoomRange(null)
        }
      })

      return () => {
        chartInstanceRef.current = null
        zr.off('mousemove', zrMarkerMove)
        zr.off('mouseout', zrMarkerOut)
        if (lastMarkerIdx !== null) moveMarker(null)
      }
    },
  )

  // ── Reset zoom handler ──────────────────────────────────────────────────
  const handleResetZoom = useCallback(() => {
    const chart = chartInstanceRef.current
    if (!chart) return

    chart.dispatchAction({ type: 'dataZoom', dataZoomIndex: 0, start: 0, end: 100 })
    chart.dispatchAction({
      type: 'takeGlobalCursor',
      key: 'brush',
      brushOption: { brushType: 'lineX', brushMode: 'single' },
    })

    setIsZoomed(false)
    setZoomRange(null)
    clearMapHighlight()
  }, [clearMapHighlight])

  // ── Switch x-mode ─────────────────────────────────────────────────────────
  const switchXMode = useCallback(
    (mode: XMode) => {
      if (isZoomed) {
        handleResetZoom()
      }
      setXMode(mode)
    },
    [isZoomed, handleResetZoom],
  )

  return { chartContainerRef, xMode, isZoomed, handleResetZoom, switchXMode }
}
