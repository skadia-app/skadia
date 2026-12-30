import type { WorkshopRow } from '@/api/workshop'
import { bikeFamilies, crankArmSides, remoteSides, shifterSides, type WorkshopSlot } from '@/lib/generatedGearSchema'
import { isPersonalKey } from '@/lib/gearSchemaHelpers'

export type BikeFamily = (typeof bikeFamilies)[keyof typeof bikeFamilies]

const families = new Map<string, BikeFamily>(Object.entries(bikeFamilies))

/** Only standard positions group the three otherwise independent shifter types. */
export function bikeFamily(keys: readonly string[]): BikeFamily | undefined {
  for (const key of keys) {
    const family = families.get(key)
    if (family) return family
  }
}

export function additionalSlots(holder: WorkshopRow | undefined, templateKey?: string) {
  return templateKey && isPersonalKey(templateKey) ? [] : (holder?.bikeSlots ?? [])
}

export type BikeSides = typeof shifterSides | typeof remoteSides | typeof crankArmSides

const sidesByFamily: Partial<Record<BikeFamily, BikeSides>> = {
  shift_lever: shifterSides,
  crank_arm: crankArmSides,
  handlebar_remote: remoteSides,
}
const sideKeys = new Set<string>(Object.values(sidesByFamily).flatMap(sides => Object.values(sides)))

export function isBikeSide(position: string | undefined) {
  return !!position && sideKeys.has(position)
}

export function isCrankArmSide(position: string | undefined) {
  return position === crankArmSides.left || position === crankArmSides.right
}

/** A meter follows the arm's side, including on a stored crankset. It has no bike slot of its own. */
export function meterSide(location: WorkshopRow['at'], holder?: WorkshopRow['at']) {
  if (!location.parentId) return
  if (isCrankArmSide(holder?.bikePosition)) return holder?.bikePosition
  if (!holder && isCrankArmSide(location.position)) return location.position
}

function bikePosition(family: BikeFamily, requested?: string, attributes?: Record<string, unknown>) {
  const sides = sidesByFamily[family]
  if (!sides) return family
  if (requested === sides.left || requested === sides.right) return requested
  if (family !== 'shift_lever' && family !== 'crank_arm') return
  const side = attributes?.['position.left_right']
  return side === 'left' || side === 'right' ? sides[side] : undefined
}

export interface BikeChoice {
  bikePosition?: string
  sides?: BikeSides
  slot?: WorkshopSlot
}

/** A local name in a personal layout never encodes a side, even if it matches a standard key. */
export function chooseBikePlace(
  family: BikeFamily,
  slots: readonly WorkshopSlot[],
  standard: boolean,
  requested?: string,
  side?: string,
  attributes?: Record<string, unknown>,
): BikeChoice {
  const sides = standard ? undefined : sidesByFamily[family]
  const position = bikePosition(family, standard && requested ? requested : side, attributes)
  const key = standard ? position : requested
  const slot = slots.find(s => s.key === key) ?? (!standard && slots.length === 1 ? slots[0] : undefined)
  return { slot, sides, bikePosition: position }
}
