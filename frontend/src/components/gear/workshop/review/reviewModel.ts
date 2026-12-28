import type { WorkshopChange, WorkshopSpan, WorkshopTarget } from '@/api/workshop'
import type { EffectiveGearSchema } from '@/lib/gearSchema'
import type { TypedPart } from '../editor/catalog'
import { hasReviewPosition } from './reviewPosition'
import { compareChangeInstants, isPastInstant } from '../changeTimeValue'
import type { ReviewChange, ReviewConversionInput, ReviewEventChoice, ReviewMount } from './reviewTypes'

type ReviewTarget = WorkshopChange<object>['target']

export function reviewChange(
  kind: string,
  target: ReviewTarget,
  data: object,
  at = new Date().toISOString(),
): ReviewChange {
  return { kind, target, at, data }
}

function mountingPlace({ gearId, parentId, slot, bikePosition }: ReviewMount) {
  return {
    ...(parentId ? { parentId } : { gearId }),
    ...(slot ? { slot } : {}),
    ...(bikePosition ? { bikePosition } : {}),
  }
}

export function reviewMountChanges(part: ReviewTarget, mounts: readonly ReviewMount[]): ReviewChange[] {
  const id = part.id ?? part.localRef
  return mounts
    .slice()
    .sort((a, b) => compareChangeInstants(a.from, b.from))
    .flatMap(mount => {
      const changes = [reviewChange('move', part, { moves: [{ partId: id, ...mountingPlace(mount) }] }, mount.from)]
      if (mount.until) changes.push(reviewChange('move', part, { moves: [{ partId: id }] }, mount.until))
      return changes
    })
}

/** States which type an item was from the instant on; later edits that kept the old type follow. */
export function retypeChange(target: ReviewTarget, typeKey: string, at: string) {
  return reviewChange('retype', target, { typeKey }, at)
}

/** Where a part really was, as the server plans it into the history. */
export interface StatedMounting extends ReviewMount {
  /** Start of the recorded mounting this one corrects; without it the mounting was never recorded. */
  recordedStart?: string
  /** Leaves the neighbouring part of a swap where it is, so that a shortened mounting leaves a gap. */
  separate?: boolean
}

export function mountingChange(part: ReviewTarget, stated: StatedMounting) {
  const { from, until, recordedStart, separate } = stated
  const mounting = {
    ...(recordedStart ? { start: recordedStart } : {}),
    ...mountingPlace(stated),
    ...(until ? { until } : {}),
    ...(separate ? { separate } : {}),
  }
  return reviewChange('mounting', part, { mounting }, from)
}

export function validReviewMounts(mounts: readonly ReviewMount[]) {
  const sorted = mounts.slice().sort((a, b) => compareChangeInstants(a.from, b.from))
  return sorted.every((mount, i) => {
    const previous = sorted[i - 1]
    return Boolean(
      mount.gearId &&
        mount.slot &&
        mount.from &&
        (!mount.until || compareChangeInstants(mount.until, mount.from) > 0) &&
        (!previous || (previous.until && compareChangeInstants(previous.until, mount.from) <= 0)),
    )
  })
}

/** Whether every mounting carries its past start and, where it ended, its past end. */
export function pastReviewMounts(mounts: readonly (ReviewMount & { hasEnd: boolean })[]) {
  return mounts.every(mount => isPastInstant(mount.from) && (!mount.hasEnd || isPastInstant(mount.until)))
}

/** What a list of mountings still lacks, as the key of its text. */
export function reviewMountProblem(
  mounts: readonly (ReviewMount & { hasEnd: boolean })[],
  schema: EffectiveGearSchema,
  part: TypedPart,
) {
  if (!mounts.every(mount => mount.gearId && hasReviewPosition(schema, part, mount)) || !pastReviewMounts(mounts))
    return 'workshop.review.problems.mounts'
  return validReviewMounts(mounts) ? undefined : 'workshop.review.conversion.overlap'
}

export function conversionBatch(
  source: WorkshopTarget,
  conversion: ReviewConversionInput,
  mounts: readonly ReviewMount[],
  now = new Date().toISOString(),
) {
  if (conversion.action === 'keep') return [reviewChange('conversion', source, { conversion }, now)]
  const changes: ReviewChange[] = []
  const target: ReviewTarget =
    conversion.action === 'convert'
      ? { kind: 'part', localRef: 'converted-part' }
      : { kind: 'part', id: conversion.partId ?? '' }
  if (conversion.action === 'convert') {
    const created = mounts.reduce(
      (earliest, mount) => (compareChangeInstants(mount.from, earliest) < 0 ? mount.from : earliest),
      now,
    )
    changes.push(reviewChange('create', target, { sourceGearId: source.id }, created))
  }
  changes.push(...reviewMountChanges(target, mounts))
  changes.push(
    reviewChange('conversion', source, { conversion: { ...conversion, partId: target.id ?? target.localRef } }, now),
  )
  return changes
}

export function amendConversion(
  changes: readonly ReviewChange[],
  id: string,
  amend: (input: ReviewConversionInput) => ReviewConversionInput,
) {
  return changes.map(change => {
    if (change.kind !== 'conversion' || change.target.id !== id) return change
    const data = change.data as { conversion: ReviewConversionInput }
    return { ...change, data: { conversion: amend(data.conversion) } }
  })
}

export function addReviewEvent(input: ReviewConversionInput, next: ReviewEventChoice): ReviewConversionInput {
  return {
    ...input,
    eventChoices: [
      ...(input.eventChoices ?? []).filter(
        choice =>
          choice.source.id !== next.source.id ||
          choice.source.kind !== next.source.kind ||
          choice.target.id !== next.target.id ||
          choice.target.kind !== next.target.kind,
      ),
      next,
    ],
  }
}

export function addReplacedMount(input: ReviewConversionInput, mount: WorkshopSpan): ReviewConversionInput {
  return {
    ...input,
    replacedMounts: [...(input.replacedMounts ?? []), { ...mount, partId: input.partId ?? mount.partId }],
  }
}
