import { distanceToDisplayValue, formatDistanceCompact, type UnitFormatOptions } from '@/lib/units'
import { findClosestIdx } from '@/lib/utils'
import { isSupportedLanguage, type SupportedLanguage, FALLBACK_LANGUAGE } from '@/i18n/languages'
import { type ChartData } from './chartData'
import { type XMode, type SunMarkLine, getChartAxis } from './timeline'
import { type TimelinePanelProps } from './chartInteractions'
import { type TFunction } from 'i18next'
import { fmtNumber } from '@/lib/format'

export function currentLanguage(language: string): SupportedLanguage {
  const normalized = language.split('-')[0]
  return isSupportedLanguage(normalized) ? normalized : FALLBACK_LANGUAGE
}

function formatElapsed(minutes: number, maxMinutes: number): string {
  if (maxMinutes < 60) return `${Math.round(minutes)}\u202fmin`
  const h = Math.floor(minutes / 60)
  const m = Math.round(minutes % 60)
  if (h === 0) return `${m}\u202fmin`
  return `${h}h${m.toString().padStart(2, '0')}`
}

function formatDistanceAxisValue(kilometers: number, unitOptions?: UnitFormatOptions): string {
  if (!unitOptions) return fmtNumber(kilometers, 1)
  return fmtNumber(distanceToDisplayValue(kilometers * 1000, unitOptions.units), 1)
}

function formatDistancePosition(kilometers: number, unitOptions?: UnitFormatOptions): string {
  if (!unitOptions) return `${fmtNumber(kilometers, 1)}\u202fkm`
  return formatDistanceCompact(kilometers * 1000, unitOptions)
}

export function buildTooltipPosLine(
  xVal: number,
  xMode: XMode,
  data: ChartData,
  unitOptions?: UnitFormatOptions,
): string {
  if (xMode === 'distance') {
    return formatDistancePosition(xVal, unitOptions)
  }
  const idx = findClosestIdx(data.elapsedMin, xVal)
  const distance = formatDistancePosition(data.distanceKm[idx] ?? 0, unitOptions)
  return `${formatElapsed(xVal, data.maxElapsed)}\u2009\u00b7\u2009${distance}`
}

type ChartLayout = {
  title?: string
  imageName: string
  right?: number
  sunMarkLines?: SunMarkLine[]
  variant?: 'deco' | 'developer' | 'smoothness'
}

export function timelineOptions(
  { data, xMode, unitOptions, splitMarkers }: TimelinePanelProps,
  t: TFunction,
  { title, imageName, right = 76, sunMarkLines, variant }: ChartLayout,
) {
  const { xMax } = getChartAxis(data, xMode)
  const formatter =
    xMode === 'distance'
      ? (v: number) => formatDistanceAxisValue(v, unitOptions)
      : (v: number) => formatElapsed(v, xMax)
  const developer = variant === 'developer'
  const top = splitMarkers?.length || sunMarkLines?.length ? 52 : 26
  const brushStyle =
    variant === 'smoothness'
      ? { borderWidth: 1, color: 'rgba(139,92,246,0.12)', borderColor: '#8b5cf6' }
      : { borderWidth: 1, color: 'rgba(249,115,22,0.12)', borderColor: '#f97316' }
  return {
    animation: false,
    grid: { left: 52, right, top: developer ? 8 : top, bottom: developer ? 56 : 36 },
    ...(title !== undefined
      ? { title: { text: title, left: 4, top: 4, textStyle: { fontSize: 11, fontWeight: 500, color: '#888' } } }
      : {}),
    brush: developer
      ? { toolbox: ['lineX'], xAxisIndex: 0, brushStyle }
      : { toolbox: [], brushType: 'lineX', brushStyle, throttleType: 'debounce', throttleDelay: 100 },
    toolbox: {
      feature: {
        brush: developer ? { type: ['lineX'] } : { show: false },
        saveAsImage: { title: t('activityCharts.saveAsImage'), pixelRatio: 2, name: imageName },
      },
    },
    xAxis: {
      type: 'value',
      min: 0,
      max: xMax,
      splitLine: { show: false },
      ...(variant === 'deco'
        ? { axisLabel: { fontSize: 10, color: '#aaa', formatter }, axisTick: { show: false } }
        : {
            axisLabel: { fontSize: 11, color: '#666', formatter },
            axisLine: { lineStyle: { color: '#ddd' } },
            axisTick: { lineStyle: { color: '#ddd' } },
          }),
    },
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
  }
}

export function itemTooltip(formatter: (params: unknown) => string) {
  return {
    trigger: 'item',
    transitionDuration: 0,
    confine: true,
    backgroundColor: 'rgba(255,255,255,0.96)',
    borderColor: '#e5e5e5',
    borderWidth: 1,
    padding: [8, 10],
    textStyle: { fontSize: 12, color: '#333' },
    formatter,
  }
}

export function axisTooltip(formatter: (params: unknown) => string, variant?: 'smoothness' | 'developer') {
  return {
    ...itemTooltip(formatter),
    trigger: 'axis',
    ...(variant === 'developer'
      ? {
          backgroundColor: '#1f2937',
          borderColor: '#374151',
          textStyle: { fontSize: 12, color: '#f9fafb' },
        }
      : {}),
    axisPointer: {
      type: 'line',
      lineStyle: { color: variant === 'smoothness' ? '#8b5cf6' : '#f97316', width: 1, type: 'dashed' },
      animation: false,
    },
  }
}

export function indexedTooltip(format: (idx: number) => string, variant?: 'smoothness' | 'developer') {
  return axisTooltip(params => {
    const point = (Array.isArray(params) ? params[0] : params) as { dataIndex?: number }
    return point?.dataIndex == null ? '' : format(point.dataIndex)
  }, variant)
}

export function lineMarkers(data: Record<string, unknown>[]) {
  return data.length ? { markLine: { silent: true, symbol: ['none', 'none'], data } } : {}
}
