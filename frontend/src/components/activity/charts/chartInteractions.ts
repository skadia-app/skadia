import type * as echarts from 'echarts/core'
import { type UnitFormatOptions } from '@/lib/units'
import { findClosestIdx } from '@/lib/utils'
import { type ChartData } from './chartData'
import { type XMode, type SplitMarker, getChartAxis } from './timeline'

export interface ChartCallbacks {
  onHover: (index: number | null) => void
  onBrushZoom: (startValue: number, endValue: number) => void
  onSyncZoom: (start: number, end: number, sourceId: string) => void
  onRegister: (id: string, chart: echarts.ECharts) => void
  onUnregister: (id: string) => void
  brushZoomLockRef: React.MutableRefObject<boolean>
}

export interface TimelinePanelProps extends ChartCallbacks {
  chartId: string
  data: ChartData
  xMode: XMode
  unitOptions: UnitFormatOptions
  splitMarkers?: SplitMarker[]
}

export type ChartBrushArea = { range?: [number, number]; coordRange?: [number, number] }

export function resolveBrushAreaDataRange(
  chart: Pick<echarts.ECharts, 'convertFromPixel'>,
  area: ChartBrushArea,
): [number, number] | null {
  if (area.range) {
    const start = chart.convertFromPixel({ xAxisIndex: 0 }, area.range[0])
    const end = chart.convertFromPixel({ xAxisIndex: 0 }, area.range[1])
    if (start == null || end == null) return null
    return [start as number, end as number]
  }
  if (area.coordRange) return area.coordRange
  return null
}

export function normalizeDataZoomPercentRange(params: unknown, xMax: number): [number, number] | null {
  const p = params as {
    batch?: Array<{ start?: number; end?: number; startValue?: number; endValue?: number }>
    start?: number
    end?: number
    startValue?: number
    endValue?: number
  }
  const z = p.batch?.[0] ?? p
  if (typeof z.start === 'number' && typeof z.end === 'number') return [z.start, z.end]
  if (typeof z.startValue === 'number' && typeof z.endValue === 'number' && xMax > 0) {
    return [
      Math.max(0, Math.min(100, (z.startValue / xMax) * 100)),
      Math.max(0, Math.min(100, (z.endValue / xMax) * 100)),
    ]
  }
  return null
}

export function enableBrush(chart: echarts.ECharts) {
  chart.dispatchAction({
    type: 'takeGlobalCursor',
    key: 'brush',
    brushOption: { brushType: 'lineX', brushMode: 'single' },
  })
}

export function setupChartInteractions(chart: echarts.ECharts, props: TimelinePanelProps) {
  const { chartId, onHover, onBrushZoom, onSyncZoom, onRegister, onUnregister, brushZoomLockRef } = props
  const { xData, xMax } = getChartAxis(props.data, props.xMode)
  onRegister(chartId, chart)
  enableBrush(chart)

  // ZRender mousemove for reliable real-hover detection.
  // For type:'value' xAxis, showTip does NOT include dataIndex in real-hover params,
  // so we use ZRender directly and convert pixel → axis value → closest stream index.
  const zr = chart.getZr()
  let lastHoverIdx: number | null = null

  function updateHover(idx: number | null) {
    if (idx === lastHoverIdx) return
    lastHoverIdx = idx
    onHover(idx)
  }

  const zrMouseMove = (e: unknown) => {
    const event = e as { offsetX?: number; offsetY?: number }
    if (event.offsetX == null || event.offsetY == null) return
    if (!chart.containPixel({ gridIndex: 0 }, [event.offsetX, event.offsetY])) {
      updateHover(null)
      return
    }
    const xVal = chart.convertFromPixel({ xAxisIndex: 0 }, event.offsetX) as number | null
    updateHover(xVal == null ? null : findClosestIdx(xData, xVal))
  }
  const zrMouseOut = () => updateHover(null)

  zr.on('mousemove', zrMouseMove)
  zr.on('mouseout', zrMouseOut)

  // showTip/hideTip sync: echarts.connect propagates tooltip events across all group members.
  // ECharts' getDataParams()/axisTrigger already maps sample-indices back to raw stream indices
  // via data.getRawIndex() — so params.dataIndex is safe to use even with sampling:'lttb'.
  chart.on('showTip', (params: unknown) => {
    const { dataIndex } = params as { dataIndex?: number }
    if (dataIndex != null) updateHover(dataIndex)
  })
  chart.on('hideTip', zrMouseOut)

  let pendingBrushAreas: ChartBrushArea[] | null = null

  function brushAreas(params: unknown) {
    const p = params as { areas?: ChartBrushArea[]; batch?: Array<{ areas?: ChartBrushArea[] }> }
    return p.areas ?? p.batch?.[0]?.areas
  }

  chart.on('brush', (params: unknown) => {
    const areas = brushAreas(params)
    if (areas && areas.length > 0) pendingBrushAreas = [...areas]
  })

  // Brush gesture ended → zoom all charts + map.
  // Uses shared brushZoomLockRef to prevent cascading: dataZoom dispatch
  // triggers brushEnd again on all echarts.connect'd charts with the SAME
  // pixel range but a DIFFERENT axis scale → exponential zoom-in.
  chart.on('brushEnd', (params: unknown) => {
    if (brushZoomLockRef.current) return
    const directAreas = brushAreas(params)
    const areas = directAreas?.length ? directAreas : pendingBrushAreas
    pendingBrushAreas = null
    if (!areas?.length) return

    const dataRange = resolveBrushAreaDataRange(chart, areas[0])
    if (!dataRange) return
    const [startData, endData] = dataRange
    if (endData <= startData) return

    brushZoomLockRef.current = true
    onBrushZoom(Math.max(0, startData), Math.min(xMax, endData))

    requestAnimationFrame(() => {
      brushZoomLockRef.current = false
    })
  })

  // Mouse-wheel / pan → sync all other charts + update map.
  chart.on('dataZoom', (params: unknown) => {
    const range = normalizeDataZoomPercentRange(params, xMax)
    if (range) onSyncZoom(range[0], range[1], chartId)
  })

  return () => {
    onUnregister(chartId)
    zr.off('mousemove', zrMouseMove)
    zr.off('mouseout', zrMouseOut)
  }
}
