import type { WorkshopExchange, WorkshopMetric, WorkshopMove, WorkshopOperation, WorkshopTotals } from '@/api/workshop'
import { compareChangeInstants } from '../changeTimeValue'
import { chronological, servicePayload } from './historyModel'
import { operationForEdit } from '../operationEdit'

/** Entries recorded together for one instant: a change with its new part, cost and work. */
export interface HistoryEvent {
  key: string
  at: string
  /** The entry that names the event comes first. */
  operations: WorkshopOperation[]
  exchanges: WorkshopExchange[]
  /** The entries whose moves the exchanges describe. */
  moved: ReadonlySet<string>
}

export interface HistoryRelations {
  exchanges?: Record<string, WorkshopExchange[]>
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
      return {
        key,
        at: sorted[0].at,
        operations: sorted,
        ...eventExchanges(sorted, relations.exchanges),
      }
    })
}

// A page containing only the arrival also carries the full replacement. After
// loading the departure's page the event still has only one exchange there.
function eventExchanges(entries: WorkshopOperation[], byId: HistoryRelations['exchanges']) {
  const moved = new Set(entries.filter(op => byId?.[op.id]?.length).map(op => op.id))
  const { exchanges, installed } = uniqueExchanges(entries.flatMap(op => byId?.[op.id] ?? []))
  const intermediate = new Set(exchanges.flatMap(exchange => exchange.intermediateOperationIds ?? []))
  for (const { id, data } of entries) {
    if (
      data?.moves?.length &&
      (intermediate.has(id) || data.moves.every(move => (move.gearId || move.parentId) && installed.has(move.partId)))
    )
      moved.add(id)
  }
  return { exchanges, moved }
}

function uniqueExchanges(items: WorkshopExchange[]) {
  const replacements = new Set<string>()
  const installed = new Set<string>()
  const exchanges = items.filter(item => {
    const { gearId, parentId, position, removedPartId, mountedPartId, removedSince } = item
    if ((!gearId && !parentId) || !removedPartId || !mountedPartId) return true
    const key = JSON.stringify([gearId, parentId, position, removedPartId, mountedPartId, removedSince])
    if (replacements.has(key)) return false
    replacements.add(key)
    installed.add(mountedPartId)
    return true
  })
  return { exchanges, installed }
}

function latest(operations: readonly WorkshopOperation[]) {
  return operations.reduce((last, operation) => (chronological(last, operation) < 0 ? operation : last))
}

/** These statements describe the part that stays, even when an exchange names it as outgoing. */
export function documentsSide(move: WorkshopMove) {
  return move.positionReason === 'precision' || move.positionReason === 'pair'
}

export function hasMoveDetails(move: WorkshopMove) {
  return documentsSide(move) || move.remoteFunctions !== undefined
}

/** The entries that add to the old and new part: neither the bare move nor the creation of a moved part does. */
export function eventFacts({ operations, exchanges, moved }: HistoryEvent) {
  const parts = new Set(exchanges.flatMap(item => [item.removedPartId, item.mountedPartId]))
  return operations.filter(
    ({ id, kind, target, data, origin, evidenceOnly }) =>
      origin ||
      evidenceOnly ||
      (moved.has(id)
        ? data?.reason || data?.anchor || data?.actions?.length || data?.moves?.some(hasMoveDetails)
        : !((kind === 'create' || kind === 'edit') && parts.has(target.id))),
  )
}

/** A change at one place; `to` is where the same part went when it only changed its place. */
export type PlaceChange = WorkshopExchange & { to?: WorkshopExchange }

/** Joins a part that left one place and came to another in the same change into one line from there to here. */
export function joinTransfers(exchanges: readonly WorkshopExchange[]): PlaceChange[] {
  const arrival = (item: WorkshopExchange) =>
    item.removedPartId && !item.mountedPartId
      ? exchanges.find(other => !other.removedPartId && other.mountedPartId === item.removedPartId)
      : undefined
  const joined = new Set(exchanges.map(arrival))
  return exchanges.filter(item => !joined.has(item)).map(item => ({ ...item, to: arrival(item) }))
}

export function exchangeTitle(exchanges: readonly WorkshopExchange[]) {
  if (exchanges.some(item => item.removedPartId && item.mountedPartId)) return 'workshop.history.event.swap'
  if (exchanges.every(item => item.mountedPartId)) return 'workshop.history.event.mounting'
  if (exchanges.every(item => item.removedPartId)) return 'workshop.history.event.removal'
  return 'workshop.changes.kinds.move'
}

/** The first metric with a value, so equipment without distances shows its time or uses. */
export function leadingMetric(totals?: WorkshopTotals): WorkshopMetric | undefined {
  const metrics = (['distance_m', 'moving_time_s', 'activity_count'] as const).filter(metric => totals?.[metric])
  return metrics.find(metric => (totals?.[metric]?.value ?? 0) > 0) ?? metrics[0]
}

export const historyFilters = ['all', 'mounts', 'wear', 'costs', 'other'] as const
export type HistoryFilter = (typeof historyFilters)[number]

export function matchesFilter(operation: WorkshopOperation, filter: HistoryFilter) {
  if (filter === 'all') return true
  const effective = operationForEdit(operation)
  const mounts = operation.kind === 'move' || operation.kind === 'status' || operation.kind === 'rotation'
  const wear = operation.kind === 'work' || !!effective.data?.actions?.length || !!servicePayload(effective)
  const costs = operation.kind === 'cost'
  if (filter === 'mounts') return mounts
  if (filter === 'wear') return wear
  if (filter === 'costs') return costs
  return !mounts && !wear && !costs
}

/** The oldest instant the loaded pages cover completely; entries of other lists before it have no place yet. */
export function loadedSince(operations: readonly WorkshopOperation[], pinned?: string) {
  return operations
    .filter(operation => operation.id !== pinned)
    .reduce<string | undefined>(
      (first, operation) => (!first || compareChangeInstants(operation.at, first) < 0 ? operation.at : first),
      undefined,
    )
}
