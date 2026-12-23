import { useQueries, type UseQueryResult } from '@tanstack/react-query'
import { type RefObject, useEffect, useMemo, useRef, useState } from 'react'
import { mapLayerId } from '@/lib/mapLayerSource'
import { type MapOverlay, rasterOverlay } from '@/lib/mapOverlay'
import { loadVectorOverlay, type OverlayStatus, type VectorOverlay, VectorOverlayError } from '@/lib/vectorOverlay'
import { drawOverlays, showLoadedTimes, type OverlayStack, type ShownOverlay } from './drawOverlays'
import { type LayerOrderRef, reconcileMapLayerOrder } from './mapLayerOrder'
import type { MapRef } from './mapRef'

function readResults(results: UseQueryResult<VectorOverlay>[]) {
  return results.map(({ data, error, isLoading }) => ({
    overlay: data,
    loading: isLoading,
    problem: error && (error instanceof VectorOverlayError ? error.problem : ('unreachable' as const)),
  }))
}

/** Loads the styles of the vector overlays that are switched on. One that fails does not affect the others. */
function useVectorOverlays(shown: ShownOverlay[]) {
  const vectors = useMemo(() => shown.filter(({ layer }) => layer.source_kind === 'vector_style'), [shown])
  const results = useQueries({
    queries: vectors.map(({ layer, visible }) => ({
      queryKey: ['map-overlay-style', mapLayerId(layer), layer.style_url],
      queryFn: ({ signal }: { signal: AbortSignal }) => loadVectorOverlay(layer, layer.style_url ?? '', signal),
      enabled: visible,
      staleTime: Infinity,
      retry: false,
      // A style that failed is loaded again when the overlay is switched on or the network is back.
      refetchOnWindowFocus: false,
      refetchOnReconnect: true,
      // Without a network it says so at once instead of loading later.
      networkMode: 'always' as const,
    })),
    combine: readResults,
  })
  return useMemo(
    () => Object.fromEntries(vectors.map(({ layer }, i) => [mapLayerId(layer), results[i]])),
    [vectors, results],
  )
}

/** After this time the panel says that a chosen time is still loading. */
const NOTED_WAIT_MS = 1000
const LONGEST_FRAME_MS = 1000

/** Changes to the images of a chosen time when they are there. Returns the overlays that take long. */
function useLoadedTimes(
  mapRef: MapRef,
  styleVersion: number,
  shown: ShownOverlay[],
  drawnRef: RefObject<OverlayStack>,
) {
  const [slow, setSlow] = useState<readonly string[]>([])
  useEffect(() => {
    const map = mapRef.current
    if (!map || styleVersion === 0) return
    let frame = 0
    let last = performance.now()
    const look = () => {
      const now = performance.now()
      // A tab in the background gets no frames, and the map loads little there.
      const waiting = showLoadedTimes(map, drawnRef.current, Math.min(now - last, LONGEST_FRAME_MS))
      last = now
      const next = [...waiting].filter(([, waited]) => waited > NOTED_WAIT_MS).map(([id]) => id)
      setSlow(old => (old.join() === next.join() ? old : next))
      if (waiting.size > 0) frame = requestAnimationFrame(look)
    }
    look()
    return () => cancelAnimationFrame(frame)
  }, [mapRef, styleVersion, shown, drawnRef])
  return slow
}

/**
 * Keeps the overlays of the instance and of the user on the map. Those of the
 * instance stay at the bottom, in the order of `shown`; the user arranges the
 * others with `applyOrderRef`.
 */
export function useMapOverlays(
  mapRef: MapRef,
  styleVersion: number,
  shown: ShownOverlay[],
  applyOrderRef: LayerOrderRef,
): { status: Record<string, OverlayStatus>; slowTimes: readonly string[] } {
  const loaded = useVectorOverlays(shown)
  const drawnRef = useRef<OverlayStack>(new Map())
  // How many layers of a drawn overlay the map refused, for example because of an error in the style.
  const [refused, setRefused] = useState<Record<string, { overlay: MapOverlay; count: number }>>({})

  useEffect(() => {
    const map = mapRef.current
    if (!map || styleVersion === 0) return
    const next: OverlayStack = new Map()
    for (const entry of shown) {
      const { layer } = entry
      const id = mapLayerId(layer)
      const overlay = layer.source_kind === 'raster_tiles' ? rasterOverlay(layer, entry.time) : loaded[id]?.overlay
      if (overlay) next.set(id, { ...entry, overlay })
    }
    const added = drawOverlays(map, drawnRef.current, next)
    if (Object.keys(added).length === 0) return
    setRefused(old => ({
      ...old,
      ...Object.fromEntries(
        Object.entries(added).map(([id, count]) => [id, { overlay: next.get(id)!.overlay, count }]),
      ),
    }))
    // A new overlay of the user lies on top until it is moved to its place.
    requestAnimationFrame(() => {
      if (mapRef.current) reconcileMapLayerOrder(mapRef.current, applyOrderRef.current)
    })
  }, [mapRef, styleVersion, shown, loaded, applyOrderRef])

  // After the effect above, which draws what this one waits for.
  const slowTimes = useLoadedTimes(mapRef, styleVersion, shown, drawnRef)

  const status = useMemo(
    () =>
      Object.fromEntries(
        Object.entries(loaded).map(([id, { overlay, loading, problem }]) => {
          const count = overlay && refused[id]?.overlay === overlay ? refused[id].count : 0
          return [
            id,
            {
              loading,
              problem: overlay && count === overlay.layers.length ? 'nothing_left' : problem,
              missing: overlay?.missing ?? [],
              otherLayers: (overlay?.otherLayers ?? 0) + count,
            },
          ]
        }),
      ),
    [loaded, refused],
  )
  return { status, slowTimes }
}
