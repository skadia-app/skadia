import type { WorkshopOperation } from '@/api/workshop'
import { chronological } from './historyModel'

/** Entries recorded together for one instant: a change with its new part, cost and work. */
export interface HistoryEvent {
  key: string
  at: string
  /** The entry that names the event comes first. */
  operations: WorkshopOperation[]
}

export interface HistoryRelations {
  batches?: Record<string, string>
}

const ranks = ['move', 'rotation', 'work', 'service', 'status', 'opening', 'cost']
const rank = (operation: WorkshopOperation) => {
  const index = ranks.indexOf(operation.kind)
  return index < 0 ? ranks.length : index
}

/**
 * Joins the entries of one request into events, newest first. The request is the journal's own
 * relation; the time alone never joins entries, so two changes in the same minute stay apart.
 */
export function historyEvents(operations: readonly WorkshopOperation[], relations: HistoryRelations): HistoryEvent[] {
  const events = new Map<string, WorkshopOperation[]>()
  for (const operation of operations) {
    const batch = relations.batches?.[operation.id] ?? operation.requestId
    const key = JSON.stringify([batch, operation.at])
    const event = events.get(key)
    if (event) event.push(operation)
    else events.set(key, [operation])
  }
  return [...events]
    .sort(([, a], [, b]) => chronological(latest(b), latest(a)))
    .map(([key, entries]) => {
      const sorted = [...entries].sort((a, b) => rank(a) - rank(b) || chronological(a, b))
      return { key, at: sorted[0].at, operations: sorted }
    })
}

function latest(operations: readonly WorkshopOperation[]) {
  return operations.reduce((last, operation) => (chronological(last, operation) < 0 ? operation : last))
}
