export type { SplitMarker } from './activity/charts/timeline'
export type { ZoomRange } from './activity/charts/useChartZoom'
export {
  type ChartBrushArea,
  normalizeDataZoomPercentRange,
  resolveBrushAreaDataRange,
} from './activity/charts/chartInteractions'
import * as echarts from 'echarts/core'
import { useRef, useMemo, useCallback, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { LineChart, ScatterChart, GaugeChart } from 'echarts/charts'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { distanceInputUnit } from '@/lib/units'
import {
  GridComponent,
  TitleComponent,
  TooltipComponent,
  LegendComponent,
  DataZoomComponent,
  AxisPointerComponent,
  BrushComponent,
  MarkLineComponent,
  MarkPointComponent,
  MarkAreaComponent,
  ToolboxComponent,
  VisualMapComponent,
} from 'echarts/components'
import { CanvasRenderer } from 'echarts/renderers'
import { CHART_TAB } from '@/components/activity/ChartTabs'
import { DiveDecoPanel } from '@/components/activity/DiveDecoPanel'
import { GlucoseChartPanel } from '@/components/activity/GlucoseChartPanel'
import { buildChartData } from './activity/charts/chartData'
import { useChartZoom } from './activity/charts/useChartZoom'
import { useChartOrder } from './activity/charts/useChartOrder'
import { useActivityPanels, type ActivityChartsProps } from './activity/charts/useActivityPanels'

echarts.use([
  LineChart,
  ScatterChart,
  GaugeChart,
  GridComponent,
  TitleComponent,
  TooltipComponent,
  LegendComponent,
  DataZoomComponent,
  AxisPointerComponent,
  BrushComponent,
  MarkLineComponent,
  MarkPointComponent,
  MarkAreaComponent,
  ToolboxComponent,
  VisualMapComponent,
  CanvasRenderer,
])

export default function ActivityCharts(props: ActivityChartsProps) {
  const { streams, onHover, onZoomChange, splitMarkers, defaultXMode, highlightRange, activeTab, activityId } = props
  const { t } = useTranslation()
  const { options: unitOptions } = useUnitFormatters()
  const data = useMemo(() => buildChartData(streams), [streams])
  // Track hover index internally for power phase gauge live update
  const [hoverIdx, setHoverIdx] = useState<number | null>(null)
  const hoverIdxRef = useRef<number | null>(null)
  const wrappedOnHover = useCallback(
    (idx: number | null) => {
      hoverIdxRef.current = idx
      // RAF throttle — gauge update at most once per frame
      requestAnimationFrame(() => {
        setHoverIdx(hoverIdxRef.current)
      })
      onHover(idx)
    },
    [onHover],
  )

  const {
    isZoomed,
    xMode,
    switchXMode,
    handleResetZoom,
    registerChart,
    unregisterChart,
    brushZoomLockRef,
    syncZoom,
    stableBrushZoom,
  } = useChartZoom(data, defaultXMode, onZoomChange, highlightRange)

  const common = {
    data,
    onHover: wrappedOnHover,
    onBrushZoom: stableBrushZoom,
    onSyncZoom: syncZoom,
    onRegister: registerChart,
    onUnregister: unregisterChart,
    brushZoomLockRef,
    xMode,
    splitMarkers,
    unitOptions,
  }

  const { panels, show, segGroup, showDekoPanel, hasGlucoseData } = useActivityPanels(props, common, hoverIdx)
  const {
    effectiveOrder,
    hiddenIds,
    dragIdRef,
    dropTargetId,
    setDropTargetId,
    toggleChart,
    handleChartDrop,
    handleChartDragEnd,
  } = useChartOrder(segGroup, [...panels.keys()], streams.length > 0)

  if (!streams.length || (!panels.size && !showDekoPanel && !hasGlucoseData)) return null

  return (
    <div className="space-y-3">
      {/* ── Sticky header: title row + chip bar ── */}
      <div
        className="sticky z-30 bg-white dark:bg-neutral-950 pb-1 -mx-4 px-4 sm:-mx-6 sm:px-6"
        style={{ top: 'calc(3.5rem + var(--chart-tabs-height, 0px))' }}
      >
        {/* ── Title row ── */}
        <div className="flex items-center justify-between">
          <h2 className="text-lg font-semibold text-neutral-900 dark:text-neutral-100">{t('activityCharts.title')}</h2>
          <div className="flex items-center gap-2">
            {isZoomed && (
              <button
                onClick={handleResetZoom}
                className="cursor-pointer text-sm px-3 py-1 rounded-md bg-accent-100 text-orange-700 hover:bg-orange-200
                         dark:bg-orange-900/30 dark:text-orange-300 dark:hover:bg-orange-900/50 transition-colors"
              >
                {t('activityCharts.resetZoom')}
              </button>
            )}
            <div className="flex rounded-lg border border-neutral-200 dark:border-neutral-700 overflow-hidden text-sm">
              <button
                onClick={() => switchXMode('distance')}
                className={`cursor-pointer px-3 py-1 transition-colors ${
                  xMode === 'distance'
                    ? 'bg-neutral-800 text-white dark:bg-neutral-200 dark:text-neutral-900'
                    : 'text-neutral-500 dark:text-neutral-400 hover:bg-neutral-100 dark:hover:bg-neutral-800'
                }`}
              >
                {distanceInputUnit(unitOptions.units)}
              </button>
              <button
                onClick={() => switchXMode('time')}
                className={`cursor-pointer px-3 py-1 transition-colors border-l border-neutral-200 dark:border-neutral-700 ${
                  xMode === 'time'
                    ? 'bg-neutral-800 text-white dark:bg-neutral-200 dark:text-neutral-900'
                    : 'text-neutral-500 dark:text-neutral-400 hover:bg-neutral-100 dark:hover:bg-neutral-800'
                }`}
              >
                {t('activityCharts.timeAxis')}
              </button>
            </div>
          </div>
        </div>

        {/* ── Chart legend chip bar ── */}
        {panels.size > 0 && (
          <div className="flex flex-wrap gap-1.5 py-1">
            {effectiveOrder.map(id => {
              const meta = panels.get(id)
              if (!meta) return null
              const isHidden = hiddenIds.has(id)
              const isDragOver = dropTargetId === id
              return (
                <button
                  key={id}
                  draggable
                  onDragStart={e => {
                    e.stopPropagation()
                    dragIdRef.current = id
                  }}
                  onDragOver={e => {
                    e.preventDefault()
                    setDropTargetId(id)
                  }}
                  onDrop={() => handleChartDrop(id)}
                  onDragLeave={() => setDropTargetId(null)}
                  onDragEnd={handleChartDragEnd}
                  onClick={() => toggleChart(id)}
                  title={
                    isHidden
                      ? t('activityCharts.showChart', { label: meta.label })
                      : t('activityCharts.hideChart', { label: meta.label })
                  }
                  className={[
                    'flex items-center gap-1.5 px-2.5 py-0.5 rounded-full text-xs font-medium',
                    'border transition-all cursor-grab active:cursor-grabbing select-none',
                    isHidden
                      ? 'opacity-35 border-neutral-200 dark:border-neutral-700 text-neutral-400 dark:text-neutral-600'
                      : 'border-neutral-200 dark:border-neutral-700 text-neutral-600 dark:text-neutral-300 hover:border-neutral-400 dark:hover:border-neutral-500',
                    isDragOver ? 'ring-2 ring-orange-400 ring-offset-1' : '',
                  ].join(' ')}
                >
                  <span
                    className="w-2 h-2 rounded-full shrink-0 transition-opacity"
                    style={{ backgroundColor: meta.color, opacity: isHidden ? 0.4 : 1 }}
                  />
                  <span className={isHidden ? 'line-through' : ''}>{meta.label}</span>
                </button>
              )
            })}
          </div>
        )}
      </div>
      {/* end sticky header */}

      {/* ── Charts in user-controlled order ── */}
      {effectiveOrder.map(id => {
        const meta = panels.get(id)
        if (!meta) return null
        const visible = show(meta.tabKey) && !hiddenIds.has(id)
        const isDragOver = dropTargetId === id
        return (
          <div
            key={`${id}-${xMode}`}
            style={{ display: visible ? undefined : 'none' }}
            className={`relative group/chart ${isDragOver ? 'outline outline-2 outline-orange-400 outline-offset-2 rounded-xl' : ''}`}
            onDragOver={e => {
              e.preventDefault()
              setDropTargetId(id)
            }}
            onDrop={() => handleChartDrop(id)}
            onDragLeave={e => {
              // Only clear if leaving the chart wrapper entirely (not entering a child)
              if (!e.currentTarget.contains(e.relatedTarget as Node)) setDropTargetId(null)
            }}
          >
            {/* Drag handle — visible on hover, left side */}
            <div
              draggable
              onDragStart={e => {
                e.stopPropagation()
                dragIdRef.current = id
              }}
              onDragEnd={handleChartDragEnd}
              className="absolute left-0 top-0 bottom-0 w-5 z-10 cursor-grab active:cursor-grabbing
                         flex items-center justify-center rounded-l-xl
                         opacity-0 group-hover/chart:opacity-100 transition-opacity
                         hover:bg-neutral-100/80 dark:hover:bg-neutral-800/80"
              title={t('activityCharts.move')}
            >
              <svg
                width="10"
                height="16"
                viewBox="0 0 10 16"
                fill="none"
                className="text-neutral-400 dark:text-neutral-500"
              >
                <circle cx="2.5" cy="2" r="1.5" fill="currentColor" />
                <circle cx="7.5" cy="2" r="1.5" fill="currentColor" />
                <circle cx="2.5" cy="6" r="1.5" fill="currentColor" />
                <circle cx="7.5" cy="6" r="1.5" fill="currentColor" />
                <circle cx="2.5" cy="10" r="1.5" fill="currentColor" />
                <circle cx="7.5" cy="10" r="1.5" fill="currentColor" />
                <circle cx="2.5" cy="14" r="1.5" fill="currentColor" />
                <circle cx="7.5" cy="14" r="1.5" fill="currentColor" />
              </svg>
            </div>
            {meta.node}
          </div>
        )
      })}

      {showDekoPanel && activityId && <DiveDecoPanel activityId={activityId} streams={streams} />}

      {(activeTab === CHART_TAB.glucose || activeTab === CHART_TAB.alles) && <GlucoseChartPanel streams={streams} />}

      <p className="text-xs text-neutral-400 dark:text-neutral-600">{t('activityCharts.interactionHint')}</p>
    </div>
  )
}
