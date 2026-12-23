import type { WorkshopTarget, ServiceEvent, ServicePayload } from '@/api/workshop'
import type { ResolvedChangeTime } from '../changeTimeValue'
import type { CareChange } from './types'

export const eventRef = 'serviceEvent'
export const seriesRef = 'measurementSeries'

export function careService(
  target: WorkshopTarget,
  time: Extract<ResolvedChangeTime, { ok: true }>,
  service: ServicePayload,
  identity?: { supersedes?: string; ref?: string },
): CareChange {
  const { at, anchor, beforeId } = time
  return { kind: 'service', target, at, beforeId, data: { service, anchor }, ...identity }
}

export function eventLegacy(event: ServiceEvent): ServicePayload['legacy'] {
  return event.legacy ? { kind: 'gear_service_events', id: event.id } : undefined
}

export function cancelCare(
  target: WorkshopTarget,
  at: string,
  operationId: string | undefined,
  legacy?: ServicePayload['legacy'],
): CareChange | undefined {
  // Replacing an imported correction by a cancellation would resurrect the
  // imported record. Retain the source reference as a service tombstone.
  if (legacy) return careService(target, { ok: true, at }, { legacy }, { supersedes: operationId })
  if (!operationId) return undefined
  return { kind: 'cancel', at, target, supersedes: operationId, data: {} }
}

export function deletableEvent(event: ServiceEvent) {
  // Assembly work attaches a generated service record to the entire work operation.
  return event.legacy || (!!event.operationId && event.id !== '' && !event.id.includes(':'))
}
