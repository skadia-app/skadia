import type { TFunction } from 'i18next'
import type { WorkshopInterval } from '@/api/workshop'
import { compareChangeInstants } from './changeTimeValue'

/** A position section still belongs to the original mounting for selection and evidence. */
export interface TimelineSection extends WorkshopInterval {
  mounting?: WorkshopInterval
}

export function timelinePosition(row: WorkshopInterval, t: TFunction, label?: (key: string) => string | undefined) {
  return row.position ? label?.(row.position) || row.position : t('workshop.parts.positions.unknown')
}

/** A position documented at takeover has a known start even if the mounting started earlier. */
export function sectionTakeover(row: TimelineSection, takenOverAt?: string) {
  return !row.mounting || row.start === row.mounting.start ? takenOverAt : undefined
}

export function positionChange(row: WorkshopInterval, takenOverAt?: string) {
  const { positionFrom: at, recorded } = row
  if (!at || compareChangeInstants(at, row.start) <= 0) return

  // Only a direct slot on this equipment names its position. An assembly slot can project to a different one.
  const takeover = takenOverAt && compareChangeInstants(at, takenOverAt) === 0
  const previous = row.previousPosition ?? (takeover && recorded?.gearId === row.gearId ? recorded.slot : undefined)
  if ((previous || '') !== (row.position || '')) return { at, previous }
}

export function timelineSections(row: WorkshopInterval, asOf?: string, takenOverAt?: string): TimelineSection[] {
  const change = positionChange(row, takenOverAt)
  if (!change) return [row]
  const { at, previous } = change
  const { visible } = row
  const start = visible.start ?? row.start
  const end = visible.end ?? row.end
  const before = compareChangeInstants(start, at) < 0
  const after = !end || compareChangeInstants(at, end) < 0
  const snapshotBefore = !!asOf && compareChangeInstants(asOf, at) < 0
  // The server counts the visible mounting as a whole. It cannot apportion usage between two positions.
  const section = { ...row, mounting: row, totals: before && after ? {} : row.totals }
  const sections: TimelineSection[] = []
  if (before)
    sections.push({
      ...section,
      position: previous,
      end: at,
      visible: { ...visible, end: after ? at : end },
      continuesAfter: !!end && compareChangeInstants(end, at) < 0,
      atAsOf: row.atAsOf && snapshotBefore,
    })
  if (after)
    sections.push({
      ...section,
      start: at,
      visible: { ...visible, start: before ? at : start },
      continuesBefore: compareChangeInstants(start, at) > 0,
      atAsOf: row.atAsOf && !snapshotBefore,
    })
  return sections
}

export interface TimelineLane {
  key: string
  gearId: string
  position?: string
  /** The mountings in this place one after another. */
  entries: TimelineSection[]
  /** The parts in order of their first mounting; a part mounted again keeps its number. */
  parts: string[]
}

/**
 * One lane per position with its consecutive parts. Parts mounted there at the same time, such as a set of equal
 * parts, get lanes of their own; so does every part whose position nobody recorded. Lanes keep the order of the
 * intervals' places as given.
 */
export function timelineLanes(intervals: readonly TimelineSection[]): TimelineLane[] {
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
