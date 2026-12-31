import type { WorkshopChange, WorkshopRequest } from '@/api/workshop'
import { newUuid } from '@/lib/uuid'

/** Capture a fresh batch for review, the only place that numbers its changes: from 1, in list order. Its identifier and body are reused for submission retries. */
export function createWorkshopRequest(revision: string, changes: readonly WorkshopChange<object>[]): WorkshopRequest {
  return {
    requestId: newUuid(),
    revision,
    changes: changes.map((change, index) => ({ ...change, order: index + 1 })),
  }
}

/**
 * Puts what a form entered for "now" at another moment. A form keeps the instant it was opened with; the changes count
 * from the moment they are sent. Everything that starts with a change, e.g. its maintenance plan, moves along.
 */
export function movedTo<T>(value: T, from: string, to: string): T {
  if (value === from) return to as T
  if (Array.isArray(value)) return value.map(item => movedTo(item, from, to)) as T
  if (typeof value !== 'object' || value === null) return value
  return Object.fromEntries(Object.entries(value).map(([key, item]) => [key, movedTo(item, from, to)])) as T
}
