import type { TFunction } from 'i18next'
import type { WorkshopIssue, WorkshopTarget } from '@/api/workshop'
import { localizeString, supportedLanguageFrom, type LocalizedString } from '@/i18n/localizedString'
import { isCrankArmSide } from './editor/bikePositions'
import { bikePositionLabel, targetKindLabel } from './partPresentation'
import { formatChangeInstant } from './dates'
import { isBikeTransfer } from './issueMessages'

/** Display names for an issue, including the immediate carrier when a part is on a bike indirectly. */
export function previewBikeIssue(
  issue: WorkshopIssue,
  targetLabel: ((target: WorkshopTarget) => string | undefined) | undefined,
  zone: string,
  language: string,
  t: TFunction,
) {
  const { other, parentId, gearId, nextParentId, otherParentId, start, end } = issue.parameters ?? {}
  const lookup = (kind: string, id: unknown) =>
    typeof id === 'string' && id ? (targetLabel?.({ kind, id }) ?? t(targetKindLabel(kind))) : undefined
  const name = targetLabel?.(issue.target) ?? t(targetKindLabel(issue.target.kind))
  const gear = lookup('gear', gearId)
  const carrier = lookup('part', parentId)
  const otherCarrier = lookup('part', otherParentId)
  const swapping = isBikeTransfer(issue.code)
  const retiring = issue.code === 'bikeCrankRetire'
  const incoming = lookup('part', nextParentId)
  const relatedPart = !swapping && !retiring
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
    ...issuePositions(issue, lookup, language, t),
    outgoing: issue.code === 'bikeDirect' ? lookup('part', other) : undefined,
    retiring: retiring ? lookup('part', other) : undefined,
    other: relatedPart ? lookup('part', other) : undefined,
    otherWhere: relatedPart ? onBike(otherCarrier) : undefined,
    period,
  }
}

function issuePositions(
  issue: WorkshopIssue,
  lookup: (kind: string, id: unknown) => string | undefined,
  language: string,
  t: TFunction,
) {
  const locale = supportedLanguageFrom(language)
  const { position, equipped, transferSlots, equippedPositions } = issue.parameters ?? {}
  const slots = transferSlots as Record<string, LocalizedString> | undefined
  const places = equippedPositions as Record<string, string> | undefined
  const slotLabel = (key: string) => localizeString(slots?.[key], locale) || key
  const fitted = (id: unknown) => {
    const part = lookup('part', id)
    if (!part || typeof id !== 'string') return
    const key = places?.[id]
    if (!key) return part
    const label = issue.code === 'bikeCrankArm' ? bikePositionLabel(key, locale) : slotLabel(key)
    return label ? `${part} (${label})` : part
  }
  return {
    position:
      typeof position === 'string' && position
        ? (bikePositionLabel(position, locale) ?? t('workshop.parts.positions.unknown'))
        : undefined,
    singleArm: issue.code === 'bikePair' && typeof position === 'string' && isCrankArmSide(position),
    slotLabel,
    equipped: Array.isArray(equipped) ? equipped.map(fitted).filter(Boolean).join(', ') : undefined,
  }
}
