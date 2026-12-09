// Schedules a rule action "start task" can point at: the user's own, not
// interactive and not following an event. Shared by the rule editor and the
// rule cards.
import { useMemo } from 'react'
import { useQuery } from '@tanstack/react-query'
import { fetchUserTaskSchedules, USER_TASK_SCHEDULES_QUERY_KEY, type UserTaskSchedule } from '@/api/tasks'
import { useCurrentUserId } from '@/providers/UserProvider'
import { browserTimeZone } from '@/lib/taskSchedule'
import { describeTiming, getTaskLabel } from '@/lib/taskLabels'

/** Whether a rule can start the schedule: the server refuses direct starts and event schedules. */
export function isRuleTargetSchedule(schedule: Pick<UserTaskSchedule, 'timing' | 'interactive'>): boolean {
  return !schedule.interactive && schedule.timing.kind !== 'event'
}

/** Name of a schedule: its own label, else the label of its task. */
export function scheduleName(schedule: Pick<UserTaskSchedule, 'label' | 'task_key'>): string {
  return schedule.label || getTaskLabel(schedule.task_key)
}

/** Name of a schedule with a summary of its timing, e.g. "Recompute · weekly Mon 03:00 UTC". */
export function scheduleSummary(schedule: Pick<UserTaskSchedule, 'label' | 'task_key' | 'timing'>): string {
  return `${scheduleName(schedule)} · ${describeTiming(schedule.timing, browserTimeZone())}`
}

export interface RuleTargetSchedules {
  /** The schedules a rule can start; empty until loaded. */
  schedules: UserTaskSchedule[]
  /** Whether the list was read; a reference is only called missing once it was. */
  loaded: boolean
}

export function useRuleTargetSchedules(): RuleTargetSchedules {
  const userId = useCurrentUserId()
  const query = useQuery({
    queryKey: [...USER_TASK_SCHEDULES_QUERY_KEY, userId],
    queryFn: fetchUserTaskSchedules,
  })
  const schedules = useMemo(() => (query.data ?? []).filter(isRuleTargetSchedule), [query.data])
  return { schedules, loaded: query.isSuccess }
}
