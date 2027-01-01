import { useState } from 'react'
import OverlayTime from '@/components/OverlayTime'
import { mapLayerId } from '@/lib/mapLayerSource'
import type { OverlayTimesState } from './useLayerPanel'

/**
 * The times of the overlays that are switched on and have a choice of them. One
 * is unfolded at a time, because several would cover the map.
 */
export function OverlayTimes({
  layers,
  times,
  current,
  onSetTime,
  slow,
  inView,
  incomplete,
  outdated,
  uncovered,
}: OverlayTimesState) {
  const [open, setOpen] = useState<string | null>(null)
  // One that is switched off is folded in when it is switched on again.
  if (open !== null && !layers.some(layer => mapLayerId(layer) === open)) setOpen(null)
  return layers.map(layer => {
    const id = mapLayerId(layer)
    return (
      <OverlayTime
        key={`${id} ${layer.url_template}`}
        layer={layer}
        open={open === id}
        onToggle={() => setOpen(open === id ? null : id)}
        time={times[id] ?? null}
        current={times[id] ? undefined : current[id]?.image}
        ageMinutes={times[id] ? undefined : current[id]?.ageMinutes}
        onChange={time => onSetTime(id, time)}
        slow={slow.includes(id)}
        inView={inView[id]}
        incomplete={incomplete.includes(id)}
        outdated={outdated[id]}
        uncovered={uncovered.includes(id)}
      />
    )
  })
}
