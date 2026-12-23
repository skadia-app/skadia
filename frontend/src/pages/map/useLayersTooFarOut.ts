import { useEffect, useState } from 'react'
import { isTooFarOut } from '@/lib/mapOverlay'
import type { MapRef } from './mapRef'

/**
 * The keys of the entries of the layer list that show nothing until the map is
 * closer. `idsOnMap` has the ids of the layers or overlays of each entry.
 */
export function useLayersTooFarOut(
  mapRef: MapRef,
  styleVersion: number,
  idsOnMap: Record<string, string[]>,
): ReadonlySet<string> {
  const [tooFarOut, setTooFarOut] = useState<ReadonlySet<string>>(new Set())
  useEffect(() => {
    const map = mapRef.current
    if (!map || styleVersion === 0) return
    const look = () => {
      const now = Object.keys(idsOnMap).filter(key => isTooFarOut(map, idsOnMap[key]))
      setTooFarOut(last => (now.length === last.size && now.every(key => last.has(key)) ? last : new Set(now)))
    }
    look()
    // Layers come, go and are switched with `styledata`. The zoom levels of a
    // source with its own description are known once that is loaded.
    const events = ['zoomend', 'styledata', 'idle'] as const
    for (const event of events) map.on(event, look)
    return () => {
      for (const event of events) map.off(event, look)
    }
  }, [mapRef, styleVersion, idsOnMap])
  return tooFarOut
}
