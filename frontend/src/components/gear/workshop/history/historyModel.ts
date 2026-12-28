import type {
  WorkshopEvidence,
  WorkshopInterval,
  WorkshopOperation,
  WorkshopTarget,
  WorkshopCostView,
  ServiceEvent,
  ServicePayload,
} from '@/api/workshop'
import { compareChangeInstants, type ResolvedChangeTime } from '../changeTimeValue'
import type { CostPayload } from '../costs/types'
import { cancelCare, deletableEvent, eventLegacy } from '../maintenance/commands'
import type { RemovedCare } from '../maintenance/careDependents'
import type { HistoryChange, RemovableCare } from './types'
import { targetKey } from '../rows'
import { editDataOf, editTargetOf, operationForEdit } from '../operationEdit'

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
  if (operation.final || operation.evidenceOnly || operation.version !== 1 || !editDataOf(operation)) return 'recorded'
  const effective = operationForEdit(operation)
  if (
    generic.has(operation.kind) ||
    (operation.kind === 'service' && (servicePayload(effective)?.event || servicePayload(effective)?.point)) ||
    (operation.kind === 'cost' && costPayload(effective)?.posting)
  )
    return 'editable'
  return 'specialized'
}

export function correctHistory(
  operation: WorkshopOperation,
  time: Extract<ResolvedChangeTime, { ok: true }>,
  data: WorkshopOperation['data'] = editDataOf(operation),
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
    target: editTargetOf(operation),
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
  const service = servicePayload(operationForEdit(operation))
  const event = events?.find(event => event.operationId === operation.id)
  return cancelCare(editTargetOf(operation), at, operation.id, service?.legacy ?? (event && eventLegacy(event)))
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
  const canOwnWorkCosts = operation.kind !== 'cost' && !servicePayload(operation)?.event
  const sameRequest = new Set(
    operations?.flatMap(item =>
      item.requestId === operation.requestId && item.id !== operation.id && costPayload(item)?.posting ? [item.id] : [],
    ),
  )
  const serviceIds = operationServices(operation, events)
  return (costs.postings ?? []).filter(
    posting =>
      ids.has(posting.id) ||
      posting.sourceIds?.some(id => ids.has(id)) ||
      (posting.serviceId
        ? serviceIds.has(posting.serviceId)
        : canOwnWorkCosts && sameRequest.has(costs.operations?.[posting.id] ?? '')),
  )
}

/** Effective service identities, with the assembly entries that can only be removed with the work. */
export function operationServices(operation: WorkshopOperation, events?: readonly ServiceEvent[] | null) {
  const service = servicePayload(operation)
  const serviceIds = new Map<string, boolean>()
  if (service?.event) serviceIds.set(service.legacy?.id ?? operation.id, false)
  for (const event of events ?? []) {
    if (event.operationId === operation.id && deletableEvent(event)) serviceIds.set(event.id, false)
  }
  for (const id of assemblyServices(operation, events).values()) serviceIds.set(id, true)
  return serviceIds
}

function assemblyServices(operation: WorkshopOperation, events?: readonly ServiceEvent[] | null) {
  const services = new Map<string, string>(
    (operation.data?.actions ?? []).flatMap(action =>
      action.taskIds?.length ? [[action.partId, `${operation.id}:${action.partId}`] as const] : [],
    ),
  )
  for (const event of events ?? []) {
    if (event.operationId === operation.id && !deletableEvent(event)) {
      services.set(event.target.id, event.id)
    }
  }
  return services
}

export function assemblyServiceRemains(partId: string, corrected: WorkshopOperation['data']) {
  return corrected?.actions?.some(action => action.partId === partId && !!action.taskIds?.length) ?? false
}

/** A corrected assembly step still records maintenance for each part with completed tasks. */
export function removedAssemblyServices(
  operation: WorkshopOperation,
  corrected: WorkshopOperation['data'],
  events?: readonly ServiceEvent[] | null,
) {
  return [...assemblyServices(operation, events)].flatMap(([partId, id]) =>
    assemblyServiceRemains(partId, corrected) ? [] : [id],
  )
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
