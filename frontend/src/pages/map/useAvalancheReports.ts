import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import type * as maplibregl from '@/lib/maplibre'
import { useAvalancheStatus, useServerTime } from '@/hooks/useGeoNoticeStatus'
import { useSystemLayerVisibility } from '@/hooks/useSystemLayerVisibility'
import {
  addAvalancheImages,
  AVALANCHE_REPORTS,
  avalancheAttribution,
  avalancheLayers,
  type AvalancheView,
} from '@/lib/avalancheReports'
import { DOUBLE_TAP_MS } from '@/lib/mapClicks'
import type { MapOverlayState } from '@/lib/mapFilterState'
import { avalancheRegionAt, hitOtherThanRegion } from './mapHitTest'
import type { LayerOrderRef } from './mapLayerOrder'
import type { MapRef } from './mapRef'
import { useNoticeLayers, type NoticeDrawing } from './useNoticeLayers'

const DRAWING: NoticeDrawing<AvalancheView> = {
  source: AVALANCHE_REPORTS,
  path: '/geo-notices/avalanche/tiles',
  layers: avalancheLayers,
  addImages: addAvalancheImages,
}

/** The region a click has hit, and where. */
export interface AvalancheSelection {
  region: string
  point: { x: number; y: number }
}

/**
 * Reports the region that a single click hits when nothing else reacts to it,
 * and `null` for any other click. A click that closes something opens nothing.
 */
function attachRegionClicks(
  map: maplibregl.Map,
  { cardOpen, tracks }: { cardOpen: () => boolean; tracks: boolean },
  select: (selection: AvalancheSelection | null) => void,
): () => void {
  let timer = 0
  let closes = false
  const cancel = () => {
    window.clearTimeout(timer)
    timer = 0
  }
  // Before anything can close because of this click.
  const onDown = () => {
    closes = cardOpen() || map.getContainer().querySelector('.maplibregl-popup') !== null
  }
  const onClick = ({ point: { x, y }, originalEvent }: maplibregl.MapMouseEvent) => {
    // The second click of a double click, however slow it is.
    if (timer !== 0 || originalEvent.detail > 1) {
      cancel()
      return select(null)
    }
    const region = closes || hitOtherThanRegion(map, { x, y }, tracks) ? null : avalancheRegionAt(map, { x, y })
    if (region === null) return select(null)
    timer = window.setTimeout(() => {
      timer = 0
      select({ region, point: { x, y } })
    }, DOUBLE_TAP_MS)
  }
  const container = map.getContainer()
  container.addEventListener('pointerdown', onDown, true)
  map.on('click', onClick)
  map.on('movestart', cancel)
  return () => {
    cancel()
    container.removeEventListener('pointerdown', onDown, true)
    map.off('click', onClick)
    map.off('movestart', cancel)
  }
}

/** The layer with the avalanche reports and the region the user has clicked. */
export function useAvalancheReports({
  mapRef,
  styleVersion,
  overlayState,
  applyOrderRef,
  clickable,
  tracks,
  cardOpen,
}: {
  mapRef: MapRef
  styleVersion: number
  overlayState: MapOverlayState
  applyOrderRef: LayerOrderRef
  /** False while a tool needs the clicks on the map itself. */
  clickable: boolean
  /** Whether a click on an activity opens it. */
  tracks: boolean
  /** Whether the details of something else are open, which a click closes. */
  cardOpen: boolean
}) {
  const { visibility } = useSystemLayerVisibility()
  const shown = overlayState.showAvalancheReports && visibility('avalanche_reports').enabled
  const { data: status } = useAvalancheStatus(shown)
  const now = useServerTime(status?.clockOffset ?? 0, shown ? 60 : undefined)
  const view = useMemo(() => ({ now }), [now])
  useNoticeLayers(DRAWING, {
    mapRef,
    styleVersion,
    shown,
    order: applyOrderRef,
    tileState: status?.tile_state,
    attribution: status && avalancheAttribution(status),
    view,
  })

  const [selection, setSelection] = useState<AvalancheSelection | null>(null)
  const close = useCallback(() => setSelection(null), [])
  const cardOpenRef = useRef(cardOpen)
  cardOpenRef.current = cardOpen
  const active = shown && clickable
  useEffect(() => {
    const map = mapRef.current
    if (!map || styleVersion === 0 || !active) return
    const detach = attachRegionClicks(map, { cardOpen: () => cardOpenRef.current, tracks }, setSelection)
    return () => {
      detach()
      setSelection(null)
    }
  }, [mapRef, styleVersion, active, tracks])

  return { selection, close, tileState: status?.tile_state, now }
}
