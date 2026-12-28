import type { WorkshopIssue, WorkshopOperation } from '@/api/workshop'
import type { ChangeTimeActivity, OriginalChangeTime } from './changeTimeValue'
import { editDataOf } from './operationEdit'

export interface AnchorDrift {
  operationId: string
  activityId: string
  boundary: 'start' | 'end'
  at: string
  current?: string
}

/** The entries whose activity has been moved since they were recorded at its start or end. */
export function anchorDrifts(...sources: readonly (readonly WorkshopIssue[] | undefined)[]): AnchorDrift[] {
  const drifts = sources
    .flatMap(issues => issues ?? [])
    .flatMap<AnchorDrift>(issue => {
      if (issue.code !== 'activity_time_changed') return []
      const { operationId, activityId, boundary, at, current } = issue.parameters ?? {}
      if (
        typeof operationId !== 'string' ||
        typeof activityId !== 'string' ||
        (boundary !== 'start' && boundary !== 'end') ||
        typeof at !== 'string'
      )
        return []
      return [
        {
          operationId,
          activityId,
          boundary,
          at,
          current: typeof current === 'string' && Number.isFinite(Date.parse(current)) ? current : undefined,
        },
      ]
    })
  return [...new Map(drifts.map(drift => [drift.operationId, drift])).values()]
}

/** Includes the current boundary even when the activity is outside the visible history. */
export function activitiesWithDrift(
  activities: readonly ChangeTimeActivity[] | undefined,
  drift: AnchorDrift | undefined,
  title: string,
) {
  if (!drift?.current) return activities
  const known = activities?.find(item => item.id === drift.activityId)
  const current = {
    id: drift.activityId,
    title: known?.title || title,
    startedAt: drift.boundary === 'start' ? drift.current : (known?.startedAt ?? ''),
    endedAt: drift.boundary === 'end' ? drift.current : known?.endedAt,
  }
  return [...(activities?.filter(item => item.id !== current.id) ?? []), current]
}

/** The time an entry was recorded with, from the operation that holds it. */
export function recordedTime(
  entry: { at: string; operationId?: string },
  operations?: readonly WorkshopOperation[] | null,
  drifts?: readonly AnchorDrift[],
): OriginalChangeTime {
  const { at, operationId } = entry
  const operation = operations?.find(operation => operation.id === operationId)
  return {
    at,
    anchor: operation && editDataOf(operation)?.anchor,
    drifted: drifts?.some(drift => drift.operationId === operationId),
  }
}
