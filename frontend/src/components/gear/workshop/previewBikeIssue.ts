import type { TFunction } from 'i18next'
import type { WorkshopIssue, WorkshopTarget } from '@/api/workshop'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { bikePositionLabel, targetKindLabel } from './partPresentation'
import { formatChangeInstant } from './dates'

/** Display names for an issue, including the immediate carrier when a part is on a bike indirectly. */
export function previewBikeIssue(
  issue: WorkshopIssue,
  targetLabel: ((target: WorkshopTarget) => string | undefined) | undefined,
  zone: string,
  language: string,
  t: TFunction,
) {
  const { other, parentId, gearId, nextParentId, otherParentId, start, end, position } = issue.parameters ?? {}
  const lookup = (kind: string, id: unknown) =>
    typeof id === 'string' && id ? (targetLabel?.({ kind, id }) ?? t(targetKindLabel(kind))) : undefined
  const name = targetLabel?.(issue.target) ?? t(targetKindLabel(issue.target.kind))
  const gear = lookup('gear', gearId)
  const carrier = lookup('part', parentId)
  const otherCarrier = lookup('part', otherParentId)
  const swapping = issue.code === 'bikeHandlebar' || issue.code === 'bikeDirect'
  const incoming = lookup('part', nextParentId)
  const onBike = (parent?: string) =>
    parent && gear ? t('workshop.bike.carrierOnBike', { carrier: parent, gear }) : (parent ?? gear)
  const instant = (at: unknown) =>
    typeof at === 'string' && Number.isFinite(Date.parse(at))
      ? formatChangeInstant(at, language, zone, { dayAtMidnight: true })
      : undefined
  const from = instant(start)
  const through = instant(end)
  const period =
    from && through
      ? t('workshop.bike.period', { from, through })
      : from
        ? t('workshop.bike.from', { from })
        : through && t('workshop.bike.until', { through })
  return {
    name,
    where: onBike(carrier),
    current: carrier ?? gear ?? t('workshop.bike.currentCarrier'),
    next: incoming ?? t('workshop.bike.newCarrier'),
    incoming,
    outgoing: issue.code === 'bikeDirect' ? lookup('part', other) : undefined,
    other: swapping ? undefined : lookup('part', other),
    otherWhere: swapping ? undefined : onBike(otherCarrier),
    period,
    position:
      typeof position === 'string'
        ? (bikePositionLabel(position, supportedLanguageFrom(language)) ?? t('workshop.parts.positions.unknown'))
        : undefined,
  }
}
