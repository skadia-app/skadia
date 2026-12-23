import type { WorkshopInterval } from '@/api/workshop'
import { compareChangeInstants } from './changeTimeValue'

export interface TimelineLane {
  key: string
  gearId: string
  position?: string
  /** The mountings in this place one after another. */
  entries: WorkshopInterval[]
  /** The parts in order of their first mounting; a part mounted again keeps its number. */
  parts: string[]
}

/**
 * One lane per position with its consecutive parts. Parts mounted there at the same time, such as a set of equal
 * parts, get lanes of their own; so does every part whose position nobody recorded. Lanes keep the order of the
 * intervals' places as given.
 */
export function timelineLanes(intervals: readonly WorkshopInterval[]): TimelineLane[] {
  const places = new Map<string, TimelineLane[]>()
  for (const interval of intervals) {
    const { gearId, position, partId, start } = interval
    const place = JSON.stringify([gearId, position || null, position ? null : partId])
    const lanes = places.get(place) ?? []
    places.set(place, lanes)
    let lane = lanes.find(({ entries }) => {
      const end = entries.at(-1)?.end
      return !!end && compareChangeInstants(end, start) <= 0
    })
    if (!lane) {
      lane = { key: `${place}:${lanes.length}`, gearId, position: position || undefined, entries: [], parts: [] }
      lanes.push(lane)
    }
    lane.entries.push(interval)
    if (!lane.parts.includes(partId)) lane.parts.push(partId)
  }
  return [...places.values()].flat()
}
