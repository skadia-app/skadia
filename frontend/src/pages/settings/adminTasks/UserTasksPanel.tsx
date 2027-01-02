import { useMemo, useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import {
  fetchTaskSchedules,
  updateTaskSchedule,
  type TaskDefinition,
  type TaskRun,
  type UserTaskSchedule,
} from '@/api/tasks'
import ConfirmModal from '@/components/ConfirmModal'
import { SettingsSection } from '@/components/ui/SettingsSection'
import { describeTiming, getTaskApiErrorText, getTaskLabel } from '@/lib/taskLabels'
import { useToast } from '@/lib/toast'
import { ScheduleRunCells } from './ScheduleRunCells'
import { ScheduleTableHead } from './ScheduleTableHead'
import { buttonClass, tdClass, DisabledByConfigNote, ownerLabel, OwnerName, TableFrame } from './TaskDisplay'
import { TaskRunHistory } from './TaskRunHistory'
import { useTaskRunHistory, type RunCancelProps } from './useTaskRunHistory'

const USER_SCHEDULES_KEY = ['admin-user-task-schedules'] as const

/**
 * Whether the users' list shows the schedule: as in a user's own list, direct
 * starts and one-off schedules that already ran are left out; their runs are
 * in the history below.
 */
export function isListedUserSchedule(schedule: UserTaskSchedule): boolean {
  if (schedule.interactive) return false
  return !(
    schedule.timing.kind === 'once' &&
    !schedule.enabled &&
    schedule.last_run_at !== null &&
    !schedule.running_job_id
  )
}

interface UserScheduleRowProps {
  schedule: UserTaskSchedule
  task: TaskDefinition | undefined
  lastRun: TaskRun | undefined
  fallbackZone: string
  onDisable: (schedule: UserTaskSchedule) => void
}

function UserScheduleRow({ schedule, task, lastRun, fallbackZone, onDisable }: UserScheduleRowProps) {
  const { t } = useTranslation()
  const name = getTaskLabel(schedule.task_key)

  return (
    <tr className="border-t border-neutral-100 dark:border-neutral-800">
      <th scope="row" className={`${tdClass} text-left font-medium`}>
        <div>{name}</div>
        {schedule.label && (
          <div className="text-xs font-normal text-neutral-500 dark:text-neutral-400">{schedule.label}</div>
        )}
        {task && !task.enabled && <DisabledByConfigNote task={task} />}
      </th>
      <td className={tdClass}>
        <OwnerName owner={schedule.owner} />
      </td>
      <td className={tdClass}>{describeTiming(schedule.timing, fallbackZone)}</td>
      <ScheduleRunCells schedule={schedule} lastRun={lastRun} />
      <td className={tdClass}>
        {(schedule.enabled || schedule.run_now_pending) && (
          <button
            type="button"
            className={buttonClass}
            onClick={() => onDisable(schedule)}
            aria-label={t('tasks.userTasks.disableFor', {
              name,
              owner: ownerLabel(schedule.owner, t('tasks.empty')),
            })}
          >
            {t('tasks.userTasks.disable')}
          </button>
        )}
      </td>
    </tr>
  )
}

interface UserTasksPanelProps extends RunCancelProps {
  tasksByKey: ReadonlyMap<string, TaskDefinition>
  fallbackZone: string
}

/**
 * Schedules all users made for their own data, with their owner, and the
 * runs of users' tasks. Admins can only switch such a schedule off; switching
 * it on again, editing and deleting stay with its owner.
 */
export function UserTasksPanel({ tasksByKey, fallbackZone, ...cancel }: UserTasksPanelProps) {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const queryClient = useQueryClient()
  const [confirming, setConfirming] = useState<UserTaskSchedule | null>(null)
  const [disabling, setDisabling] = useState(false)

  const schedulesQuery = useQuery({
    queryKey: USER_SCHEDULES_KEY,
    queryFn: () => fetchTaskSchedules('user'),
    refetchInterval: 15_000,
  })
  const history = useTaskRunHistory({ scope: 'user', refetchInterval: 15_000 })
  const { runsById } = history
  const schedules = useMemo(() => {
    const listed: UserTaskSchedule[] = (schedulesQuery.data ?? []).filter(isListedUserSchedule)
    const empty = t('tasks.empty')
    return listed.sort(
      (a, b) =>
        ownerLabel(a.owner, empty).localeCompare(ownerLabel(b.owner, empty)) ||
        getTaskLabel(a.task_key).localeCompare(getTaskLabel(b.task_key)),
    )
  }, [schedulesQuery.data, t])

  async function disable(schedule: UserTaskSchedule) {
    const owner = ownerLabel(schedule.owner, t('tasks.empty'))
    setDisabling(true)
    try {
      await updateTaskSchedule(schedule.id, { enabled: false })
      queryClient.setQueryData<UserTaskSchedule[]>(USER_SCHEDULES_KEY, prev =>
        prev?.map(s =>
          s.id === schedule.id ? { ...s, enabled: false, run_now_pending: false, rerun_requested: false } : s,
        ),
      )
      addToast({ type: 'success', title: t('tasks.userTasks.disabled', { owner }) })
      setConfirming(null)
    } catch (err) {
      addToast({
        type: 'error',
        title: t('tasks.userTasks.disableFailed'),
        message: getTaskApiErrorText(err),
        duration: 0,
      })
    } finally {
      setDisabling(false)
      void queryClient.invalidateQueries({ queryKey: USER_SCHEDULES_KEY })
    }
  }

  const confirmingName = confirming ? getTaskLabel(confirming.task_key) : ''
  const confirmingOwner = confirming ? ownerLabel(confirming.owner, t('tasks.empty')) : ''

  return (
    <div className="space-y-6">
      <SettingsSection title={t('tasks.scheduled.title')} description={t('tasks.userTasks.description')}>
        {schedulesQuery.isError && <p className="text-sm text-red-600 dark:text-red-400">{t('tasks.loadError')}</p>}
        {schedulesQuery.isSuccess && schedules.length === 0 && (
          <p className="text-sm text-neutral-500 dark:text-neutral-400">{t('tasks.userTasks.empty')}</p>
        )}
        {schedules.length > 0 && (
          <TableFrame>
            <ScheduleTableHead showOwner />
            <tbody>
              {schedules.map(schedule => (
                <UserScheduleRow
                  key={schedule.id}
                  schedule={schedule}
                  task={tasksByKey.get(schedule.task_key)}
                  lastRun={schedule.last_job_id ? runsById.get(schedule.last_job_id) : undefined}
                  fallbackZone={fallbackZone}
                  onDisable={setConfirming}
                />
              ))}
            </tbody>
          </TableFrame>
        )}
      </SettingsSection>

      <TaskRunHistory history={history} schedules={schedules} showOwner cancel={cancel} />

      {confirming && (
        <ConfirmModal
          title={t('tasks.userTasks.disableTitle')}
          message={[
            t('tasks.userTasks.disableMessage', { name: confirmingName, owner: confirmingOwner }),
            t('tasks.userTasks.disableHint', { owner: confirmingOwner }),
          ]}
          confirmLabel={t('tasks.userTasks.disable')}
          confirmClass="bg-accent-DEFAULT hover:bg-accent-600"
          isPending={disabling}
          onConfirm={() => void disable(confirming)}
          onClose={() => setConfirming(null)}
        />
      )}
    </div>
  )
}
