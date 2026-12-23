import type { TFunction } from 'i18next'
import type {
  WorkshopChange,
  WorkshopMove,
  RotationGroup,
  RotationMemberView,
  RotationView,
  WorkshopRow,
} from '@/api/workshop'
import type { EffectiveGearSchema } from '@/lib/gearSchema'
import type { WorkshopSlot } from '@/lib/generatedGearSchema'
import { formatUsageMetric, type RotationMetric } from '@/lib/gearUsageMetrics'
import { defaultsFor, definitionOf, excluded, isType, layoutOf, metadata, type TypedPart } from '../editor/catalog'
import { serializeIdentity } from '../editor/plan'
import { confirmed, lookup, nameOf } from '../rows'
import type { ResolvedChangeTime, WorkshopAnchor } from '../changeTimeValue'
import type { RotationMutation } from './types'

/** Whether parts of this kind take turns: they stay in use and record the wear that decides a swap. */
function canRotate(schema: EffectiveGearSchema, part: TypedPart) {
  const defaults = defaultsFor(schema, part)
  return defaults.behavior === 'reusable' && !!defaults.rotationMeasurement
}

/** Positions of the equipment that take a rotation. */
export function rotationPositions(gear: WorkshopRow, schema: EffectiveGearSchema) {
  return (layoutOf(schema, gear)?.slots ?? []).filter(
    slot => !slot.multiple && canRotate(schema, { typeKey: slot.componentType }) && !excluded(gear, slot),
  )
}

/** Whether a part is of the kind that takes turns at a position. */
export function rotationEligiblePart(
  part: Pick<WorkshopRow, 'target' | 'typeKey' | 'definition' | 'identity'>,
  componentType: string,
  schema: EffectiveGearSchema,
) {
  return part.target.kind === 'part' && isType(schema, part, componentType) && canRotate(schema, part)
}

function speedCount(value: unknown) {
  return typeof value === 'number' && Number.isInteger(value) && value > 0 ? value : undefined
}

function recordedNumber(row: WorkshopRow, attribute: string) {
  return speedCount(definitionOf(row)?.numbers?.[attribute] ?? row.attributes?.[attribute])
}

/** The number of speeds a part records, where its kind has one. */
export function partSpeeds(schema: EffectiveGearSchema, part: WorkshopRow) {
  const attribute = defaultsFor(schema, part).speedAttribute
  return attribute ? recordedNumber(part, attribute) : undefined
}

/** Whether a part's number of speeds matters at a position but is not recorded, and can be. */
export function missesSpeeds(schema: EffectiveGearSchema, part: WorkshopRow | undefined, slot?: WorkshopSlot) {
  return (
    !!slot?.speedAttribute &&
    !!part?.identity &&
    !!defaultsFor(schema, part).speedAttribute &&
    partSpeeds(schema, part) === undefined
  )
}

/** The number of speeds typed for a part, if it is a usable one. */
export function typedSpeeds(value: string | undefined) {
  return value ? speedCount(Number(value)) : undefined
}

/**
 * The number of speeds a rotation runs: that of the equipment, else of the
 * mounted member, else the one all members with a number share.
 */
export function driveSpeeds(
  gear: WorkshopRow,
  slot: WorkshopSlot | undefined,
  members: readonly { speeds?: number; mounted: boolean }[],
) {
  if (!slot?.speedAttribute) return undefined
  const own = recordedNumber(gear, slot.speedAttribute)
  if (own !== undefined) return own
  for (const group of [members.filter(member => member.mounted), members]) {
    const known = new Set(group.flatMap(member => member.speeds ?? []))
    if (known.size === 1) return [...known][0]
  }
  return undefined
}

/** Says that a part has another number of speeds than the rotation runs; nothing while either is unknown. */
export function speedMisfit(speeds: number | undefined, drive: number | undefined, t: TFunction) {
  return speeds !== undefined && drive !== undefined && speeds !== drive
    ? t('workshop.changes.preview.speedMismatch', { speeds, drive })
    : undefined
}

/** What is left until the limit, in words; a negative rest is past it, a missing one unclear. */
export function limitStatus(
  metric: RotationMetric,
  left: number | undefined,
  units: Parameters<typeof formatUsageMetric>[2],
  t: TFunction,
) {
  if (left === undefined) return t('workshop.rotation.unclear')
  if (left < 0) return t('workshop.rotation.overdue', { value: formatUsageMetric(metric, -left, units) })
  if (left === 0) return t('workshop.rotation.due')
  return t('workshop.rotation.remaining', { value: formatUsageMetric(metric, left, units) })
}

/** Records the number of speeds on a part that has none. */
function speedChange(
  schema: EffectiveGearSchema,
  part: WorkshopRow,
  speeds: number,
  at = new Date().toISOString(),
): WorkshopChange<object> {
  const attribute = defaultsFor(schema, part).speedAttribute ?? ''
  const current = metadata(part)
  const identity = serializeIdentity({ ...current, attributes: { ...current.attributes, [attribute]: speeds } })
  return { kind: 'edit', at, target: part.target, data: { identity } }
}

export function speedChanges(
  schema: EffectiveGearSchema,
  parts: ReadonlyMap<string, WorkshopRow>,
  speeds: readonly { partId: string; speeds: number }[],
  at?: string,
) {
  return speeds.flatMap(({ partId, speeds }) => {
    const part = parts.get(partId)
    return part ? [speedChange(schema, part, speeds, at)] : []
  })
}

export type RotationPlace = 'here' | 'stock' | 'other'
export type RotationLock = 'unconfirmed' | 'attachedToAssembly' | 'mountedElsewhere' | 'unknown' | 'ended'

/** Where a part is for a rotation, and what keeps it from joining apart from its number of speeds. */
export function rotationPlace(part: WorkshopRow, gearId: string): { place: RotationPlace; lock?: RotationLock } {
  const at = part.today
  if (!confirmed(part)) return { place: 'other', lock: 'unconfirmed' }
  if (at.state === 'retired' || at.state === 'consumed') return { place: 'other', lock: 'ended' }
  if (at.parentId) return { place: 'other', lock: 'attachedToAssembly' }
  const holder = at.gearId ?? at.presumedGearId
  if (holder) return holder === gearId ? { place: 'here' } : { place: 'other', lock: 'mountedElsewhere' }
  return at.free ? { place: 'stock' } : { place: 'other', lock: 'unknown' }
}

/** Names the equipment or assembly that holds a part. */
export function holderText(part: Pick<WorkshopRow, 'today'>, inventory: readonly WorkshopRow[], t: TFunction) {
  const { parentId, gearId, presumedGearId } = part.today
  if (parentId) {
    const holder = lookup(inventory, { kind: 'part', id: parentId })
    return holder
      ? t('workshop.rotation.join.inAssembly', { name: nameOf(holder) })
      : t('workshop.rotation.state.attachedToAssembly')
  }
  const holder = lookup(inventory, { kind: 'gear', id: gearId ?? presumedGearId ?? '' })
  if (!holder) return t('workshop.rotation.state.mountedElsewhere')
  return t(gearId ? 'workshop.rotation.join.mountedOn' : 'workshop.rotation.join.presumedOn', { name: holder.name })
}

export function rotationCommand(
  gearId: string,
  mutation: RotationMutation,
  at = new Date().toISOString(),
): WorkshopChange<{ rotation: RotationMutation }> {
  return { kind: 'rotation', at, target: { kind: 'gear', id: gearId }, data: { rotation: mutation } }
}

export function groupSettings(group: RotationGroup): Omit<RotationGroup, 'createdAt'> {
  return {
    id: group.id,
    gearId: group.gearId,
    position: group.position,
    legacy: group.legacy,
    name: group.name,
    memberIds: group.memberIds,
    order: group.order,
    interval: group.interval,
  }
}

/** Adds a part to a rotation, last in its order. */
export function enrolMember(group: RotationView, partId: string) {
  return rotationCommand(group.gearId, {
    kind: 'set',
    group: {
      ...groupSettings(group),
      memberIds: [...group.memberIds, partId],
      order: group.order?.length ? [...group.order, partId] : undefined,
    },
  })
}

export function rotationMountCommand(
  rotation: RotationView,
  row: RotationMemberView,
  { at, anchor, beforeId }: Extract<ResolvedChangeTime, { ok: true }>,
): WorkshopChange<{ moves: WorkshopMove[]; anchor?: WorkshopAnchor }> | undefined {
  if (!row.candidate.selectable || row.partId === rotation.occupantPartId) return undefined
  const moves: WorkshopMove[] = []
  if (rotation.occupantPartId) moves.push({ partId: rotation.occupantPartId })
  moves.push({ partId: row.partId, gearId: rotation.gearId, slot: rotation.position })
  return { kind: 'move', at, beforeId, target: { kind: 'part', id: row.partId }, data: { moves, anchor } }
}
