import { useEffect, useEffectEvent, useState } from 'react'
import type { MapLayer } from '@/api/mapLayers'
import { type Camera, onCameraMoved } from '@/lib/mapCamera'
import { isInArea, layerArea } from '@/lib/mapLayerArea'
import { radarUncovered } from '@/lib/radar/protocol'
import type { TimeProgress } from './drawOverlays'
import { mapLayerId } from '@/lib/mapLayerSource'
import type { MapRef } from './mapRef'

/** The ids of the overlays that do not cover the middle of the map, so that an empty map is not taken for one without rain. */
export function useUncoveredOverlays(
  mapRef: MapRef,
  styleVersion: number,
  overlays: readonly MapLayer[],
  progress: TimeProgress,
): readonly string[] {
  const [uncovered, setUncovered] = useState<readonly string[]>([])
  const look = useEffectEvent(({ lng, lat, zoom }: Camera) => {
    const ids = overlays
      .filter(layer => {
        if (layer.source_kind === 'radar_composite') {
          const id = mapLayerId(layer)
          const key = progress.displayed[id]
          return key && radarUncovered(key, { lng, lat, zoom })
        }
        const area = layerArea(layer)
        return area !== null && !isInArea(area, lng, lat)
      })
      .map(mapLayerId)
    setUncovered(last => (ids.length === last.length && ids.every((id, i) => id === last[i]) ? last : ids))
  })
  useEffect(() => {
    const map = mapRef.current
    if (!map || styleVersion === 0) return
    const check = () => {
      const { lng, lat } = map.getCenter()
      look({ lng, lat, zoom: map.getZoom() })
    }
    check()
    if (!overlays.some(layer => layer.source_kind === 'radar_composite')) return
    map.on('idle', check)
    return () => {
      map.off('idle', check)
    }
  }, [mapRef, styleVersion, overlays, progress])

  const hasOverlays = overlays.length > 0
  useEffect(() => {
    const map = mapRef.current
    if (!map || styleVersion === 0 || !hasOverlays) return
    return onCameraMoved(map, camera => look(camera))
  }, [mapRef, styleVersion, hasOverlays])
  return uncovered
}
