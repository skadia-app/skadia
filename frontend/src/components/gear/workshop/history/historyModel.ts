import type { WorkshopOperation, ServiceEvent, ServicePayload } from '@/api/workshop'
import { compareChangeInstants, type ResolvedChangeTime } from '../changeTimeValue'
import type { CostPayload } from '../costs/types'
import { cancelCare, eventLegacy } from '../maintenance/commands'
import type { HistoryChange } from './types'

const generic = new Set(['move', 'work', 'status', 'opening', 'share'])

export function chronological(a: WorkshopOperation, b: WorkshopOperation) {
  return compareChangeInstants(a.at, b.at) || a.order - b.order || a.sequence - b.sequence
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
