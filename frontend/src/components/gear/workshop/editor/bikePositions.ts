import type { WorkshopRow } from '@/api/workshop'
import { bikeFamilies, shifterSides, type WorkshopSlot } from '@/lib/generatedGearSchema'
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

export const { left, right } = shifterSides

function bikePosition(family: BikeFamily, requested?: string, attributes?: Record<string, unknown>) {
  if (family !== 'shift_lever') return family
  if (requested === left || requested === right) return requested
  const side = attributes?.['position.left_right']
  return side === 'left' ? left : side === 'right' ? right : undefined
}

export interface BikeChoice {
  bikePosition?: string
  chooseSide: boolean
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
  const chooseSide = family === 'shift_lever' && !standard
  const position = bikePosition(family, standard && requested ? requested : side, attributes)
  const key = standard ? position : requested
  const slot = slots.find(s => s.key === key) ?? (!standard && slots.length === 1 ? slots[0] : undefined)
  return { slot, chooseSide, bikePosition: position }
}
