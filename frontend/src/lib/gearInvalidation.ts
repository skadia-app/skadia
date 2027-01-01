import type { QueryClient } from '@tanstack/react-query'
import { GEAR_READ_KEYS } from '@/lib/queryKeys'
import { invalidateSegmentGearResults } from '@/lib/valueCheckInvalidation'

/** Reads outside the workshop that show the name, state or assignments of equipment. */
const GEAR_CHANGE_KEYS: readonly string[] = [
  ...GEAR_READ_KEYS,
  'gear-schema',
  'gear-documents',
  'gear-for-transfer',
  'gear-duplicate-candidates',
  'gear-distinct-pairs',
  'pending-review-gear',
  'activities',
]

interface GearChange {
  /** The activity whose detail was just written to the cache with the server's answer. It is not read again. */
  writtenActivityId?: string
  /** The workshop of the signed-in account, where it is known. */
  workshopKey?: readonly unknown[]
}

/**
 * After equipment was assigned, renamed, merged or deleted: everything that
 * names it, including the lists of times on segments. Resolves when the shown
 * equipment is read again.
 */
export async function invalidateAfterGearChange(
  qc: QueryClient,
  { writtenActivityId, workshopKey = ['workshop'] }: GearChange = {},
): Promise<void> {
  invalidateSegmentGearResults(qc)
  await Promise.all([
    qc.invalidateQueries({ queryKey: workshopKey }),
    ...GEAR_CHANGE_KEYS.map(key => qc.invalidateQueries({ queryKey: [key] })),
    qc.invalidateQueries(
      writtenActivityId === undefined
        ? { queryKey: ['activity'] }
        : { queryKey: ['activity'], predicate: query => query.queryKey[1] !== writtenActivityId },
    ),
  ])
}
