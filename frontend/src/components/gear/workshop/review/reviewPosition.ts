import type { WorkshopRow } from '@/api/workshop'
import type { EffectiveGearSchema } from '@/lib/gearSchema'
import { additionalSlots, chooseBikePlace } from '../editor/bikePositions'
import { bikeFamilyOf, definitionOf, freeCrankMeter, layoutOf, openSlots, type TypedPart } from '../editor/catalog'
import type { ReviewMount } from './reviewTypes'

export type ReviewPart = TypedPart & Pick<WorkshopRow, 'attributes'>
export type ReviewPlace = Pick<ReviewMount, 'gearId' | 'parentId' | 'slot' | 'bikePosition'>

/** New bike placements always require both the local slot and the independently checked position. */
export function hasReviewPosition(
  schema: EffectiveGearSchema,
  part: TypedPart,
  { slot, bikePosition }: Pick<ReviewPlace, 'slot' | 'bikePosition'>,
  holder?: WorkshopRow,
) {
  if (bikeFamilyOf(schema, part)) return !!slot && !!bikePosition
  return !!slot || (!!holder && (freeCrankMeter(schema, holder, part) || !layoutOf(schema, holder)?.slots?.length))
}

/** Suggest a position for a new choice only. A recorded attachment keeps even an empty local key. */
export function reviewPosition(
  schema: EffectiveGearSchema,
  holder: WorkshopRow | undefined,
  part: ReviewPart,
  inventory: readonly WorkshopRow[],
  requested = '',
  side?: string,
) {
  const slots = holder && !freeCrankMeter(schema, holder, part) ? openSlots(schema, holder, part, inventory) : []
  const family = bikeFamilyOf(schema, part)
  if (family && holder) {
    const standard = additionalSlots(holder, definitionOf(holder)?.template?.key).length > 0
    const bike = chooseBikePlace(family, slots, standard, requested, side, part.attributes ?? part.identity?.attributes)
    return {
      slots,
      sides: slots.length ? bike.sides : undefined,
      selection: { slot: bike.slot?.key ?? '', bikePosition: bike.bikePosition },
    }
  }
  const slot = slots.find(item => item.key === requested) ?? (slots.length === 1 ? slots[0] : undefined)
  return { slots, sides: undefined, selection: { slot: slot?.key ?? '', bikePosition: undefined } }
}
