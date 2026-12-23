import type { TFunction } from 'i18next'
import type { WorkshopInterval } from '@/api/workshop'
import { compareChangeInstants } from './changeTimeValue'
import { partDate } from './dates'

export const DAY = 24 * 60 * 60 * 1000

type Bounds = Pick<WorkshopInterval, 'start' | 'end'>

/** The records taken over place a part from that instant on, without telling when it got there. */
export function startUnknown({ start }: Bounds, takenOverAt?: string) {
  return !!takenOverAt && compareChangeInstants(start, takenOverAt) === 0
}

/** Names a mounting by its real bounds, in days, or with the time where it lasted less than two of them. */
export function mountedSpan(
  interval: Bounds,
  { t, zone, locale, takenOverAt }: { t: TFunction; zone: string; locale: string; takenOverAt?: string },
) {
  const { start, end } = interval
  const brief = !!end && Date.parse(end) - Date.parse(start) < 2 * DAY
  const from = partDate(start, zone, locale, brief)
  return t('workshop.parts.timeline.span', {
    from: startUnknown(interval, takenOverAt) ? t('workshop.parts.timeline.earlier', { date: from }) : from,
    through: end ? partDate(end, zone, locale, brief) : t('workshop.parts.timeline.ongoing'),
  })
}
