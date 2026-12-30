import { useMemo, useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import {
  TASK_SCHEDULES_KEY,
  fetchTaskSchedules,
  fetchTasks,
  runTaskScheduleNow,
  type MaintenanceWindow,
  type TaskSchedule,
} from '@/api/tasks'
import { getTaskApiErrorText, getTaskLabel, scheduleDisplayStatus } from '@/lib/taskLabels'
import { scheduleStartInstant, startsOutsideWindow, windowAppliesToTask, type RunNowSnapshot } from '@/lib/taskSchedule'
import { useToast } from '@/lib/toast'
import { RUNS_KEY, useTaskRunHistory } from './useTaskRunHistory'
import { useTaskSettings } from './TaskSettingsSection'

/** Keep system controls across tab switches, but poll its lists only while visible. */
export function useSystemTasks(active: boolean) {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const queryClient = useQueryClient()
  const systemPoll = active ? 15_000 : false
  const tasksQuery = useQuery({ queryKey: ['admin-tasks'], queryFn: fetchTasks })
  const schedulesQuery = useQuery({
    queryKey: TASK_SCHEDULES_KEY,
    queryFn: () => fetchTaskSchedules('system'),
    refetchInterval: systemPoll,
  })
  const settingsQuery = useTaskSettings()
  const [includeHidden, setIncludeHidden] = useState(false)
  const history = useTaskRunHistory({ scope: 'system', includeHidden, refetchInterval: systemPoll })

  const [maintenanceOpen, setMaintenanceOpen] = useState<boolean | null>(null)
  const [editing, setEditing] = useState<TaskSchedule | null>(null)
  const [runNowStates, setRunNowStates] = useState<Record<string, RunNowSnapshot>>({})
  const [runNowPending, setRunNowPending] = useState<string | null>(null)
  const tasksByKey = useMemo(() => new Map((tasksQuery.data ?? []).map(task => [task.key, task])), [tasksQuery.data])
  const settings = settingsQuery.data ?? null
  const windowZone = settings?.['tasks.timezone'] ?? 'UTC'
  const maintenanceWindow = settings?.['tasks.maintenance_window'] ?? null

  const schedules = useMemo(
    () =>
      (schedulesQuery.data ?? [])
        .filter(s => !s.retired)
        .sort((a, b) => getTaskLabel(a.task_key).localeCompare(getTaskLabel(b.task_key))),
    [schedulesQuery.data],
  )
  // A schedule whose task the loaded catalogue does not know (not registered
  // on this server) belongs to the maintenance group, as does every hidden task.
  const catalogLoaded = tasksQuery.isSuccess
  const isUnavailable = (s: TaskSchedule) => catalogLoaded && !tasksByKey.has(s.task_key)
  const inMaintenance = (s: TaskSchedule) => Boolean(tasksByKey.get(s.task_key)?.hidden) || isUnavailable(s)
  const visibleSchedules = schedules.filter(s => !inMaintenance(s))
  const hiddenSchedules = schedules.filter(inMaintenance)
  // Instance tasks run on every instance without a schedule row.
  const instanceTasks = useMemo(
    () =>
      (tasksQuery.data ?? [])
        .filter(task => task.locality === 'instance' && (task.instance_every_s ?? 0) > 0)
        .sort((a, b) => getTaskLabel(a.key).localeCompare(getTaskLabel(b.key))),
    [tasksQuery.data],
  )
  const maintenanceCount = hiddenSchedules.length + instanceTasks.length
  const hiddenFailed = hiddenSchedules.filter(s => scheduleDisplayStatus(s) === 'failed')
  const showMaintenance = maintenanceOpen ?? hiddenFailed.length > 0

  function windowNoteFor(schedule: TaskSchedule, win: MaintenanceWindow | null, zone: string): string | null {
    if (!win?.enabled || !schedule.enabled) return null
    if (!windowAppliesToTask(tasksByKey.get(schedule.task_key), tasksByKey)) return null
    const start = scheduleStartInstant(schedule, zone)
    if (!start || !startsOutsideWindow(start, win, zone)) return null
    return t('tasks.window.note', { time: win.start, zone })
  }

  function affectedFor(win: MaintenanceWindow, zone: string): TaskSchedule[] {
    return schedules.filter(s => windowNoteFor(s, win, zone) !== null)
  }

  async function handleRunNow(schedule: TaskSchedule) {
    setRunNowPending(schedule.id)
    try {
      const res = await runTaskScheduleNow(schedule.id)
      const status = res?.status ?? 'requested'
      setRunNowStates(prev => ({
        ...prev,
        [schedule.id]: { status, runningJobId: schedule.running_job_id, lastRunAt: schedule.last_run_at },
      }))
      addToast({
        type: 'info',
        title: status === 'queued_after_current' ? t('tasks.runNow.queued') : t('tasks.runNow.requested'),
      })
      void queryClient.invalidateQueries({ queryKey: TASK_SCHEDULES_KEY })
      void queryClient.invalidateQueries({ queryKey: RUNS_KEY })
    } catch (err) {
      addToast({
        type: 'error',
        title: t('tasks.runNow.failed'),
        message: getTaskApiErrorText(err),
        duration: 0,
      })
    } finally {
      setRunNowPending(null)
    }
  }

  function saveSchedule(saved: TaskSchedule) {
    queryClient.setQueryData<TaskSchedule[]>(TASK_SCHEDULES_KEY, prev =>
      prev ? prev.map(s => (s.id === saved.id ? saved : s)) : prev,
    )
    void queryClient.invalidateQueries({ queryKey: TASK_SCHEDULES_KEY })
    setEditing(null)
  }
  return {
    tasksByKey,
    schedulesQuery,
    settingsQuery,
    schedules,
    visibleSchedules,
    hiddenSchedules,
    instanceTasks,
    maintenanceCount,
    hiddenFailed,
    showMaintenance,
    setMaintenanceOpen,
    editing,
    setEditing,
    runNowStates,
    runNowPending,
    handleRunNow,
    saveSchedule,
    isUnavailable,
    windowNoteFor,
    affectedFor,
    windowZone,
    maintenanceWindow,
    history,
    includeHidden,
    setIncludeHidden,
    loadFailed: tasksQuery.isError || schedulesQuery.isError,
  }
}
