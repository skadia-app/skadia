import { useCallback, useEffect, useMemo, useState } from 'react'
import { useTranslation } from 'react-i18next'
import type * as maplibregl from '@/lib/maplibre'
import { useGeoNoticeStatus, useServerTime } from '@/hooks/useGeoNoticeStatus'
import { useSystemLayerVisibility } from '@/hooks/useSystemLayerVisibility'
import type { MapOverlayState } from '@/lib/mapFilterState'
import {
  addClosureImages,
  CLOSURE_LINE_LAYERS,
  CLOSURE_SYMBOL_LAYERS,
  closureAttribution,
  closureLayers,
  TRAIL_CLOSURES,
  type ClosureView,
} from '@/lib/trailClosures'
import { closuresAt, leaveClosureOrSegment } from './mapHitTest'
import type { LayerOrderRef } from './mapLayerOrder'
import type { MapRef } from './mapRef'
import { useNoticeLayers, type NoticeDrawing } from './useNoticeLayers'

const DRAWING: NoticeDrawing<ClosureView> = {
  source: TRAIL_CLOSURES,
  path: '/geo-notices/tiles',
  layers: closureLayers,
  addImages: addClosureImages,
}

/** Draws the closed trails while their layer is switched on. */
function useClosureLayers(mapRef: MapRef, styleVersion: number, overlays: MapOverlayState, order: LayerOrderRef) {
  const { t, i18n } = useTranslation()
  const { visibility } = useSystemLayerVisibility()
  const shown = overlays.showTrailClosures && visibility('trail_closures').enabled
  const { data: status } = useGeoNoticeStatus(shown)
  const now = useServerTime(status?.clockOffset ?? 0)
  const climbing = overlays.showClimbingClosures
  const view = useMemo(
    (): ClosureView => ({ now, climbing, startLabel: date => t('map.closures.startsOn', { date }) }),
    [now, climbing, t, i18n.language],
  )
  useNoticeLayers(DRAWING, {
    mapRef,
    styleVersion,
    shown,
    order,
    tileState: status?.tile_state,
    attribution: status && closureAttribution(status.sources),
    view,
  })
  return shown
}

/** The notices a click has hit, and where. */
export interface ClosureSelection {
  ids: number[]
  point: { x: number; y: number }
}

/**
 * The layer with the closed trails and the notices the user has clicked.
 * `clickable` is false while a tool needs the clicks on the map itself.
 */
export function useTrailClosures({
  mapRef,
  styleVersion,
  overlayState,
  applyOrderRef,
  clickable,
}: {
  mapRef: MapRef
  styleVersion: number
  overlayState: MapOverlayState
  applyOrderRef: LayerOrderRef
  clickable: boolean
}) {
  const shown = useClosureLayers(mapRef, styleVersion, overlayState, applyOrderRef)
  const [selection, setSelection] = useState<ClosureSelection | null>(null)
  const close = useCallback(() => setSelection(null), [])
  const active = shown && clickable

  useEffect(() => {
    const map = mapRef.current
    if (!map || styleVersion === 0 || !active) return
    const layers = [...CLOSURE_LINE_LAYERS, ...CLOSURE_SYMBOL_LAYERS]
    const onClick = ({ point }: maplibregl.MapMouseEvent) => {
      const ids = closuresAt(map, point)
      setSelection(ids.length > 0 ? { ids, point: { x: point.x, y: point.y } } : null)
    }
    const onEnter = () => {
      map.getCanvas().style.cursor = 'pointer'
    }
    // From a line to its symbol both events come, in any order.
    const onLeave = (event: maplibregl.MapMouseEvent) => leaveClosureOrSegment(map, event)
    map.on('click', onClick)
    for (const id of layers) {
      map.on('mouseenter', id, onEnter)
      map.on('mouseleave', id, onLeave)
    }
    return () => {
      map.off('click', onClick)
      for (const id of layers) {
        map.off('mouseenter', id, onEnter)
        map.off('mouseleave', id, onLeave)
      }
      setSelection(null)
    }
  }, [mapRef, styleVersion, active])

  return { selection, close }
}
