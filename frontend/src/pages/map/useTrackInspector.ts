import { useRef, useEffect, useState, useCallback } from 'react'
import type * as maplibregl from '@/lib/maplibre'
import { fetchTrackPreviews, type TrackPreviewItem } from '@/api/heatmap'
import {
  extractUniqueHitActivityIds,
  hasInspectableTrackFeature,
  isClickWithinDragThreshold,
} from '@/components/map/trackInspectorGeometry'
import type { MapFilterState } from '@/lib/mapFilterState'
import type { MapRef } from './mapRef'

const TRACK_INSPECTOR_PRIORITY_LAYERS = [
  'custom-markers-circles',
  'segments-lines',
  'segments-overlay-favorites',
  'segments-overlay-trails',
  'segments-wintersport',
  'segments-wassersport',
  'segments-overlay-lines',
  'segments-overlay-dots',
  'segments-overlay-checkpoint-lines',
  'segments-overlay-checkpoint-points',
  'suggestion-layer-0',
  'suggestion-layer-1',
  'suggestion-layer-2',
] as const

// One stable value, so clearing an empty highlight does not render again.
const NO_TRACKS: readonly string[] = []

interface TrackInspectorState {
  inspectionKey: number
  anchorPoint: { x: number; y: number }
  activityIds: string[]
  truncated: boolean
  items: TrackPreviewItem[]
  total: number
  nextOffset: number
  hasMore: boolean
  loading: boolean
  loadingMore: boolean
  error: string | null
  initialHitCount: number
}

interface TrackInspectorOptions {
  mapRef: MapRef
  styleVersion: number
  enabled: boolean
  filters: MapFilterState
  teleportThresholdM: number
  setHighlightedTrackIds: (ids: readonly string[]) => void
}

export function useTrackInspector({
  mapRef,
  styleVersion,
  enabled,
  filters,
  teleportThresholdM,
  setHighlightedTrackIds,
}: TrackInspectorOptions) {
  const [trackInspector, setTrackInspector] = useState<TrackInspectorState | null>(null)
  const trackInspectorRef = useRef<TrackInspectorState | null>(null)
  trackInspectorRef.current = trackInspector
  const trackInspectorReqIdRef = useRef(0)
  const didMoveSinceDownRef = useRef(false)
  const pointerDownPointRef = useRef<{ x: number; y: number } | null>(null)
  const trackCursorActiveRef = useRef(false)
  const closeTrackInspector = useCallback(() => {
    trackInspectorReqIdRef.current += 1
    setTrackInspector(null)
    setHighlightedTrackIds(NO_TRACKS)
  }, [setHighlightedTrackIds])

  const loadTrackPreviewsPage = useCallback(
    async (ids: string[], offset: number, reqId: number) => {
      try {
        const resp = await fetchTrackPreviews(ids, { limit: 50, offset })
        if (trackInspectorReqIdRef.current !== reqId) return

        if (offset === 0) {
          if (resp.total === 0 || resp.items.length === 0) {
            closeTrackInspector()
            return
          }
          if (resp.total === 1 && resp.items.length === 1) {
            setHighlightedTrackIds(resp.items[0].track_ids)
          }
          const nextOffset = resp.items.length
          setTrackInspector(prev =>
            prev
              ? {
                  ...prev,
                  items: resp.items,
                  total: resp.total,
                  nextOffset,
                  hasMore: nextOffset > 0 && nextOffset < resp.total,
                  loading: false,
                  loadingMore: false,
                  error: null,
                }
              : null,
          )
        } else {
          setTrackInspector(prev => {
            if (!prev) return null
            const seen = new Set(prev.items.map(it => it.id))
            const merged = [...prev.items, ...resp.items.filter(it => !seen.has(it.id))]
            const nextOffset = offset + resp.items.length
            return {
              ...prev,
              items: merged,
              total: resp.total,
              nextOffset,
              hasMore: resp.items.length > 0 && nextOffset < resp.total,
              loading: false,
              loadingMore: false,
              error: null,
            }
          })
        }
      } catch (err) {
        if (trackInspectorReqIdRef.current !== reqId) return
        if (offset === 0) {
          setHighlightedTrackIds(NO_TRACKS)
        }
        const message = err instanceof Error ? err.message : 'Failed to load activities'
        setTrackInspector(prev =>
          prev
            ? {
                ...prev,
                loading: false,
                loadingMore: false,
                error: message,
              }
            : null,
        )
      }
    },
    [closeTrackInspector, setHighlightedTrackIds],
  )

  const handleTrackInspectorLoadMore = useCallback(() => {
    const current = trackInspectorRef.current
    if (!current || current.loadingMore || !current.hasMore) return
    const reqId = ++trackInspectorReqIdRef.current
    setTrackInspector(prev => (prev ? { ...prev, loadingMore: true, error: null } : null))
    void loadTrackPreviewsPage(current.activityIds, current.nextOffset, reqId)
  }, [loadTrackPreviewsPage])

  const handleTrackInspectorRetry = useCallback(() => {
    const current = trackInspectorRef.current
    if (!current) return
    const reqId = ++trackInspectorReqIdRef.current
    setTrackInspector(prev => (prev ? { ...prev, loading: true, error: null } : null))
    void loadTrackPreviewsPage(current.activityIds, 0, reqId)
  }, [loadTrackPreviewsPage])

  const handleZoomToTrack = useCallback(
    (bbox: [number, number, number, number]) => {
      const map = mapRef.current
      if (!map) return
      const rect = map.getContainer().getBoundingClientRect()
      const maxPad = Math.max(0, Math.floor(Math.min(rect.width, rect.height) * 0.25))
      const padding = Math.min(80, maxPad)
      map.fitBounds(
        [
          [bbox[0], bbox[1]],
          [bbox[2], bbox[3]],
        ],
        {
          padding,
          maxZoom: 16,
          duration: 600,
        },
      )
    },
    [mapRef],
  )

  // Track Inspector click, drag-guard & rAF hover cursor (Tracks mode)
  useEffect(() => {
    const map = mapRef.current
    if (!map || !styleVersion || !enabled) return

    let hoverRafId = 0

    const getExistingPriorityLayers = (): string[] =>
      TRACK_INSPECTOR_PRIORITY_LAYERS.filter(id => Boolean(map.getLayer(id)))

    const clearOwnedCursor = () => {
      if (trackCursorActiveRef.current) {
        if (map.getCanvas().style.cursor === 'pointer') {
          map.getCanvas().style.cursor = ''
        }
        trackCursorActiveRef.current = false
      }
    }

    const onMouseDown = (e: maplibregl.MapMouseEvent) => {
      if (e.originalEvent.button === 0) {
        didMoveSinceDownRef.current = false
        pointerDownPointRef.current = { x: e.point.x, y: e.point.y }
      } else {
        didMoveSinceDownRef.current = true
        pointerDownPointRef.current = null
      }
    }

    const onTouchStart = (e: maplibregl.MapTouchEvent) => {
      if (e.points && e.points.length === 1) {
        didMoveSinceDownRef.current = false
        pointerDownPointRef.current = { x: e.point.x, y: e.point.y }
      } else {
        didMoveSinceDownRef.current = true
        pointerDownPointRef.current = null
      }
    }

    const onMoveOrZoom = () => {
      didMoveSinceDownRef.current = true
      if (hoverRafId) {
        cancelAnimationFrame(hoverRafId)
        hoverRafId = 0
      }
      clearOwnedCursor()
    }

    const onMouseOut = () => {
      if (hoverRafId) {
        cancelAnimationFrame(hoverRafId)
        hoverRafId = 0
      }
      clearOwnedCursor()
    }

    const onMouseMove = (e: maplibregl.MapMouseEvent) => {
      if (e.originalEvent.buttons !== 0 || map.isMoving() || map.isZooming()) {
        clearOwnedCursor()
        return
      }
      const pt = { x: e.point.x, y: e.point.y }
      if (hoverRafId) cancelAnimationFrame(hoverRafId)
      hoverRafId = requestAnimationFrame(() => {
        hoverRafId = 0
        const existingPriority = getExistingPriorityLayers()
        if (
          existingPriority.length > 0 &&
          map.queryRenderedFeatures([pt.x, pt.y], { layers: existingPriority }).length > 0
        ) {
          // Yield cursor ownership to the priority layer without resetting its cursor style.
          trackCursorActiveRef.current = false
          return
        }
        if (!map.getLayer('heatmap-lines')) {
          clearOwnedCursor()
          return
        }
        const hitFeatures = map.queryRenderedFeatures(
          [
            [pt.x - 5, pt.y - 5],
            [pt.x + 5, pt.y + 5],
          ],
          { layers: ['heatmap-lines'] },
        )
        if (hasInspectableTrackFeature(hitFeatures)) {
          map.getCanvas().style.cursor = 'pointer'
          trackCursorActiveRef.current = true
        } else {
          clearOwnedCursor()
        }
      })
    }

    const onClick = (e: maplibregl.MapMouseEvent) => {
      const moved = didMoveSinceDownRef.current
      const downPt = pointerDownPointRef.current
      didMoveSinceDownRef.current = false
      pointerDownPointRef.current = null

      if (moved || !isClickWithinDragThreshold(downPt, { x: e.point.x, y: e.point.y }, 5)) {
        return
      }

      const existingPriority = getExistingPriorityLayers()
      if (existingPriority.length > 0 && map.queryRenderedFeatures(e.point, { layers: existingPriority }).length > 0) {
        return
      }

      if (!map.getLayer('heatmap-lines')) return

      const features = map.queryRenderedFeatures(
        [
          [e.point.x - 6, e.point.y - 6],
          [e.point.x + 6, e.point.y + 6],
        ],
        { layers: ['heatmap-lines'] },
      )
      const { ids, truncated } = extractUniqueHitActivityIds(features, 500)
      if (ids.length === 0) {
        closeTrackInspector()
        return
      }

      const reqId = ++trackInspectorReqIdRef.current
      setHighlightedTrackIds(ids.length === 1 ? ids : NO_TRACKS)
      setTrackInspector({
        inspectionKey: reqId,
        anchorPoint: { x: e.point.x, y: e.point.y },
        activityIds: ids,
        truncated,
        items: [],
        total: 0,
        nextOffset: 0,
        hasMore: false,
        loading: true,
        loadingMore: false,
        error: null,
        initialHitCount: ids.length,
      })
      void loadTrackPreviewsPage(ids, 0, reqId)
    }

    map.on('mousedown', onMouseDown)
    map.on('touchstart', onTouchStart)
    map.on('dragstart', onMoveOrZoom)
    map.on('movestart', onMoveOrZoom)
    map.on('zoomstart', onMoveOrZoom)
    map.on('mousemove', onMouseMove)
    map.on('mouseout', onMouseOut)
    map.on('click', onClick)

    return () => {
      if (hoverRafId) cancelAnimationFrame(hoverRafId)
      map.off('mousedown', onMouseDown)
      map.off('touchstart', onTouchStart)
      map.off('dragstart', onMoveOrZoom)
      map.off('movestart', onMoveOrZoom)
      map.off('zoomstart', onMoveOrZoom)
      map.off('mousemove', onMouseMove)
      map.off('mouseout', onMouseOut)
      map.off('click', onClick)
      didMoveSinceDownRef.current = false
      pointerDownPointRef.current = null
      clearOwnedCursor()
    }
  }, [mapRef, styleVersion, enabled, closeTrackInspector, loadTrackPreviewsPage, setHighlightedTrackIds])

  useEffect(() => {
    if (!enabled) closeTrackInspector()
  }, [enabled, closeTrackInspector])

  useEffect(() => {
    closeTrackInspector()
  }, [
    filters.sportTypes,
    filters.dateFrom,
    filters.dateTo,
    filters.tagFilters,
    filters.gearFilters,
    filters.countryCodes,
    filters.isElectric,
    filters.isCommute,
    teleportThresholdM,
    closeTrackInspector,
  ])
  if (!trackInspector) return null
  const { anchorPoint, inspectionKey, items, total, hasMore, initialHitCount, truncated, loading, loadingMore, error } =
    trackInspector
  return {
    anchorPoint,
    inspectionKey,
    items,
    total,
    hasMore,
    initialHitCount,
    truncated,
    loading,
    loadingMore,
    error,
    onActiveActivityChange: (id: string | null) =>
      setHighlightedTrackIds(items.find(item => item.id === id)?.track_ids ?? NO_TRACKS),
    onZoomToTrack: handleZoomToTrack,
    onLoadMore: handleTrackInspectorLoadMore,
    onRetry: handleTrackInspectorRetry,
    onClose: closeTrackInspector,
  }
}
