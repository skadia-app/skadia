import type { WorkshopIssue, WorkshopOperation } from '@/api/workshop'
import type { OriginalChangeTime } from './changeTimeValue'

export interface AnchorDrift {
  operationId: string
  activityId: string
  boundary: 'start' | 'end'
  at: string
  current?: string
}

/** The entries whose activity has been moved since they were recorded at its start or end. */
export function anchorDrifts(issues: readonly WorkshopIssue[]): AnchorDrift[] {
  return issues.flatMap(issue => {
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
}

/** The time an entry was recorded with, from the operation that holds it. */
export function recordedTime(
  entry: { at: string; operationId?: string },
  operations?: readonly WorkshopOperation[] | null,
  drifts?: readonly AnchorDrift[],
): OriginalChangeTime {
  const { at, operationId } = entry
  return {
    at,
    anchor: operations?.find(operation => operation.id === operationId)?.data?.anchor,
    drifted: drifts?.some(drift => drift.operationId === operationId),
  }
}
