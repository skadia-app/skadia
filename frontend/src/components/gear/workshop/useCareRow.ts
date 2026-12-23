import type { WorkshopRow, WorkshopTarget } from '@/api/workshop'
import type { CareRow } from './maintenance/types'
import { lookup } from './rows'
import { useRecords } from './useRecords'

/**
 * The item an entry belongs to. A part can have left the equipment whose log still holds its work; the loaded rows lack
 * it then, and it is read on its own.
 */
export function useCareRow(target?: WorkshopTarget, rows: readonly CareRow[] = []) {
  const known = lookup(rows, target)
  const part = target?.kind === 'part'
  const read = useRecords(
    part
      ? { view: 'part', part: target.id, section: 'items', limit: 1 }
      : { view: 'equipment', gear: target?.id, limit: 1 },
    !!target && !known,
  )
  const found: WorkshopRow | undefined = part ? lookup(read.view?.items ?? [], target) : read.view?.gear
  return {
    row: known ?? found,
    /** The equipment the item was read with. */
    gear: known ? undefined : read.view?.gear,
    pending: !known && read.pending,
    failed: !known && read.failed,
    retry: read.retry,
  }
}
