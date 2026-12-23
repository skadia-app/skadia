import type { WorkshopRow, WorkshopTarget } from '@/api/workshop'

/** One key for a piece of equipment or a part, e.g. in a map or as the value of a choice. */
export function targetKey(target: WorkshopTarget) {
  return `${target.kind}:${target.id}`
}

/** What a part is mounted on: an assembly, else the equipment. */
export function holderOf(place: { parentId?: string; gearId?: string }): WorkshopTarget | undefined {
  if (place.parentId) return { kind: 'part', id: place.parentId }
  return place.gearId ? { kind: 'gear', id: place.gearId } : undefined
}

/** Each piece of equipment and part once; the row of the last group that has it counts. */
export function uniqueRows<T extends Pick<WorkshopRow, 'target'>>(...groups: readonly (readonly T[] | undefined)[]) {
  return [...new Map(groups.flatMap(group => group ?? []).map(row => [targetKey(row.target), row])).values()]
}

export function lookup<T extends Pick<WorkshopRow, 'target'>>(
  rows: readonly T[],
  target?: { kind: string; id?: string },
) {
  return target && rows.find(row => row.target.kind === target.kind && row.target.id === target.id)
}

/** The name of equipment, or name and number of a part: "Chain #3". */
export function nameOf(row: Pick<WorkshopRow, 'name' | 'number'>) {
  return row.number ? `${row.name} #${row.number}` : row.name
}

/** The names of the equipment among the rows, by id. */
export function gearNames(rows: readonly Pick<WorkshopRow, 'target' | 'name'>[]) {
  return new Map(rows.filter(row => row.target.kind === 'gear').map(row => [row.target.id, row.name]))
}

/**
 * Whether an entry belongs to the equipment and can be the target of a change. Proposals, rejected and converted
 * entries cannot; the server refuses them.
 */
export function confirmed(row: Pick<WorkshopRow, 'review'>) {
  return row.review === 'confirmed' || row.review === 'none'
}

/** Whether equipment has a type that has to be checked: a part type, an ambiguous or an unknown one. */
export function needsTypeCheck(row: Pick<WorkshopRow, 'classification' | 'review' | 'target'>) {
  return !!row.classification && row.target.kind === 'gear' && confirmed(row)
}

/** Whether an entry can take or become part of a mounting: confirmed and neither retired nor used up. */
export function usable(row: Pick<WorkshopRow, 'review' | 'at'>) {
  return confirmed(row) && row.at.state !== 'retired' && row.at.state !== 'consumed'
}

/** The parts on a piece of equipment, those in its assemblies included. */
export function mountedOn(rows: readonly WorkshopRow[], gearId: string) {
  return rows.filter(
    row => row.target.kind === 'part' && confirmed(row) && row.at.gearId === gearId && row.at.state === 'mounted',
  )
}

/**
 * Whether an entry still asks for maintenance. The server decides this for every place at once: nothing is due on what
 * is retired or used up, nor on a part of retired equipment.
 */
export function remindsOf(row: { today?: Partial<Pick<WorkshopRow['today'], 'reminders'>> }) {
  return row.today?.reminders !== false
}

/** The rows of an earlier time. One whose record starts later has no details of its own then; today's stand in. */
export function withDetails(rows: readonly WorkshopRow[], today: readonly WorkshopRow[]) {
  const current = new Map(today.map(row => [targetKey(row.target), row]))
  return rows.map(row => {
    const { identity, definition } = (!row.identity && current.get(targetKey(row.target))) || row
    return { ...row, identity, definition }
  })
}
