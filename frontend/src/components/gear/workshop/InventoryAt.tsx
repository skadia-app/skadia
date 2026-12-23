import { useState, type ReactNode } from 'react'
import type { WorkshopRow } from '@/api/workshop'
import { useDebounce } from '@/lib/useDebounce'
import { ReadState } from './readState'
import { withDetails } from './rows'
import { useRecords } from './useRecords'

/** All equipment and parts with their frozen definitions, as editors need them. */
export const inventoryQuery = { view: 'inventory', mount: 'all', detail: true } as const

export interface DatedInventory {
  rows: readonly WorkshopRow[]
  equipment: readonly WorkshopRow[]
  parts: readonly WorkshopRow[]
  /** The earlier instant the rows show and the revision they were read at; none for the rows of today. */
  past?: { at: string; revision: string }
  /** The rows still show another time than the chosen one. */
  pending: boolean
  failed: boolean
  retry: () => unknown
}

/**
 * Gives an editor the equipment and parts as they were at the time of its change: what is mounted where, and what is
 * filled in. While another time is read the editor stays as it is and learns that its rows are outdated. Only an
 * editor that opens in the past waits for them, because its first entries depend on them.
 */
export function InventoryAt({
  today,
  at,
  children,
}: {
  /** The current rows; they count for a change made now. */
  today: readonly WorkshopRow[]
  /** The instant of the change, none for now and an empty text while the time entered is not valid. */
  at: string | undefined
  children: (inventory: DatedInventory) => ReactNode
}) {
  const asked = useDebounce(at, 300)
  const records = useRecords(asked ? { ...inventoryQuery, asOf: asked } : inventoryQuery, true, true)
  const [shown, setShown] = useState<'today' | { at: string; revision: string; rows: readonly WorkshopRow[] }>()
  const settled = !!at && asked === at
  const failed = settled && records.failed
  const view = settled && !failed && !records.pending ? records.view : undefined
  if (at === undefined) {
    if (shown !== 'today') setShown('today')
  } else if (view && (typeof shown !== 'object' || shown.at !== at || shown.revision !== view.revision)) {
    setShown({ at, revision: view.revision, rows: withDetails(view.items, today) })
  }
  const past = typeof shown === 'object' && at !== undefined ? shown : undefined
  const rows = past ? past.rows : shown || !at ? today : undefined
  if (!rows) return <ReadState pending failed={failed} onRetry={records.retry} />
  return children({
    rows,
    past,
    equipment: rows.filter(row => row.target.kind === 'gear'),
    parts: rows.filter(row => row.target.kind === 'part'),
    pending: !!at && !view && !failed,
    failed,
    retry: records.retry,
  })
}
