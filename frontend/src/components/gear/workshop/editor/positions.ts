import type { WorkshopRow } from '@/api/workshop'
import type { WorkshopSlot } from '@/lib/generatedGearSchema'
import { targetKey, uniqueRows } from '../rows'
import { definitionOf, parentKey } from './catalog'

/** A position a part may take, with the part that already holds it. */
export interface Position {
  slot: WorkshopSlot
  occupant?: WorkshopRow
}

/** Finds the part that keeps another one from a position on a holder. */
export type OccupantOf = (
  holder: WorkshopRow | undefined,
  slotKey: string | undefined,
  standardBikeSlot?: boolean,
) => WorkshopRow | undefined

interface Claim {
  key: string
  /** The position that makes the claim; parts at the same position share it if it takes several. */
  slot: string
  exclusive: boolean
}

/**
 * Tells which part holds a position, by the rule the server applies to every move. A position holds one part unless
 * the layout lets it take several; of alternatives such as tube and sealant only one is used, and a part in a mounted
 * assembly also holds the position it has on the equipment, e.g. the front tire. Without a layout each name is one
 * position. Parts that leave with the same change hold nothing.
 */
export function occupancy(rows: readonly WorkshopRow[], leaving: readonly (string | undefined)[] = []): OccupantOf {
  const all = uniqueRows(rows)
  const byKey = new Map(all.map(row => [targetKey(row.target), row]))
  const gone = new Set(leaving)

  function claims(holder: WorkshopRow, name: string, part?: WorkshopRow): Claim[] {
    const layoutSlot = (row: WorkshopRow, key: string | undefined) =>
      definitionOf(row)?.template?.slots?.find(slot => slot.key === key)
    const key = targetKey(holder.target)
    const slot = layoutSlot(holder, name)
    // A free-text name on an older part still claims its own place.
    const extra = part?.at.bikePosition === name ? holder.bikeSlots?.find(item => item.key === name) : undefined
    const exclusive = !(slot ?? extra)?.multiple
    const own: Claim[] = [{ key: `${key}/${name}`, slot: name, exclusive }]
    if (slot?.alternative) own.push({ key: `${key}//${slot.alternative}`, slot: name, exclusive: false })
    const outer = gone.has(holder.target.id) ? undefined : byKey.get(parentKey(holder))
    const projected = outer && layoutSlot(outer, holder.at.slot)?.projects?.[name]
    if (projected) own.push({ key: `${targetKey(outer.target)}/${projected}`, slot: projected, exclusive })
    return own
  }

  // The documented position can be known even when the local name is empty.
  const bikeHeld = new Map<string, WorkshopRow>()
  function recordBikePosition(holder: WorkshopRow, row: WorkshopRow) {
    const { bikePosition, gearId } = row.at
    if (!bikePosition) return
    bikeHeld.set(targetKey(holder.target) + '/' + bikePosition, row)
    if (gearId && !gone.has(holder.target.id))
      bikeHeld.set(targetKey({ kind: 'gear', id: gearId }) + '/' + bikePosition, row)
  }

  const held = new Map<string, (Claim & { row: WorkshopRow })[]>()
  for (const row of all) {
    const holder = gone.has(row.target.id) ? undefined : byKey.get(parentKey(row))
    if (!holder) continue
    recordBikePosition(holder, row)
    if (!row.at.slot) continue
    for (const claim of claims(holder, row.at.slot, row)) {
      const list = held.get(claim.key) ?? []
      list.push({ ...claim, row })
      held.set(claim.key, list)
    }
  }

  function bikeOccupant(holder: WorkshopRow, name: string) {
    if (holder.bikeSlots?.some(slot => slot.key === name && slot.multiple))
      return held.get(targetKey(holder.target) + '/' + name)?.find(other => other.exclusive)?.row
    const local = bikeHeld.get(targetKey(holder.target) + '/' + name)
    return (
      local ??
      (holder.at.gearId ? bikeHeld.get(targetKey({ kind: 'gear', id: holder.at.gearId }) + '/' + name) : undefined)
    )
  }

  return (holder, slotKey, standardBikeSlot) => {
    const name = slotKey?.trim()
    if (!holder || !name) return undefined
    if (standardBikeSlot) return bikeOccupant(holder, name)
    for (const claim of claims(holder, name)) {
      // Alternatives exclude each other, not the parts at the same one.
      const rival = held
        .get(claim.key)
        ?.find(other => (other.slot === claim.slot ? claim.exclusive || other.exclusive : true))
      if (rival) return rival.row
    }
    return undefined
  }
}

/** The positions with the parts that hold them. */
export function withOccupants(holder: WorkshopRow | undefined, slots: readonly WorkshopSlot[], occupantOf: OccupantOf) {
  return slots.map(
    (slot): Position => ({ slot, occupant: occupantOf(holder, slot.key, holder?.bikeSlots?.includes(slot)) }),
  )
}

/** The position asked for, taken or not, else the only free one. A position is never swapped for another silently. */
export function pickPosition(positions: readonly Position[], requested: string | undefined) {
  const asked = positions.find(position => position.slot.key === requested)
  if (asked) return asked
  const free = positions.filter(position => !position.occupant)
  return free.length === 1 ? free[0] : undefined
}
