import type React from 'react'
import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { GripHorizontal, Loader2, Pin, RotateCw, X } from 'lucide-react'
import type { TrackPreviewItem } from '@/api/heatmap'
import { SportIcon } from '@/components/SportIcon'
import {
  clampPopoverPosition,
  computeInitialPopoverPosition,
  computePreviewCardLayout,
  type Point2D,
  type SafeInsets,
  type Size2D,
} from '@/components/map/trackInspectorGeometry'
import { TrackPreviewCard } from '@/components/map/TrackPreviewCard'
import { displayActivityTitle } from '@/lib/activityTitle'
import { fmtDateCompact, fmtDuration } from '@/lib/format'
import { defaultSportColor, type SportRef } from '@/lib/sportColors'
import { useUnitFormatters } from '@/lib/useUnitFormatters'

export interface TrackInspectorPopoverProps {
  anchorPoint: Point2D
  inspectionKey?: number
  containerRef: React.RefObject<HTMLDivElement | null>
  items: TrackPreviewItem[]
  total: number
  hasMore?: boolean
  initialHitCount: number
  truncated: boolean
  loading: boolean
  loadingMore?: boolean
  error: string | null
  suspendKeyboard?: boolean
  getSportColor?: (sport: SportRef) => string
  onActiveActivityChange: (activityId: string | null) => void
  onZoomToTrack: (bbox: [number, number, number, number]) => void
  onLoadMore: () => void
  onRetry: () => void
  onClose: () => void
}

const SAFE_INSETS: SafeInsets = { top: 64, right: 16, bottom: 56, left: 16 }
const NARROW_BREAKPOINT_PX = 640
const HOVER_LEAVE_DELAY_MS = 150
const PREVIEW_CARD_WIDTH = 296
const PREVIEW_GAP = 8
const DEFAULT_PANEL_SIZE: Size2D = { width: 296, height: 320 }

function getFallbackContainerSize(): Size2D {
  if (typeof window === 'undefined') return { width: 1024, height: 768 }
  return { width: window.innerWidth || 1024, height: window.innerHeight || 768 }
}

/**
 * Floating, draggable popover for inspecting one or multiple overlapping map
 * tracks at a clicked location, with desktop hover preview and narrow-viewport
 * inline detail navigation.
 */
export function TrackInspectorPopover({
  anchorPoint,
  inspectionKey,
  containerRef,
  items,
  total,
  hasMore,
  initialHitCount,
  truncated,
  loading,
  loadingMore = false,
  error,
  suspendKeyboard = false,
  getSportColor = defaultSportColor,
  onActiveActivityChange,
  onZoomToTrack,
  onLoadMore,
  onRetry,
  onClose,
}: TrackInspectorPopoverProps) {
  const { t } = useTranslation()
  const unitFormatters = useUnitFormatters()

  const panelRef = useRef<HTMLDivElement | null>(null)
  const previewCardWrapRef = useRef<HTMLDivElement | null>(null)
  const rowRefs = useRef<Map<string, HTMLButtonElement>>(new Map())
  const [position, setPosition] = useState<Point2D>({ x: SAFE_INSETS.left ?? 16, y: SAFE_INSETS.top ?? 64 })
  const positionRef = useRef<Point2D>(position)
  positionRef.current = position

  const [containerSizeState, setContainerSizeState] = useState<Size2D>(getFallbackContainerSize)
  const [containerWidth, setContainerWidth] = useState<number>(0)
  const [panelWidth, setPanelWidth] = useState<number>(DEFAULT_PANEL_SIZE.width)
  const [previewHeight, setPreviewHeight] = useState<number>(DEFAULT_PANEL_SIZE.height)
  const [hoveredId, setHoveredId] = useState<string | null>(null)
  const [pinnedId, setPinnedId] = useState<string | null>(null)

  const hoverTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null)
  const dragCleanupRef = useRef<(() => void) | null>(null)
  const onActiveActivityChangeRef = useRef(onActiveActivityChange)
  onActiveActivityChangeRef.current = onActiveActivityChange
  const onCloseRef = useRef(onClose)
  onCloseRef.current = onClose
  const prevEmittedActiveIdRef = useRef<string | null | undefined>(undefined)

  const isNarrow = containerWidth > 0 && containerWidth < NARROW_BREAKPOINT_PX
  const canFitSideBySide =
    containerSizeState.width <= 0 ||
    position.x + panelWidth + PREVIEW_GAP + PREVIEW_CARD_WIDTH <=
      containerSizeState.width - (SAFE_INSETS.right ?? 12) ||
    position.x - PREVIEW_GAP - PREVIEW_CARD_WIDTH >= (SAFE_INSETS.left ?? 12)
  const useInlinePreview = isNarrow || (containerWidth > 0 && !canFitSideBySide)

  const measureSizes = useCallback(
    (
      fallbackContainer?: Size2D,
    ): {
      rawContainerWidth: number
      containerSize: Size2D
      panelSize: Size2D
    } => {
      const containerRect = containerRef.current?.getBoundingClientRect()
      const rawW = containerRect && containerRect.width > 0 ? containerRect.width : (fallbackContainer?.width ?? 0)
      const rawH = containerRect && containerRect.height > 0 ? containerRect.height : (fallbackContainer?.height ?? 0)
      const containerSize = rawW > 0 && rawH > 0 ? { width: rawW, height: rawH } : getFallbackContainerSize()

      const panelRect = panelRef.current?.getBoundingClientRect()
      const panelSize =
        panelRect && panelRect.width > 0 && panelRect.height > 0
          ? { width: panelRect.width, height: panelRect.height }
          : DEFAULT_PANEL_SIZE

      return {
        rawContainerWidth: rawW,
        containerSize,
        panelSize,
      }
    },
    [containerRef],
  )

  const cancelHoverClear = useCallback(() => {
    if (hoverTimerRef.current !== null) {
      clearTimeout(hoverTimerRef.current)
      hoverTimerRef.current = null
    }
  }, [])

  const scheduleHoverClear = useCallback(() => {
    cancelHoverClear()
    hoverTimerRef.current = setTimeout(() => {
      hoverTimerRef.current = null
      setHoveredId(null)
    }, HOVER_LEAVE_DELAY_MS)
  }, [cancelHoverClear])

  // Initialize position and clear selection state whenever the click anchor or inspectionKey changes.
  useLayoutEffect(() => {
    cancelHoverClear()
    setHoveredId(null)
    setPinnedId(null)
    prevEmittedActiveIdRef.current = undefined

    const { rawContainerWidth, containerSize, panelSize } = measureSizes()
    setContainerSizeState(containerSize)
    setContainerWidth(rawContainerWidth)
    setPanelWidth(panelSize.width)
    setPosition(computeInitialPopoverPosition(anchorPoint, containerSize, panelSize, SAFE_INSETS))
  }, [anchorPoint.x, anchorPoint.y, inspectionKey, cancelHoverClear, measureSizes])

  // Re-clamp position and track container/panel dimensions across resizes.
  useEffect(() => {
    if (typeof ResizeObserver === 'undefined') return

    const observer = new ResizeObserver(entries => {
      let fallbackFromEntry: Size2D | undefined
      for (const entry of entries) {
        if (entry.target === containerRef.current && entry.contentRect.width > 0) {
          fallbackFromEntry = {
            width: entry.contentRect.width,
            height: entry.contentRect.height || getFallbackContainerSize().height,
          }
        }
      }

      const { rawContainerWidth, containerSize, panelSize } = measureSizes(fallbackFromEntry)
      setContainerSizeState(containerSize)
      setContainerWidth(rawContainerWidth)
      setPanelWidth(panelSize.width)
      setPosition(prev => clampPopoverPosition(prev, containerSize, panelSize, SAFE_INSETS))

      const previewRect = previewCardWrapRef.current?.getBoundingClientRect()
      if (previewRect && previewRect.height > 0) {
        setPreviewHeight(previewRect.height)
      }
    })

    if (containerRef.current) observer.observe(containerRef.current)
    if (panelRef.current) observer.observe(panelRef.current)
    if (previewCardWrapRef.current) observer.observe(previewCardWrapRef.current)

    return () => observer.disconnect()
  }, [containerRef, measureSizes])

  // Clear hover timer and any active window drag listeners on unmount.
  useEffect(() => {
    return () => {
      cancelHoverClear()
      dragCleanupRef.current?.()
      dragCleanupRef.current = null
    }
  }, [cancelHoverClear])

  // Clear hoveredId when switching into inline/narrow preview mode.
  useEffect(() => {
    if (useInlinePreview) {
      cancelHoverClear()
      setHoveredId(null)
    }
  }, [useInlinePreview, cancelHoverClear])

  const handleDragStart = useCallback(
    (e: React.PointerEvent<HTMLElement>) => {
      if (e.pointerType === 'mouse' && e.button !== 0) return
      e.stopPropagation()
      e.preventDefault()

      dragCleanupRef.current?.()

      const activePointerId = e.pointerId
      const targetEl = e.currentTarget
      try {
        targetEl.setPointerCapture(activePointerId)
      } catch {
        // tolerate synthetic events or unsupported targets
      }

      const startPointerX = e.clientX
      const startPointerY = e.clientY
      const startPosX = positionRef.current.x
      const startPosY = positionRef.current.y

      const handlePointerMove = (moveEvent: PointerEvent) => {
        if (moveEvent.pointerId !== activePointerId) return
        const { containerSize, panelSize } = measureSizes()
        const nextPos = {
          x: startPosX + (moveEvent.clientX - startPointerX),
          y: startPosY + (moveEvent.clientY - startPointerY),
        }
        setPosition(clampPopoverPosition(nextPos, containerSize, panelSize, SAFE_INSETS))
      }

      const cleanup = () => {
        window.removeEventListener('pointermove', handlePointerMove)
        window.removeEventListener('pointerup', handlePointerEnd)
        window.removeEventListener('pointercancel', handlePointerEnd)
        try {
          if (targetEl.hasPointerCapture?.(activePointerId)) {
            targetEl.releasePointerCapture(activePointerId)
          }
        } catch {
          // ignore
        }
        if (dragCleanupRef.current === cleanup) {
          dragCleanupRef.current = null
        }
      }

      const handlePointerEnd = (endEvent: PointerEvent) => {
        if (endEvent.pointerId !== activePointerId) return
        cleanup()
      }

      dragCleanupRef.current = cleanup
      window.addEventListener('pointermove', handlePointerMove)
      window.addEventListener('pointerup', handlePointerEnd)
      window.addEventListener('pointercancel', handlePointerEnd)
    },
    [measureSizes],
  )

  const isSingleHitLoaded = !loading && !error && total === 1 && items.length === 1
  const isSingleHitPendingOrError = (loading || Boolean(error)) && initialHitCount === 1 && items.length === 0
  const isSingleHit = isSingleHitLoaded || isSingleHitPendingOrError
  const isInitialSingleHitLoading = loading && initialHitCount === 1 && items.length === 0

  const pinnedItem = useMemo(
    () => (pinnedId ? (items.find(item => item.id === pinnedId) ?? null) : null),
    [items, pinnedId],
  )
  const hoveredItem = useMemo(
    () => (hoveredId ? (items.find(item => item.id === hoveredId) ?? null) : null),
    [items, hoveredId],
  )

  const activePreviewItem = isSingleHit ? null : useInlinePreview ? pinnedItem : (hoveredItem ?? pinnedItem)

  const activeActivityId = isSingleHitLoaded
    ? items[0].id
    : isSingleHitPendingOrError
      ? null
      : (activePreviewItem?.id ?? null)

  // Notify MapPage whenever the active highlighted track changes.
  useEffect(() => {
    if (isInitialSingleHitLoading) return
    if (prevEmittedActiveIdRef.current !== activeActivityId) {
      prevEmittedActiveIdRef.current = activeActivityId
      onActiveActivityChangeRef.current(activeActivityId)
    }
  }, [activeActivityId, isInitialSingleHitLoading])

  // Measure active preview card height (including async image load) for vertical edge clamping.
  useLayoutEffect(() => {
    if (useInlinePreview || !activePreviewItem) return
    const el = previewCardWrapRef.current
    if (!el) return
    const updateHeight = () => {
      const rect = el.getBoundingClientRect()
      if (rect && rect.height > 0) {
        setPreviewHeight(rect.height)
      }
    }
    updateHeight()
    if (typeof ResizeObserver === 'undefined') return
    const ro = new ResizeObserver(updateHeight)
    ro.observe(el)
    return () => ro.disconnect()
  }, [useInlinePreview, activePreviewItem])

  // Keyboard navigation (capture phase so MapLibre canvas does not pan/pitch on Arrow keys).
  useEffect(() => {
    const handleKeyDown = (e: KeyboardEvent) => {
      if (e.defaultPrevented || suspendKeyboard) return
      if (document.querySelector('[role="dialog"][aria-modal="true"], [role="menu"], [role="listbox"]')) return

      const target = e.target
      if (target instanceof HTMLElement) {
        if (
          target.tagName === 'INPUT' ||
          target.tagName === 'TEXTAREA' ||
          target.tagName === 'SELECT' ||
          target.isContentEditable
        ) {
          return
        }
      }
      if (
        target instanceof Node &&
        target !== document &&
        target !== document.body &&
        target !== document.documentElement &&
        !panelRef.current?.contains(target) &&
        !containerRef.current?.contains(target)
      ) {
        return
      }

      if (e.key === 'Escape') {
        e.preventDefault()
        e.stopPropagation()
        onCloseRef.current()
        return
      }

      if ((e.key === 'ArrowDown' || e.key === 'ArrowUp') && !isSingleHit && items.length > 0) {
        e.preventDefault()
        e.stopPropagation()
        const currentId = pinnedId ?? (!useInlinePreview ? hoveredId : null)
        const currentIdx = currentId ? items.findIndex(item => item.id === currentId) : -1
        let nextIdx: number
        if (e.key === 'ArrowDown') {
          nextIdx = currentIdx < 0 ? 0 : Math.min(currentIdx + 1, items.length - 1)
        } else {
          nextIdx = currentIdx < 0 ? items.length - 1 : Math.max(currentIdx - 1, 0)
        }
        const nextId = items[nextIdx].id
        cancelHoverClear()
        setHoveredId(null)
        setPinnedId(nextId)
        const rowEl = rowRefs.current.get(nextId)
        if (rowEl && typeof rowEl.scrollIntoView === 'function') {
          rowEl.scrollIntoView({ block: 'nearest' })
        }
      }
    }

    window.addEventListener('keydown', handleKeyDown, true)
    return () => window.removeEventListener('keydown', handleKeyDown, true)
  }, [isSingleHit, items, pinnedId, hoveredId, useInlinePreview, suspendKeyboard, cancelHoverClear, containerRef])

  const handleBackToList = useCallback(() => {
    cancelHoverClear()
    setPinnedId(null)
    setHoveredId(null)
  }, [cancelHoverClear])

  const previewLayout = computePreviewCardLayout(
    position,
    { width: panelWidth, height: DEFAULT_PANEL_SIZE.height },
    { width: PREVIEW_CARD_WIDTH, height: previewHeight },
    containerSizeState,
    PREVIEW_GAP,
    SAFE_INSETS,
  )

  const displayCount = total > 0 ? total : initialHitCount
  const countBadgeText = truncated
    ? t('map.trackInspector.activityCountCapped', { count: displayCount })
    : t('map.trackInspector.activityCount', { count: displayCount })

  const showLoadMore =
    !loading && items.length > 0 && (hasMore ?? items.length < total) && !(useInlinePreview && pinnedItem)

  return (
    <div
      ref={panelRef}
      role="dialog"
      aria-label={t('map.trackInspector.dialogLabel')}
      style={{ left: `${position.x}px`, top: `${position.y}px` }}
      className="absolute z-30"
    >
      {isSingleHitLoaded && (
        <TrackPreviewCard
          item={items[0]}
          getSportColor={getSportColor}
          standalone
          onDragStart={handleDragStart}
          onClose={onClose}
          onZoomToTrack={onZoomToTrack}
        />
      )}

      {isSingleHitPendingOrError && (
        <div className="w-[296px] max-w-[calc(100vw-24px)] rounded-xl border border-neutral-200 dark:border-neutral-800 bg-white/95 dark:bg-neutral-900/95 backdrop-blur-sm shadow-xl overflow-hidden">
          <div className="flex items-center justify-between gap-2 px-2.5 py-1.5 border-b border-neutral-200/80 dark:border-neutral-800 bg-neutral-50/70 dark:bg-neutral-900/70">
            <button
              type="button"
              onPointerDown={handleDragStart}
              aria-label={t('map.trackInspector.dragToMove')}
              title={t('map.trackInspector.dragToMove')}
              className="p-1 -ml-1 rounded text-neutral-400 hover:text-neutral-600 dark:hover:text-neutral-200 cursor-grab active:cursor-grabbing touch-none"
            >
              <GripHorizontal className="w-4 h-4" />
            </button>
            <button
              type="button"
              onClick={onClose}
              aria-label={t('map.trackInspector.close')}
              title={t('map.trackInspector.close')}
              className="p-1 rounded-md text-neutral-400 hover:text-neutral-700 hover:bg-neutral-200/60 dark:hover:text-neutral-200 dark:hover:bg-neutral-800 cursor-pointer transition-colors"
            >
              <X className="w-4 h-4" />
            </button>
          </div>
          {loading ? (
            <div className="p-4 flex items-center gap-2.5 text-sm text-neutral-600 dark:text-neutral-300">
              <Loader2 className="w-4 h-4 animate-spin text-accent-DEFAULT shrink-0" />
              <span>{t('map.trackInspector.loading')}</span>
            </div>
          ) : (
            <div className="p-4 space-y-2.5">
              <p className="text-sm text-red-600 dark:text-red-400">{t('map.trackInspector.loadError')}</p>
              <button
                type="button"
                onClick={onRetry}
                className="inline-flex items-center gap-1.5 px-2.5 py-1.5 rounded-lg text-xs font-medium bg-neutral-100 hover:bg-neutral-200 dark:bg-neutral-800 dark:hover:bg-neutral-700 text-neutral-800 dark:text-neutral-200 cursor-pointer transition-colors"
              >
                <RotateCw className="w-3.5 h-3.5" />
                <span>{t('map.trackInspector.retry')}</span>
              </button>
            </div>
          )}
        </div>
      )}

      {!isSingleHit && (
        <div className="relative">
          <div className="w-[296px] max-w-[calc(100vw-24px)] rounded-xl border border-neutral-200 dark:border-neutral-800 bg-white/95 dark:bg-neutral-900/95 backdrop-blur-sm shadow-xl overflow-hidden">
            <div className="flex items-center justify-between gap-2 px-2.5 py-1.5 border-b border-neutral-200/80 dark:border-neutral-800 bg-neutral-50/70 dark:bg-neutral-900/70 select-none">
              <div className="flex items-center gap-1.5 min-w-0">
                <button
                  type="button"
                  onPointerDown={handleDragStart}
                  aria-label={t('map.trackInspector.dragToMove')}
                  title={t('map.trackInspector.dragToMove')}
                  className="p-1 -ml-1 rounded text-neutral-400 hover:text-neutral-600 dark:hover:text-neutral-200 cursor-grab active:cursor-grabbing touch-none shrink-0"
                >
                  <GripHorizontal className="w-4 h-4" />
                </button>
                <span className="text-xs font-semibold text-neutral-700 dark:text-neutral-200 truncate tabular-nums">
                  {countBadgeText}
                </span>
              </div>
              <button
                type="button"
                onClick={onClose}
                aria-label={t('map.trackInspector.close')}
                title={t('map.trackInspector.close')}
                className="p-1 rounded-md text-neutral-400 hover:text-neutral-700 hover:bg-neutral-200/60 dark:hover:text-neutral-200 dark:hover:bg-neutral-800 cursor-pointer transition-colors shrink-0"
              >
                <X className="w-4 h-4" />
              </button>
            </div>

            {loading && items.length === 0 && (
              <div className="p-4 flex items-center gap-2.5 text-sm text-neutral-600 dark:text-neutral-300">
                <Loader2 className="w-4 h-4 animate-spin text-accent-DEFAULT shrink-0" />
                <span>{t('map.trackInspector.loading')}</span>
              </div>
            )}

            {error && items.length === 0 && !loading && (
              <div className="p-4 space-y-2.5">
                <p className="text-sm text-red-600 dark:text-red-400">{t('map.trackInspector.loadError')}</p>
                <button
                  type="button"
                  onClick={onRetry}
                  className="inline-flex items-center gap-1.5 px-2.5 py-1.5 rounded-lg text-xs font-medium bg-neutral-100 hover:bg-neutral-200 dark:bg-neutral-800 dark:hover:bg-neutral-700 text-neutral-800 dark:text-neutral-200 cursor-pointer transition-colors"
                >
                  <RotateCw className="w-3.5 h-3.5" />
                  <span>{t('map.trackInspector.retry')}</span>
                </button>
              </div>
            )}

            {items.length > 0 && useInlinePreview && pinnedItem && (
              <TrackPreviewCard
                item={pinnedItem}
                getSportColor={getSportColor}
                onZoomToTrack={onZoomToTrack}
                onBackToList={handleBackToList}
              />
            )}

            {items.length > 0 && !(useInlinePreview && pinnedItem) && (
              <div
                className="max-h-[clamp(220px,45vh,520px)] overflow-y-auto divide-y divide-neutral-100 dark:divide-neutral-800"
                onMouseLeave={!useInlinePreview ? scheduleHoverClear : undefined}
              >
                {items.map(item => {
                  const color = getSportColor(item)
                  const title = displayActivityTitle(item, t('activities.row.noTitle'))
                  const dateLabel = fmtDateCompact(item.started_at, item.timezone, unitFormatters.options.locale)
                  const elevationGain = unitFormatters.formatElevationGain(item.elevation_gain_m)
                  const durationLabel = fmtDuration(item.moving_time_s ?? item.elapsed_time_s, 'human')
                  const sublineParts = [
                    unitFormatters.formatDistance(item.distance_m),
                    elevationGain,
                    durationLabel,
                  ].filter(Boolean)
                  const cityLabel = item.start_city
                    ? item.end_city && item.end_city !== item.start_city
                      ? `${item.start_city} → ${item.end_city}`
                      : item.start_city
                    : null

                  const isPinned = pinnedId === item.id
                  const isHovered = !useInlinePreview && hoveredId === item.id

                  return (
                    <button
                      key={item.id}
                      ref={el => {
                        if (el) rowRefs.current.set(item.id, el)
                        else rowRefs.current.delete(item.id)
                      }}
                      type="button"
                      onClick={() => setPinnedId(item.id)}
                      onMouseEnter={
                        !useInlinePreview
                          ? () => {
                              cancelHoverClear()
                              setHoveredId(item.id)
                            }
                          : undefined
                      }
                      onMouseLeave={!useInlinePreview ? scheduleHoverClear : undefined}
                      aria-pressed={isPinned}
                      data-testid={`track-inspector-row-${item.id}`}
                      className={`w-full text-left flex items-stretch gap-2.5 pr-3 py-2 cursor-pointer select-none transition-colors ${
                        isPinned
                          ? 'bg-accent-DEFAULT/10 dark:bg-accent-DEFAULT/15'
                          : isHovered
                            ? 'bg-neutral-100/90 dark:bg-neutral-800/80'
                            : 'hover:bg-neutral-50 dark:hover:bg-neutral-800/50'
                      }`}
                    >
                      <span
                        className="w-1 shrink-0 rounded-r-full my-0.5"
                        style={{ backgroundColor: color }}
                        aria-hidden="true"
                      />
                      <span
                        className="mt-0.5 flex items-center justify-center w-6 h-6 rounded-md shrink-0 bg-neutral-100 dark:bg-neutral-800"
                        style={{ color }}
                      >
                        <SportIcon
                          sport={item.sport_type}
                          subType={item.sub_type}
                          isElectric={item.is_electric}
                          className="w-3.5 h-3.5"
                        />
                      </span>
                      <div className="min-w-0 flex-1 space-y-0.5">
                        <div className="flex items-center justify-between gap-2">
                          <span className="text-xs font-semibold text-neutral-900 dark:text-neutral-100 truncate">
                            {title}
                          </span>
                          <span className="flex items-center gap-1 shrink-0 text-[11px] text-neutral-500 dark:text-neutral-400 tabular-nums">
                            {isPinned && (
                              <Pin
                                className="w-3 h-3 text-accent-DEFAULT shrink-0"
                                aria-label={t('map.trackInspector.pinned')}
                              />
                            )}
                            <span>{dateLabel}</span>
                          </span>
                        </div>
                        <div className="text-[11px] text-neutral-500 dark:text-neutral-400 truncate tabular-nums">
                          {sublineParts.join(' · ')}
                          {cityLabel ? ` · ${cityLabel}` : ''}
                        </div>
                      </div>
                    </button>
                  )
                })}
              </div>
            )}

            {showLoadMore && (
              <div className="border-t border-neutral-200/80 dark:border-neutral-800 p-2 bg-neutral-50/60 dark:bg-neutral-900/60">
                {error && !loadingMore && (
                  <p role="alert" className="text-xs text-red-600 dark:text-red-400 mb-1.5 text-center">
                    {t('map.trackInspector.loadError')}
                  </p>
                )}
                <button
                  type="button"
                  onClick={onLoadMore}
                  disabled={loadingMore}
                  className="w-full inline-flex items-center justify-center gap-1.5 px-3 py-1.5 rounded-lg text-xs font-medium text-neutral-700 dark:text-neutral-200 bg-white dark:bg-neutral-800 border border-neutral-200 dark:border-neutral-700 hover:bg-neutral-100 dark:hover:bg-neutral-700 disabled:opacity-60 cursor-pointer disabled:cursor-not-allowed transition-colors"
                >
                  {loadingMore && <Loader2 className="w-3.5 h-3.5 animate-spin" />}
                  <span>{t('map.trackInspector.loadMore', { loaded: items.length, total })}</span>
                </button>
              </div>
            )}
          </div>

          {!useInlinePreview && activePreviewItem && (
            <div
              onMouseEnter={cancelHoverClear}
              onMouseLeave={scheduleHoverClear}
              data-testid="track-inspector-hover-bridge"
              data-preview-side={previewLayout.side}
              style={{
                left: `${previewLayout.wrapperLeft}px`,
                top: `${previewLayout.topOffset}px`,
                paddingLeft: previewLayout.paddingLeft > 0 ? `${previewLayout.paddingLeft}px` : undefined,
                paddingRight: previewLayout.paddingRight > 0 ? `${previewLayout.paddingRight}px` : undefined,
              }}
              className="absolute z-10"
            >
              <div ref={previewCardWrapRef}>
                <TrackPreviewCard
                  item={activePreviewItem}
                  getSportColor={getSportColor}
                  onZoomToTrack={onZoomToTrack}
                />
              </div>
            </div>
          )}
        </div>
      )}
    </div>
  )
}
