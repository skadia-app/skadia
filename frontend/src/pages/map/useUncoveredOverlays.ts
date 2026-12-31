import { useEffect, useEffectEvent, useState } from 'react'
import type { MapLayer } from '@/api/mapLayers'
import { onCameraMoved } from '@/lib/mapCamera'
import { isInArea, layerArea } from '@/lib/mapLayerArea'
import { mapLayerId } from '@/lib/mapLayerSource'
import type { MapRef } from './mapRef'

/** The ids of the overlays that do not cover the middle of the map, so that an empty map is not taken for one without rain. */
export function useUncoveredOverlays(
  mapRef: MapRef,
  styleVersion: number,
  overlays: readonly MapLayer[],
): readonly string[] {
  const [uncovered, setUncovered] = useState<readonly string[]>([])
  const look = useEffectEvent(({ lng, lat }: { lng: number; lat: number }) => {
    const ids = overlays
      .filter(layer => {
        const area = layerArea(layer)
        return area !== null && !isInArea(area, lng, lat)
      })
      .map(mapLayerId)
    setUncovered(last => (ids.length === last.length && ids.every((id, i) => id === last[i]) ? last : ids))
  })
  useEffect(() => {
    const map = mapRef.current
    if (!map || styleVersion === 0) return
    look(map.getCenter())
  }, [mapRef, styleVersion, overlays])

  const hasOverlays = overlays.length > 0
  useEffect(() => {
    const map = mapRef.current
    if (!map || styleVersion === 0 || !hasOverlays) return
    return onCameraMoved(map, camera => look(camera))
  }, [mapRef, styleVersion, hasOverlays])
  return uncovered
}
