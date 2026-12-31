import { useEffect, useState } from 'react'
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
  useEffect(() => {
    const map = mapRef.current
    if (!map || styleVersion === 0) return
    const look = () => {
      const { lng, lat } = map.getCenter()
      const now = overlays.filter(layer => {
        const area = layerArea(layer)
        return area !== null && !isInArea(area, lng, lat)
      })
      const ids = now.map(mapLayerId)
      setUncovered(last => (ids.length === last.length && ids.every((id, i) => id === last[i]) ? last : ids))
    }
    look()
    if (overlays.length > 0) return onCameraMoved(map, look)
  }, [mapRef, styleVersion, overlays])
  return uncovered
}
