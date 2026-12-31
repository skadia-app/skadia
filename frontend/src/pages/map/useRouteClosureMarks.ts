import { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'react'
import type * as maplibregl from '@/lib/maplibre'
import { closureMarks, type ClosedStretch, type ClosureOnRoute } from '@/hooks/routePlanner/routeClosures'
import { useGeoNoticeStatus } from '@/hooks/useGeoNoticeStatus'
import { useMediaQuery } from '@/hooks/useMediaQuery'
import { drawingBounds } from '@/lib/geoUtils'
import { enforceRouteLayersOnTop } from '@/lib/mapRouteLayers'
import { closureMarkLayers, ROUTE_CLOSURE_LAYERS, ROUTE_CLOSURES } from '@/lib/routeClosures'
import { addClosureImages, closureAttribution } from '@/lib/trailClosures'
import type { MapRef } from './mapRef'
import type { ClosureSelection } from './useTrailClosures'

/** Marks the closed stretches of the planned route, no matter whether the layer of the closures is on. */
export function useRouteClosureMarks(mapRef: MapRef, styleVersion: number, closures: ClosureOnRoute[]) {
  const shown = closures.length > 0
  const { data: status } = useGeoNoticeStatus(shown)
  // The same text as that of the layer, so that the map shows it once.
  const attribution = closureAttribution(
    status?.sources ?? closures.map(({ closure }) => ({ name: closure.source.name, credits: [closure.credit] })),
  )
  const latest = useRef(closures)
  latest.current = closures

  useEffect(() => {
    const map = mapRef.current
    if (!map || styleVersion === 0 || !shown) return
    addClosureImages(map)
    if (!map.getSource(ROUTE_CLOSURES)) {
      map.addSource(ROUTE_CLOSURES, { type: 'geojson', data: closureMarks(latest.current), attribution })
    }
    for (const layer of closureMarkLayers()) if (!map.getLayer(layer.id)) map.addLayer(layer)
    enforceRouteLayersOnTop(map)
    return () => {
      // A new base map or the end of the page has removed the style already.
      if (mapRef.current !== map || !map.style) return
      for (const id of ROUTE_CLOSURE_LAYERS) if (map.getLayer(id)) map.removeLayer(id)
      if (map.getSource(ROUTE_CLOSURES)) map.removeSource(ROUTE_CLOSURES)
    }
  }, [mapRef, styleVersion, shown, attribution])

  useEffect(() => {
    if (shown) mapRef.current?.getSource<maplibregl.GeoJSONSource>(ROUTE_CLOSURES)?.setData(closureMarks(closures))
  }, [mapRef, shown, closures])
}

/** Size of the card with the details and its distance from the edges. */
const CARD_WIDTH = 320
const MARGIN = 48

/** Moves the map to a closed stretch and opens the details of its closure beside it. */
export function useClosureDetails(mapRef: MapRef, editSession: symbol, hidden: boolean) {
  const [selection, setSelection] = useState<ClosureSelection | null>(null)
  const [target, setTarget] = useState<{ id: number; stretch: ClosedStretch } | null>(null)
  const cardBeside = useMediaQuery('(min-width: 40rem)', true)

  // After the layout has changed: on a phone the side panel closes first.
  useLayoutEffect(() => {
    const map = mapRef.current
    if (!target || !map) return
    map.resize()
    const { clientWidth: width, clientHeight: height } = map.getContainer()
    const roomForCard = width >= 2 * CARD_WIDTH + MARGIN
    const [west, south, east, north] = drawingBounds(target.stretch.path)!
    map.fitBounds([west, south, east, north], {
      maxZoom: 16,
      padding: cardBeside
        ? { top: MARGIN, bottom: MARGIN, left: MARGIN, right: roomForCard ? CARD_WIDTH + MARGIN : MARGIN }
        : { top: MARGIN, bottom: height * 0.6, left: MARGIN, right: MARGIN },
    })
    const point = roomForCard ? { x: width - CARD_WIDTH - 24, y: height / 4 } : { x: width / 2, y: height / 2 }
    setSelection({ ids: [target.id], point })
    setTarget(null)
  }, [mapRef, target, cardBeside])

  // The details belong to the route planned until now.
  useEffect(() => {
    setTarget(null)
    setSelection(null)
  }, [editSession, hidden])

  const open = useCallback(({ closure, stretches }: ClosureOnRoute) => {
    setTarget({ id: closure.id, stretch: stretches[0] })
  }, [])
  const close = useCallback(() => setSelection(null), [])
  return { selection, open, close }
}
