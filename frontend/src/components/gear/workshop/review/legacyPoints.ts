import type { TFunction } from 'i18next'
import type { WorkshopLegacyConflict } from '@/api/workshop'
import { legacyId } from '../legacyReference'
import type { ReviewLinks } from './reviewTypes'

/** What a review point of the takeover is about; causes of a newer server get a general name. */
export function legacyPointLabel(code: string, t: TFunction) {
  return t([`workshop.review.legacy.${code}`, 'workshop.review.legacy.other'])
}

/** What happened and how to fix it, for the causes that have an explanation. */
export function legacyPointHelp(code: string, t: TFunction) {
  return t(`workshop.review.legacyHelp.${code}`, { defaultValue: '' }) || undefined
}

const actionLabels: Record<string, string> = {
  mount: 'workshop.review.mounting.add',
  status: 'workshop.review.fact.status',
  opening: 'workshop.review.fact.opening',
  booking: 'workshop.review.openBookings',
  positions: 'workshop.review.openPartsList',
  service: 'workshop.review.openTasks',
}

/** The button that settles a point; the server names the action, so every place offers the same one. */
export function legacyActionLabel(point: WorkshopLegacyConflict, t: TFunction) {
  return t(actionLabels[point.action] ?? 'workshop.review.openDetails')
}

/** Points that are settled on another page: its opener, or undefined where the page has no such link. */
export function legacyPointLink(point: WorkshopLegacyConflict, gearId: string | undefined, links: ReviewLinks) {
  const { target, record } = point
  switch (point.action) {
    case 'booking':
      // Bookings of imported records carry the record as their id.
      if (gearId && links.onBookings) return () => links.onBookings?.(gearId, legacyId(record))
      if (links.onHistory && (target.kind === 'gear' || target.kind === 'part'))
        return () => links.onHistory?.(target.kind as 'gear' | 'part', target.id)
      return undefined
    case 'positions':
      return target.kind === 'gear' && links.onUnplaced ? () => links.onUnplaced?.(target.id) : undefined
    case 'service':
      return (
        links.onTask &&
        (() => links.onTask?.(gearId, record.kind === 'gear_service_intervals' ? legacyId(record) : undefined))
      )
    default:
      return undefined
  }
}

/** One group per cause, in the order the causes first occur; unknown causes share one. */
export function legacyGroups(points: readonly WorkshopLegacyConflict[], t: TFunction) {
  const groups = new Map<string, WorkshopLegacyConflict[]>()
  for (const point of points) {
    const label = legacyPointLabel(point.code, t)
    const group = groups.get(label)
    if (group) group.push(point)
    else groups.set(label, [point])
  }
  return [...groups].map(([label, group]) => ({ label, help: legacyPointHelp(group[0].code, t), points: group }))
}
