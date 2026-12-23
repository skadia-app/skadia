import OverlayTime from '@/components/OverlayTime'
import { mapLayerId } from '@/lib/mapLayerSource'
import type { OverlayTimesState } from './useLayerPanel'

/** The times of the overlays that are switched on and have a choice of them. */
export function OverlayTimes({ layers, times, onSetTime, slow }: OverlayTimesState) {
  return layers.map(layer => {
    const id = mapLayerId(layer)
    return (
      <OverlayTime
        key={`${id} ${layer.url_template}`}
        layer={layer}
        time={times[id] ?? null}
        onChange={time => onSetTime(id, time)}
        slow={slow.includes(id)}
      />
    )
  })
}
