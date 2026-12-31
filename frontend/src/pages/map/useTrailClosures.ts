import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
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
  closureSource,
  closureTiles,
  TRAIL_CLOSURES,
  type ClosureView,
} from '@/lib/trailClosures'
import { closuresAt, leaveClosureOrSegment } from './mapHitTest'
import { reconcileMapLayerOrder, type LayerOrderRef } from './mapLayerOrder'
import type { MapRef } from './mapRef'

function removeLayers(map: maplibregl.Map, view: ClosureView) {
  for (const { id } of closureLayers(view)) if (map.getLayer(id)) map.removeLayer(id)
  if (map.getSource(TRAIL_CLOSURES)) map.removeSource(TRAIL_CLOSURES)
}

/** Notices start and end while the map is open. */
function updateLayers(map: maplibregl.Map, view: ClosureView) {
  for (const { id, filter, layout, paint } of closureLayers(view)) {
    if (!map.getLayer(id)) continue
    map.setFilter(id, filter)
    for (const [name, value] of Object.entries(layout ?? {})) map.setLayoutProperty(id, name as never, value as never)
    for (const [name, value] of Object.entries(paint ?? {})) map.setPaintProperty(id, name as never, value as never)
  }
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
  const viewRef = useRef(view)
  viewRef.current = view

  const tileState = status?.tile_state
  const tileStateRef = useRef(tileState)
  tileStateRef.current = tileState
  const loaded = tileState !== undefined
  const attribution = status && closureAttribution(status.sources)
  useEffect(() => {
    const map = mapRef.current
    if (!map || styleVersion === 0 || !shown || !loaded || attribution === undefined) return
    addClosureImages(map)
    if (!map.getSource(TRAIL_CLOSURES)) map.addSource(TRAIL_CLOSURES, closureSource(tileStateRef.current!, attribution))
    for (const layer of closureLayers(viewRef.current)) if (!map.getLayer(layer.id)) map.addLayer(layer)
    reconcileMapLayerOrder(map, order.current)
    return () => {
      // A new base map or the end of the page has removed the style already.
      if (mapRef.current === map && map.style) removeLayers(map, viewRef.current)
    }
  }, [mapRef, styleVersion, shown, loaded, attribution, order])

  // New tiles replace the old ones without an empty map in between.
  useEffect(() => {
    const source = mapRef.current?.getSource<maplibregl.VectorTileSource>(TRAIL_CLOSURES)
    if (!source || tileState === undefined) return
    const [address] = closureTiles(tileState)
    // `source.tiles` is missing until the source has loaded.
    if (source.serialize().tiles?.[0] !== address) source.setTiles([address])
  }, [mapRef, tileState])

  useEffect(() => {
    if (mapRef.current && styleVersion !== 0) updateLayers(mapRef.current, view)
  }, [mapRef, styleVersion, view])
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
