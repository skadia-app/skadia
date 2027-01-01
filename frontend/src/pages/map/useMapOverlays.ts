import { onlineManager, type QueryState, useQueries, type UseQueryResult } from '@tanstack/react-query'
import { type RefObject, useEffect, useMemo, useRef, useState } from 'react'
import type { ErrorEvent } from 'maplibre-gl'
import { mapLayerId, renderFingerprint } from '@/lib/mapLayerSource'
import { enableRadar } from '@/lib/radar/protocol'
import type { MapOverlay } from '@/lib/mapOverlay'
import type { TileErrorEvent } from '@/lib/tileRetry'
import { loadVectorOverlay, type OverlayStatus, type VectorOverlay, VectorOverlayError } from '@/lib/vectorOverlay'
import {
  drawOverlays,
  isLoading,
  isVisible,
  noteFailure,
  type OverlayStack,
  planOverlay,
  type PlannedOverlay,
  RETRY_MS,
  RENEW_MS,
  renewCurrentStates,
  showLoaded,
  type ShownOverlay,
  type TimeProgress,
  timeProgress,
} from './drawOverlays'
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

/** Resolve only visible current states. Each lookup belongs to one source,
 * independent of the longer list for the time picker and of camera moves. */
function useCurrentImages(shown: ShownOverlay[], ready: boolean) {
  const active = shown.filter(entry => ready && entry.latest && entry.time === null && isVisible(entry))
  return useQueries({
    queries: active.map(({ layer, latest }) => ({
      queryKey: ['map-current-image', mapLayerId(layer), renderFingerprint(layer)],
      queryFn: async ({ signal }: { signal: AbortSignal }) => {
        const image = await latest!(signal)
        if (!image) throw new Error('No current image')
        return image
      },
      gcTime: 0,
      staleTime: RENEW_MS,
      refetchInterval: ({ state }: { state: QueryState }) =>
        state.status === 'error' && !state.data ? RETRY_MS : RENEW_MS,
      refetchOnWindowFocus: true,
      refetchOnReconnect: 'always' as const,
      networkMode: 'always' as const,
      retry: false,
    })),
    combine: results =>
      Object.fromEntries(
        results.map(({ data, dataUpdatedAt, errorUpdateCount }, i) => [
          mapLayerId(active[i].layer),
          { image: data, checkedAt: dataUpdatedAt, missing: errorUpdateCount > 0 && !data },
        ]),
      ),
  })
}

type CurrentImages = ReturnType<typeof useCurrentImages>

/** Count frames without the current state because of its listing just like frames waiting for tiles. */
function pendingLookups(images: CurrentImages, drawn: OverlayStack, previous: Map<string, number>, passed: number) {
  const waits = new Map<string, number>()
  for (const [id, lookup] of Object.entries(images)) {
    const showsCurrent = drawn.get(id)?.time === null
    if (!lookup.image && !lookup.missing && !showsCurrent) waits.set(id, (previous.get(id) ?? 0) + passed)
  }
  return waits
}

const LONGEST_FRAME_MS = 1000

/** How often it is looked whether the current state of an overlay is old. */
const RENEW_CHECK_MS = 30_000

/**
 * Changes to the images of a chosen time when they are there, and renews the
 * current state of the overlays without one. Not while nobody sees the page,
 * but at once afterwards.
 */
function useOverlayTimes(
  mapRef: MapRef,
  styleVersion: number,
  shown: ShownOverlay[],
  drawnRef: RefObject<OverlayStack>,
  images: CurrentImages,
): TimeProgress {
  const lookupWaits = useRef(new Map<string, number>())
  const [progress, setProgress] = useState<TimeProgress>(() => timeProgress(drawnRef.current))
  useEffect(() => {
    const map = mapRef.current
    if (!map || styleVersion === 0) return
    let frame = 0
    let last = performance.now()
    const look = (fillGaps = false) => {
      cancelAnimationFrame(frame)
      const now = performance.now()
      // A tab in the background gets no frames, and the map loads little there.
      const passed = Math.min(now - last, LONGEST_FRAME_MS)
      showLoaded(map, drawnRef.current, passed)
      last = now
      if (onlineManager.isOnline()) renewCurrentStates(map, drawnRef.current, fillGaps)
      const waits = pendingLookups(images, drawnRef.current, lookupWaits.current, passed)
      lookupWaits.current = waits
      const next = timeProgress(drawnRef.current, waits)
      const missing = Object.keys(images).filter(id => images[id].missing)
      if (missing.length) next.incomplete = [...next.incomplete, ...missing]
      setProgress(old => (JSON.stringify(old) === JSON.stringify(next) ? old : next))
      frame = waits.size || isLoading(drawnRef.current) ? requestAnimationFrame(() => look()) : 0
    }
    const check = (fillGaps = false) => {
      if (document.visibilityState !== 'hidden') look(fillGaps)
    }
    const checkAge = () => check()
    // Not at once, because the map also sends events while overlays are changed.
    const lookSoon = () => {
      if (frame === 0 && document.visibilityState !== 'hidden') frame = requestAnimationFrame(() => look())
    }
    const fail = (event: ErrorEvent) => {
      const { sourceId, tile } = event as TileErrorEvent
      if (!sourceId || !tile) return
      noteFailure(drawnRef.current, sourceId, tile)
      lookSoon()
    }
    // Until its next frame the map takes an overlay that was just switched on for loaded.
    frame = requestAnimationFrame(() => look())
    map.on('error', fail)
    // After the map was moved, other images may be missing.
    map.on('idle', lookSoon)
    const timer = setInterval(checkAge, RENEW_CHECK_MS)
    document.addEventListener('visibilitychange', checkAge)
    const unsubscribe = onlineManager.subscribe(check)
    return () => {
      cancelAnimationFrame(frame)
      map.off('error', fail)
      map.off('idle', lookSoon)
      clearInterval(timer)
      document.removeEventListener('visibilitychange', checkAge)
      unsubscribe()
    }
  }, [mapRef, styleVersion, shown, drawnRef, images])
  return progress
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
): { status: Record<string, OverlayStatus>; progress: TimeProgress } {
  const radar =
    styleVersion !== 0 && shown.some(entry => entry.layer.source_kind === 'radar_composite' && isVisible(entry))
  useEffect(() => (radar ? enableRadar() : undefined), [radar])
  const loaded = useVectorOverlays(shown)
  const images = useCurrentImages(shown, styleVersion !== 0)
  const drawnRef = useRef<OverlayStack>(new Map())
  // How many layers of a drawn overlay the map refused, for example because of an error in the style.
  const [refused, setRefused] = useState<Record<string, { overlay: MapOverlay; count: number }>>({})

  useEffect(() => {
    const map = mapRef.current
    if (!map || styleVersion === 0) return
    const next = new Map<string, PlannedOverlay>()
    for (const entry of shown) {
      const id = mapLayerId(entry.layer)
      const plan = planOverlay(entry, drawnRef.current.get(id), images[id], loaded[id]?.overlay)
      if (plan) next.set(id, plan)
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
  }, [mapRef, styleVersion, shown, loaded, images, applyOrderRef])

  // After the effect above, which draws what this one waits for.
  const progress = useOverlayTimes(mapRef, styleVersion, shown, drawnRef, images)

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
  return { status, progress }
}
