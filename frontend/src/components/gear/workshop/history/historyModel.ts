import type {
  WorkshopEvidence,
  WorkshopInterval,
  WorkshopOperation,
  WorkshopTarget,
  CostPosting,
  WorkshopCostView,
  ServiceEvent,
  ServicePayload,
} from '@/api/workshop'
import { compareChangeInstants, type ResolvedChangeTime } from '../changeTimeValue'
import type { CostPayload } from '../costs/types'
import { postingDecision } from '../costs/ledgerCommands'
import { cancelCare, eventLegacy } from '../maintenance/commands'
import type { RemovedCare } from '../maintenance/careDependents'
import type { HistoryChange, RemovableCare } from './types'
import { targetKey } from '../rows'

const generic = new Set(['move', 'work', 'status', 'opening', 'share'])

export function chronological(a: WorkshopOperation, b: WorkshopOperation) {
  return compareChangeInstants(a.at, b.at) || a.order - b.order || a.sequence - b.sequence
}

export function sameInterval(first: WorkshopInterval, second?: WorkshopInterval) {
  return (
    first.partId === second?.partId &&
    first.gearId === second.gearId &&
    first.position === second.position &&
    compareChangeInstants(first.start, second.start) === 0
  )
}

export function servicePayload(operation: WorkshopOperation) {
  return operation.data?.service as ServicePayload | undefined
}

/** What a service operation records. Planning a task or setting up a series is no maintenance done. */
export function serviceKind(operation: WorkshopOperation) {
  const service = operation.kind === 'service' ? servicePayload(operation) : undefined
  if (!service) return undefined
  if (service.task) return 'task'
  if (service.series) return 'series'
  if (service.point) return 'point'
  return service.event ? 'event' : 'removed'
}

/** The tasks and measurement series among cancelled operations. */
export function removedCare(
  operations: readonly WorkshopOperation[],
  known?: Pick<RemovableCare, 'tasks' | 'series'>,
): RemovedCare {
  const definitions = operations.map(operation => ({ operation, service: servicePayload(operation) }))
  return {
    tasks: definitions.flatMap(({ operation, service }) =>
      service?.task
        ? (known?.tasks.find(task => task.operationId === operation.id) ?? {
            id: operation.id,
            name: service.task.name,
          })
        : [],
    ),
    series: definitions.flatMap(({ operation, service }) =>
      service?.series
        ? (known?.series.find(series => series.operationId === operation.id) ?? { ...service.series, id: operation.id })
        : [],
    ),
  }
}

export function costPayload(operation: WorkshopOperation) {
  return operation.data?.cost as CostPayload | undefined
}

export function historyEditability(operation: WorkshopOperation) {
  if (operation.final || operation.version !== 1 || !operation.data) return 'recorded'
  if (
    generic.has(operation.kind) ||
    (operation.kind === 'service' && (servicePayload(operation)?.event || servicePayload(operation)?.point)) ||
    (operation.kind === 'cost' && costPayload(operation)?.posting)
  )
    return 'editable'
  return 'specialized'
}

export function correctHistory(
  operation: WorkshopOperation,
  time: Extract<ResolvedChangeTime, { ok: true }>,
  data: WorkshopOperation['data'] = operation.data,
): HistoryChange {
  const { at, anchor, beforeId } = time
  const payload = { ...data, anchor }
  if (payload.moves?.length) {
    // The server reconstructs projected positions for authored moves.
    payload.moves = payload.moves.map(({ positions: _positions, ...move }) => move)
  }
  return {
    kind: operation.kind,
    at,
    beforeId,
    target: operation.target,
    data: payload,
    supersedes: operation.id,
  }
}

export function cancelHistory(
  operation: WorkshopOperation,
  at: string,
  events?: readonly ServiceEvent[] | null,
): HistoryChange | undefined {
  if (historyEditability(operation) === 'recorded') return undefined
  const service = servicePayload(operation)
  const event = events?.find(event => event.operationId === operation.id)
  return cancelCare(operation.target, at, operation.id, event ? eventLegacy(event) : service?.legacy)
}

export function operationTargets(operation: WorkshopOperation) {
  const entries = new Map<string, WorkshopTarget>([[targetKey(operation.target), operation.target]])
  const add = (kind: 'part' | 'gear', id?: string) => {
    if (id) entries.set(`${kind}:${id}`, { kind, id })
  }
  for (const move of operation.data?.moves ?? []) {
    add('part', move.partId)
    add('part', move.parentId)
    add('gear', move.gearId)
  }
  for (const action of operation.data?.actions ?? []) {
    add('part', action.partId)
    add('part', action.parentId)
    add('part', action.replacementPartId)
    add('gear', action.purchaseGearId)
  }
  const posting = costPayload(operation)?.posting
  add('gear', posting?.payerGearId)
  return [...entries.values()]
}

export function relatedHistory(
  operation: WorkshopOperation,
  operations: readonly WorkshopOperation[],
  costs?: WorkshopCostView | null,
) {
  const targets = new Set(
    operationTargets(operation)
      .filter(target => target.kind === 'part')
      .map(targetKey),
  )
  targets.add(targetKey(operation.target))
  const postingIds = explicitPostingIds(operation)
  const postingsByOperation = new Map(
    Object.entries(costs?.operations ?? {}).map(([posting, operation]) => [operation, posting]),
  )
  return operations
    .flatMap(candidate => {
      if (candidate.id === operation.id) return []
      const sameBatch = candidate.requestId === operation.requestId
      const linkedPosting = postingIds.has(postingsByOperation.get(candidate.id) ?? '')
      const linkedTask =
        candidate.data?.actions?.some(action => action.taskIds?.includes(operation.id)) ||
        servicePayload(candidate)?.event?.taskIds?.includes(operation.id)
      const linkedSeries = servicePayload(candidate)?.point?.seriesId === operation.id
      const isLater = chronological(operation, candidate) < 0
      const laterRelated = isLater && operationTargets(candidate).some(target => targets.has(targetKey(target)))
      if (!sameBatch && !laterRelated && !linkedPosting && !linkedTask && !linkedSeries) return []
      const relationship = linkedPosting || linkedTask || linkedSeries ? 'reference' : sameBatch ? 'batch' : 'later'
      return [{ operation: candidate, relationship }]
    })
    .sort((a, b) => chronological(a.operation, b.operation))
}

export function replacementFollower(operation: WorkshopOperation, candidate: WorkshopOperation) {
  if (chronological(operation, candidate) >= 0) return false
  const actions = operation.data?.actions ?? []
  const replacements = new Set(
    actions.flatMap(action =>
      action.replacementPartId ? [action.replacementPartId] : action.kind === 'initialFill' ? [action.partId] : [],
    ),
  )
  const moves = operation.data?.moves ?? []
  if (moves.some(move => !move.gearId && !move.parentId)) {
    for (const move of moves) {
      if (move.gearId || move.parentId) replacements.add(move.partId)
    }
  }
  if (!replacements.size) return false
  const service = servicePayload(candidate)
  if ((service?.event || service?.point) && candidate.target.kind === 'part' && replacements.has(candidate.target.id))
    return true
  return candidate.data?.actions?.some(action => replacements.has(action.partId)) ?? false
}

/** Parts the operation mounted: undoing the mounting leaves the parts themselves in the inventory. */
export function mountedParts(operations: readonly WorkshopOperation[]) {
  return [
    ...new Set(
      operations.flatMap(operation =>
        (operation.data?.moves ?? []).flatMap(move => (move.gearId || move.parentId ? [move.partId] : [])),
      ),
    ),
  ]
}

function explicitPostingIds(operation: WorkshopOperation) {
  // A funding reference names an earlier purchase. Work reversals do not
  // automatically undo that shared purchase.
  return new Set(operation.data?.actions?.flatMap(action => action.postingIds ?? []))
}

export function relatedPostings(
  operation: WorkshopOperation,
  costs: WorkshopCostView,
  events?: readonly ServiceEvent[] | null,
  operations?: readonly WorkshopOperation[],
) {
  const ids = explicitPostingIds(operation)
  const sameRequest = new Set(
    operations?.flatMap(item =>
      item.requestId === operation.requestId && item.id !== operation.id && costPayload(item)?.posting ? [item.id] : [],
    ),
  )
  for (const [postingId, operationId] of Object.entries(costs.operations ?? {})) {
    if (sameRequest.has(operationId)) ids.add(postingId)
  }
  const serviceIds = operationServices(operation, events)
  return (costs.postings ?? []).filter(
    posting => ids.has(posting.id) || (!!posting.serviceId && serviceIds.has(posting.serviceId)),
  )
}

export function operationServices(operation: WorkshopOperation, events?: readonly ServiceEvent[] | null) {
  const serviceIds = new Set(events?.filter(event => event.operationId === operation.id).map(event => event.id))
  if (servicePayload(operation)?.event) {
    const source = servicePayload(operation)?.legacy
    serviceIds.add(source?.id ?? operation.id)
  }
  for (const action of operation.data?.actions ?? []) {
    if (action.taskIds?.length) serviceIds.add(`${operation.id}:${action.partId}`)
  }
  return serviceIds
}

export function cancellationCost(
  posting: CostPosting,
  choice: 'keep' | 'reverse',
  at: string,
  removedService: boolean,
): HistoryChange[] {
  return choice === 'reverse' || removedService ? [postingDecision(posting, choice, at)] : []
}

export function intervalEvidence(evidence: readonly WorkshopEvidence[], interval: WorkshopInterval, whole: boolean) {
  const start = whole ? interval.start : (interval.visible?.start ?? interval.start)
  const end = whole ? interval.end : (interval.visible?.end ?? interval.end)
  return evidence.filter(
    item =>
      item.target.kind === 'part' &&
      item.target.id === interval.partId &&
      item.gearId === interval.gearId &&
      compareChangeInstants(item.startedAt, start) >= 0 &&
      (!end || compareChangeInstants(item.startedAt, end) < 0),
  )
}
