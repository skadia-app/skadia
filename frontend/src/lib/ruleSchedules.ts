// Schedules a rule action "start task" can point at: the user's own, with a
// manual, interval or calendar timing, not interactive and not retired.
// Shared by the rule editor and the rule cards.
import { useMemo } from 'react'
import { useQuery } from '@tanstack/react-query'
import { fetchUserTaskSchedules, USER_TASK_SCHEDULES_QUERY_KEY, type UserTaskSchedule } from '@/api/tasks'
import { useCurrentUserId } from '@/providers/UserProvider'
import { browserTimeZone } from '@/lib/taskSchedule'
import { describeTiming, getTaskLabel } from '@/lib/taskLabels'

const RULE_TARGET_KINDS: readonly string[] = ['manual', 'interval', 'calendar']

/**
 * Whether a rule can start the schedule. The server refuses direct starts,
 * retired schedules and the timings `once` and `event`: a one-off schedule
 * would be used up by the rule, and an event schedule starts by its event.
 */
export function isRuleTargetSchedule(schedule: Pick<UserTaskSchedule, 'timing' | 'interactive' | 'retired'>): boolean {
  return !schedule.interactive && !schedule.retired && RULE_TARGET_KINDS.includes(schedule.timing.kind)
}

/** Whether two ids name the same record; the server accepts canonical UUIDs in either case. */
export function sameId(a: string, b: string): boolean {
  return a.toLowerCase() === b.toLowerCase()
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
  /** The user's other schedules, which a rule cannot start; empty until loaded. */
  unusable: UserTaskSchedule[]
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
  const unusable = useMemo(() => (query.data ?? []).filter(s => !isRuleTargetSchedule(s)), [query.data])
  return { schedules, unusable, loaded: query.isSuccess }
}
