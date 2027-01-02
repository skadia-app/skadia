import { useEffect, useRef } from 'react'
import type * as maplibregl from '@/lib/maplibre'
import { noticeSource, noticeTiles, type NoticeLayer } from '@/lib/noticeTiles'
import { reconcileMapLayerOrder, type LayerOrderRef } from './mapLayerOrder'
import type { MapRef } from './mapRef'

/** What a kind of notices looks like. Must stay the same object between renders. */
export interface NoticeDrawing<View> {
  /** The id of the source on the map. */
  source: string
  /** Where its tiles are, below the address of the API. */
  path: string
  /** The layers in drawing order. Every view has the same ones. */
  layers: (view: View) => NoticeLayer[]
  addImages?: (map: maplibregl.Map) => void
}

function removeLayers<View>(map: maplibregl.Map, { source, layers }: NoticeDrawing<View>, view: View) {
  for (const { id } of layers(view)) if (map.getLayer(id)) map.removeLayer(id)
  if (map.getSource(source)) map.removeSource(source)
}

/** Notices start and end while the map is open. */
function updateLayers(map: maplibregl.Map, layers: NoticeLayer[]) {
  for (const { id, filter, layout, paint } of layers) {
    if (!map.getLayer(id)) continue
    map.setFilter(id, filter)
    for (const [name, value] of Object.entries(layout ?? {})) map.setLayoutProperty(id, name as never, value as never)
    for (const [name, value] of Object.entries(paint ?? {})) map.setPaintProperty(id, name as never, value as never)
  }
}

/** Draws one kind of notices while it is shown and its state is known. */
export function useNoticeLayers<View>(
  drawing: NoticeDrawing<View>,
  {
    mapRef,
    styleVersion,
    shown,
    order,
    tileState,
    attribution,
    view,
  }: {
    mapRef: MapRef
    styleVersion: number
    shown: boolean
    order: LayerOrderRef
    /** Undefined until the state of the notices is known. */
    tileState: string | undefined
    /** The names the map has to show, as HTML. */
    attribution: string | undefined
    view: View
  },
) {
  const viewRef = useRef(view)
  viewRef.current = view
  const tileStateRef = useRef(tileState)
  tileStateRef.current = tileState
  const loaded = tileState !== undefined
  useEffect(() => {
    const map = mapRef.current
    if (!map || styleVersion === 0 || !shown || !loaded || attribution === undefined) return
    const { source, path, layers, addImages } = drawing
    addImages?.(map)
    if (!map.getSource(source)) map.addSource(source, noticeSource(path, tileStateRef.current!, attribution))
    for (const layer of layers(viewRef.current)) if (!map.getLayer(layer.id)) map.addLayer(layer)
    reconcileMapLayerOrder(map, order.current)
    return () => {
      // A new base map or the end of the page has removed the style already.
      if (mapRef.current === map && map.style) removeLayers(map, drawing, viewRef.current)
    }
  }, [mapRef, styleVersion, shown, loaded, attribution, order, drawing])

  // New tiles replace the old ones without an empty map in between.
  useEffect(() => {
    const source = mapRef.current?.getSource<maplibregl.VectorTileSource>(drawing.source)
    if (!source || tileState === undefined) return
    const [address] = noticeTiles(drawing.path, tileState)
    // The source has no `tiles` of its own before it is loaded.
    if (source.serialize().tiles?.[0] !== address) source.setTiles([address])
  }, [mapRef, tileState, drawing])

  useEffect(() => {
    if (mapRef.current && styleVersion !== 0) updateLayers(mapRef.current, drawing.layers(view))
  }, [mapRef, styleVersion, view, drawing])
}
