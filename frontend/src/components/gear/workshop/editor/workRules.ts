import type { WorkshopAssemblyAction, WorkshopRow } from '@/api/workshop'
import type { EffectiveGearSchema } from '@/lib/gearSchema'
import { defaultsFor, definitionOf } from './catalog'

export type WorkProblem = 'volume' | 'closure' | 'count' | 'replaceSet' | 'unknownSize'

/** How many pieces a set such as the spokes of a wheel has, when that is recorded. */
export function setSizeOf(
  schema: EffectiveGearSchema,
  row: Pick<WorkshopRow, 'typeKey' | 'identity' | 'definition' | 'attributes'>,
) {
  const key = defaultsFor(schema, row).quantityAttribute ?? ''
  const size = definitionOf(row)?.numbers?.[key] ?? row.attributes?.[key]
  return typeof size === 'number' ? size : undefined
}

/**
 * What keeps assembly work from being recorded, whether it is entered new,
 * comes with a template or corrects an earlier entry. The server applies the
 * same limits to the whole history.
 */
export function workProblem(
  action: Pick<WorkshopAssemblyAction, 'kind' | 'volume' | 'count' | 'confirmedClosed' | 'confirmedUnknownSize'>,
  { setSize, needsClosure }: { setSize?: number; needsClosure?: boolean } = {},
): WorkProblem | undefined {
  const { kind, volume = 0, count = 0 } = action
  if ((kind === 'initialFill' || kind === 'refill') && !(volume > 0)) return 'volume'
  if ((kind === 'initialFill' || kind === 'keepFill') && needsClosure && !action.confirmedClosed) return 'closure'
  if (kind !== 'partialReplacement') return undefined
  if (!Number.isSafeInteger(count) || count <= 0 || (setSize !== undefined && count > setSize)) return 'count'
  if (count === setSize) return 'replaceSet'
  return setSize === undefined && !action.confirmedUnknownSize ? 'unknownSize' : undefined
}
