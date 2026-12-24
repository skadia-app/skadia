import type * as echarts from 'echarts/core'
import type { TFunction } from 'i18next'
import { elevationToDisplayValue, speedToDisplayValue, temperatureToDisplayValue, type UnitSystem } from '@/lib/units'
import type { UnitFormatters } from '@/lib/useUnitFormatters'
import { escapeHtml } from '@/lib/html'
import { formatElapsed, type ChartData, type XMode, type StreamDef, type MetricFieldKey } from './chartData'
import { fmtNumber } from '@/lib/format'

interface ChartOptionsInput {
  data: ChartData
  xMode: XMode
  enabledStreams: Set<MetricFieldKey>
  availableStreams: StreamDef[]
  units: UnitSystem
  formatDistance: UnitFormatters['formatDistance']
  t: TFunction
}

export function buildFullscreenChartOptions({
  data,
  xMode,
  enabledStreams,
  availableStreams,
  units,
  formatDistance,
  t,
}: ChartOptionsInput): echarts.EChartsCoreOption {
  const xData = xMode === 'distance' ? data.distanceKm : data.elapsedMin
  const xMax = xMode === 'distance' ? data.maxDist : data.maxElapsed

  const yAxes: echarts.EChartsCoreOption[] = []
  const series: echarts.EChartsCoreOption[] = []
  const legendData: { name: string; itemStyle: { color: string } }[] = []

  const enabledList = availableStreams.filter(s => enabledStreams.has(s.key))
  const displayMetricValue = (key: MetricFieldKey, value: number) => {
    if (isNaN(value)) return value
    if (key === 'altitude') return elevationToDisplayValue(value, units)
    if (key === 'speed') return speedToDisplayValue(value / 3.6, units)
    if (key === 'temperature') return temperatureToDisplayValue(value, units)
    return value
  }

  availableStreams.forEach((stream, idx) => {
    const isEnabled = enabledStreams.has(stream.key)
    const enabledIdx = enabledList.indexOf(stream)

    legendData.push({ name: stream.label, itemStyle: { color: stream.color } })

    const showAxis = isEnabled && enabledIdx >= 0
    const isRight = enabledIdx > 0

    yAxes.push({
      type: 'value',
      show: showAxis,
      position: isRight ? 'right' : 'left',
      offset: isRight ? Math.max(0, (enabledIdx - 1) * 55) : 0,
      axisLabel: {
        fontSize: 10,
        color: stream.color,
        formatter: (v: number) => fmtNumber(v, 0),
      },
      splitLine: { show: !isRight, lineStyle: { color: 'rgba(200,200,200,0.3)', type: 'dashed' } },
      axisLine: { show: showAxis, lineStyle: { color: stream.color } },
      axisTick: { show: false },
    })

    series.push({
      name: stream.label,
      type: 'line',
      yAxisIndex: idx,
      data: xData.map((x, i) => [x, displayMetricValue(stream.key, data[stream.key][i])]),
      showSymbol: false,
      lineStyle: { width: 1.5, color: stream.color },
      itemStyle: { color: stream.color },
      areaStyle: stream.key === 'altitude' && isEnabled ? { color: `${stream.color}18` } : undefined,
      connectNulls: false,
    })
  })

  const legendSelected: Record<string, boolean> = {}
  availableStreams.forEach(s => {
    legendSelected[s.label] = enabledStreams.has(s.key)
  })

  const rightAxes = Math.max(0, enabledList.length - 1)
  const rightMargin = 12 + rightAxes * 55

  return {
    animation: false,

    legend: {
      show: true,
      top: 4,
      left: 'center',
      itemWidth: 26,
      itemHeight: 16,
      itemGap: 20,
      textStyle: { fontSize: 13, color: '#888' },
      data: legendData,
      selected: legendSelected,
    },

    grid: { left: 50, right: rightMargin, top: 30, bottom: 8 },

    brush: {
      toolbox: [],
      brushType: 'lineX',
      brushStyle: {
        borderWidth: 1,
        color: 'rgba(249,115,22,0.12)',
        borderColor: '#f97316',
      },
      throttleType: 'debounce',
      throttleDelay: 100,
    },

    toolbox: {
      feature: {
        brush: { show: false },
        saveAsImage: { title: t('components.mapFullscreen.saveAsPng'), pixelRatio: 2 },
      },
    },

    tooltip: {
      trigger: 'axis',
      transitionDuration: 0,
      confine: true,
      backgroundColor: 'rgba(255,255,255,0.96)',
      borderColor: '#e5e5e5',
      borderWidth: 1,
      padding: [6, 10],
      textStyle: { fontSize: 11, color: '#333' },
      axisPointer: {
        type: 'line',
        lineStyle: { color: '#f97316', width: 1, type: 'dashed' },
        animation: false,
      },
      formatter: (params: unknown) => {
        const arr = Array.isArray(params) ? params : [params]
        if (arr.length === 0) return ''
        const first = arr[0] as { dataIndex?: number }
        if (first?.dataIndex == null) return ''
        const idx = first.dataIndex

        const distanceStr = formatDistance((data.distanceKm[idx] ?? 0) * 1000)
        const elapsed = data.elapsedMin[idx] ?? 0
        const timeStr = formatElapsed(elapsed, data.maxElapsed)
        const posLine = xMode === 'distance' ? distanceStr : `${timeStr}\u2009\u00b7\u2009${distanceStr}`

        let html = `<div style="line-height:1.6;min-width:110px">`
        html += `<div style="color:#888;font-size:10px;margin-bottom:1px">${posLine}</div>`

        for (const item of arr as Array<{ seriesName?: string; value?: [number, number]; color?: string }>) {
          if (!item.value || isNaN(item.value[1])) continue
          const stream = availableStreams.find(s => s.label === item.seriesName)
          if (!stream) continue
          const decimals = ['altitude', 'temperature', 'heartRate', 'power', 'cadence'].includes(stream.key) ? 0 : 1
          html += `<div style="font-size:12px">`
          html += `<span style="display:inline-block;width:8px;height:8px;border-radius:50%;background:${stream.color};margin-right:4px;vertical-align:middle"></span>`
          html += `<strong>${fmtNumber(item.value[1], decimals)}</strong>\u2009${escapeHtml(stream.unit)}`
          html += `</div>`
        }

        return html + '</div>'
      },
    },

    xAxis: {
      type: 'value',
      min: 0,
      max: xMax,
      axisLabel: { show: false },
      splitLine: { show: false },
      axisLine: { show: false },
      axisTick: { show: false },
    },

    yAxis: yAxes,
    series,

    dataZoom: [
      {
        type: 'inside',
        xAxisIndex: 0,
        filterMode: 'none',
        zoomOnMouseWheel: true,
        moveOnMouseMove: true,
        moveOnMouseWheel: false,
      },
    ],
  } as echarts.EChartsCoreOption
}
