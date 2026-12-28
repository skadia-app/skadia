import type { WorkshopRow } from '@/api/workshop'
import type { EffectiveGearSchema } from '@/lib/gearSchema'
import type { WorkshopSlot } from '@/lib/generatedGearSchema'
import { holderOf, lookup, targetKey } from '../rows'
import {
  acceptsReplacement,
  bikeFamilyOf,
  catalogSlots,
  configuration,
  contradicted,
  definitionOf,
  excluded,
  availableSlots,
  parentKey,
  replacementSlot,
  slotsFor,
  targets,
  type TypedPart,
} from './catalog'
import { additionalSlots, chooseBikePlace, type BikeChoice } from './bikePositions'
import type { Draft, EditorInput } from './plan'
import { occupancy, pickPosition, withOccupants, type OccupantOf, type Position } from './positions'

/** Where a change puts a part and which positions it may choose there. */
export interface Placement {
  parents: WorkshopRow[]
  destKey: string
  parent?: WorkshopRow
  /** Positions of the layout that fit the part, including those the configuration excludes. */
  fitting: WorkshopSlot[]
  /** Positions to choose from, taken ones with the part that holds them. */
  positions: Position[]
  /** The position the replaced part had in the layout. */
  oldSlot?: WorkshopSlot
  slot?: WorkshopSlot
  slotKey?: string
  bike?: BikeChoice
  occupantOf: OccupantOf
}

interface Placed {
  source?: WorkshopRow
  swap: boolean
  /** The recorded part that is placed; none while it is new. */
  primary?: WorkshopRow
  /** What decides where the part fits. */
  part: TypedPart
  attributes?: Record<string, unknown>
}

function bikePlace(
  schema: EffectiveGearSchema,
  parent: WorkshopRow | undefined,
  part: TypedPart,
  slots: WorkshopSlot[],
  requested: string | undefined,
  side: string | undefined,
  attributes: Record<string, unknown> | undefined,
  previous?: WorkshopRow,
) {
  const family = bikeFamilyOf(schema, part)
  if (!family || !parent) return
  const standard = additionalSlots(parent, definitionOf(parent)?.template?.key).length > 0
  return chooseBikePlace(
    family,
    slots,
    standard,
    requested || (standard ? undefined : previous?.at.slot),
    side || previous?.at.bikePosition,
    attributes,
  )
}

/**
 * Finds the place of the part. A swap keeps the position of the replaced part, or changes to its alternative. If that
 * part was taken over without a position, the replacement takes a free one, as any other part does.
 */
export function placePart(
  schema: EffectiveGearSchema,
  { equipment, inventory }: Pick<EditorInput, 'equipment' | 'inventory'>,
  d: Pick<Draft, 'parent' | 'slot'> & Partial<Pick<Draft, 'swapSlot' | 'bikePosition'>>,
  { source, swap, primary, part, attributes }: Placed,
): Placement {
  const rows = [...equipment, ...inventory]
  const destKey = swap && source ? parentKey(source) : d.parent
  const parents = targets(schema, equipment, inventory, part, primary)
  const parent = parents.find(p => targetKey(p.target) === destKey)
  const fitting = slotsFor(schema, parent, part)
  const occupantOf = occupancy(rows, [primary?.target.id, source?.target.id])
  const requested = swap ? d.swapSlot : d.slot
  const available = availableSlots(schema, rows, parent, part, fitting)
  const bike = bikePlace(
    schema,
    parent,
    part,
    available,
    requested,
    d.bikePosition,
    attributes ?? primary?.attributes,
    swap ? source : undefined,
  )
  if (bike) {
    return {
      parents,
      destKey,
      parent,
      fitting,
      bike,
      positions: withOccupants(parent, available, occupantOf),
      slot: bike.slot,
      slotKey: bike.slot?.key,
      occupantOf,
    }
  }
  const { current: oldSlot, next } = swap
    ? replacementSlot(schema, lookup(rows, source && holderOf(source.at)), source, part)
    : {}
  // Only a swap between alternatives may change the configuration that excludes a position.
  const open = next || oldSlot ? [] : available
  const positions = withOccupants(parent, open, occupantOf)
  const slot = next ?? pickPosition(positions, requested)?.slot
  // Without a layout a position is a free name.
  const named = parent?.identity?.definition.template ? '' : swap ? source?.at.slot : d.slot
  return { parents, destKey, parent, fitting, positions, oldSlot, slot, slotKey: slot?.key ?? named, occupantOf }
}

/**
 * The position to start with when another holder is chosen: the one the part has now if it is free there, else the only
 * free one. The catalog's positions count for a holder without a layout of its own.
 */
export function suggestedSlot(
  schema: EffectiveGearSchema,
  holder: WorkshopRow | undefined,
  part: TypedPart,
  occupantOf: OccupantOf,
  current?: string,
): string {
  // Never infer a shifter side from the only free slot or from a custom slot name.
  if (bikeFamilyOf(schema, part)) return ''
  const slots = holder && slotsFor(schema, holder, part).filter(slot => !excluded(holder, slot))
  const positions = withOccupants(holder, slots?.length ? slots : catalogSlots(schema, holder, part), occupantOf)
  const same = positions.find(({ slot, occupant }) => slot.key === current && !occupant)
  return (same ?? pickPosition(positions, undefined))?.slot.key ?? ''
}

/** What keeps the part from its place. `occupied` comes with the positions it is about. */
export function placeProblem(
  { parent, fitting, positions, oldSlot, slot, slotKey, occupantOf, bike }: Placement,
  { source, swap, fill }: { source?: WorkshopRow; swap: boolean; fill: boolean },
): { problem?: 'parent' | 'misfit' | 'occupied' | 'excluded' | 'slot'; occupied?: Position[] } {
  if (swap && source && parentKey(source) && (!parent || (oldSlot && !slot))) return { problem: 'misfit' }
  if (!parent) return { problem: 'parent' }
  // The preview considers the entire bike, including older and indirect mounts.
  if (bike) return slot && bike.bikePosition ? {} : { problem: 'slot' }
  const occupant = occupantOf(parent, slotKey)
  if (occupant)
    return { problem: 'occupied', occupied: [{ slot: slot ?? { key: slotKey ?? '', componentType: '' }, occupant }] }
  if (!slot && fitting.length) {
    if (!positions.length) return { problem: 'excluded' }
    if (positions.every(position => position.occupant)) return { problem: 'occupied', occupied: positions }
    return { problem: 'slot' }
  }
  if (fill && (!slot?.requiresClosed?.length || parent.target.kind !== 'part')) return { problem: 'slot' }
  return {}
}

/**
 * The settings the holder needs for the position. Only a swap between alternatives brings one, e.g. from tube to
 * tubeless, and only if a single value offers the position; otherwise the setup rules the position out.
 */
export function requiredSetup({ parent, slot, oldSlot }: Placement, swap: boolean) {
  const setup: Record<string, string> = {}
  if (!parent || !slot) return { setup, possible: true }
  const conditions = contradicted(slot, configuration(parent))
  const switches = swap && !!slot.alternative && slot.alternative === oldSlot?.alternative
  for (const condition of conditions) if (condition.values.length === 1) setup[condition.ref] = condition.values[0]
  const possible = !conditions.length || (switches && conditions.every(condition => condition.values.length === 1))
  return { setup: possible ? setup : {}, possible }
}

/** Where the replaced part goes when it is mounted again: to a place of its own or to that of its replacement. */
export interface Departure {
  destinations: WorkshopRow[]
  destination?: WorkshopRow
  positions: Position[]
  slotKey?: string
  bike?: BikeChoice
  occupantOf: OccupantOf
  problem?: 'exchange' | 'departure' | 'departureOccupied'
  occupant?: WorkshopRow
}

/**
 * Plans the way out of the replaced part. Its replacement already holds the position it goes to, so the old part
 * cannot take that one again.
 */
export function placeOldPart(
  schema: EffectiveGearSchema,
  { equipment, inventory }: Pick<EditorInput, 'equipment' | 'inventory'>,
  d: Draft,
  source: WorkshopRow,
  existing: WorkshopRow | undefined,
  replacement: WorkshopRow,
): Departure {
  const exchange = d.disposition === 'exchange'
  const destinations = targets(schema, equipment, inventory, source, source)
  const key = exchange ? existing && parentKey(existing) : d.parent
  const destination = destinations.find(p => targetKey(p.target) === key)
  const others = inventory.filter(row => row.target.id !== replacement.target.id)
  const occupantOf = occupancy([...equipment, ...others, replacement], [source.target.id])
  const slots = availableSlots(
    schema,
    [...equipment, ...inventory],
    destination,
    source,
    slotsFor(schema, destination, source),
  )
  const positions = withOccupants(destination, slots, occupantOf)
  const departure = { destinations, destination, positions, occupantOf }
  const exchanged = exchange ? existing : undefined
  const bike = bikePlace(
    schema,
    destination,
    source,
    slots,
    d.slot,
    d.departurePosition,
    source.attributes ?? source.identity?.attributes,
    exchanged,
  )
  // Local occupancy is advisory for bike parts. Review resolves conflicts on both sides of the exchange.
  if (bike)
    return {
      ...departure,
      bike,
      slotKey: bike.slot?.key,
      problem: bike.slot && bike.bikePosition ? undefined : 'departure',
    }
  // The other part's position decides an exchange; the old part takes another one only if that part had none.
  const left = exchanged?.at.slot
  const position = pickPosition(positions, left || d.slot)
  const laidOut =
    !!left && !!(destination && definitionOf(destination))?.template?.slots?.some(slot => slot.key === left)
  const misfit = exchange && (!destination || (laidOut && position?.slot.key !== left))
  const slotKey = position?.slot.key ?? (slots.length ? undefined : exchange ? left : d.slot)
  const occupant = occupantOf(destination, slotKey)
  const full = positions.length > 0 && positions.every(p => p.occupant)
  let problem: Departure['problem']
  if (misfit) problem = 'exchange'
  else if (!destination) problem = 'departure'
  else if (occupant || full) problem = 'departureOccupied'
  else if (slots.length && !position) problem = 'departure'
  return { ...departure, slotKey, occupant: occupant ?? (full ? positions[0].occupant : undefined), problem }
}

/** Whether a recorded part can take the place another one holds, i.e. replace it there. */
export function canReplace(
  schema: EffectiveGearSchema,
  rows: readonly WorkshopRow[],
  occupant: WorkshopRow,
  part: WorkshopRow,
) {
  return acceptsReplacement(schema, lookup(rows, holderOf(occupant.at)), occupant, part)
}
