import type { WorkshopTarget, ServiceEvent, ServicePayload, ServiceTask } from '@/api/workshop'
import type { ResolvedChangeTime } from '../changeTimeValue'
import { parseLegacyId } from '../legacyReference'
import type { CareChange } from './types'

export const eventRef = 'serviceEvent'
export const seriesRef = 'measurementSeries'

export type TaskMode = 'recurring' | 'oneOff' | 'fixedDate'

/** Retaining a start supplied by the first service must leave it dependent on that entry. */
export function taskStartOrigin(origin: ServiceTask | 'stated' | 'default', mode: TaskMode = 'recurring') {
  const kept = typeof origin === 'object' ? origin : undefined
  const open = kept && (kept.unknownStart || (!kept.startStated && parseLegacyId(kept.id)))
  return {
    unknownStart: mode !== 'fixedDate' && open ? true : undefined,
    startStated: mode === 'recurring' && !open ? (origin === 'stated' ? true : kept?.startStated) : undefined,
  }
}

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
