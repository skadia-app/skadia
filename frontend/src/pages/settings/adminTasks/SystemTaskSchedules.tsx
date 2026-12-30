import { useId } from 'react'
import { useTranslation } from 'react-i18next'
import { Check, ChevronDown, ChevronRight, X } from 'lucide-react'
import type { RunNowResponse, TaskDefinition, TaskRun, TaskSchedule } from '@/api/tasks'
import { SettingsSection } from '@/components/ui/SettingsSection'
import { describeTiming, getTaskDescription, getTaskLabel } from '@/lib/taskLabels'
import { pendingRunNowStatus, windowAppliesToTask } from '@/lib/taskSchedule'
import TaskScheduleEditor from '../TaskScheduleEditor'
import { ScheduleRunCells } from './ScheduleRunCells'
import { ScheduleTableHead } from './ScheduleTableHead'
import { buttonClass, tdClass, DisabledByConfigNote, TableFrame } from './TaskDisplay'
import type { useSystemTasks } from './useSystemTasks'

interface ScheduleRowProps {
  schedule: TaskSchedule
  task: TaskDefinition | undefined
  /** The catalogue is loaded and does not know the task (unregistered on this server). */
  unavailable: boolean
  lastRun: TaskRun | undefined
  windowNote: string | null
  fallbackZone: string
  runNowState: RunNowResponse['status'] | undefined
  runNowPending: boolean
  onRunNow: (schedule: TaskSchedule) => void
  onEdit: (schedule: TaskSchedule) => void
}

function ScheduleRow({
  schedule,
  task,
  unavailable,
  lastRun,
  windowNote,
  fallbackZone,
  runNowState,
  runNowPending,
  onRunNow,
  onEdit,
}: ScheduleRowProps) {
  const { t } = useTranslation()
  const name = getTaskLabel(schedule.task_key)
  const description = getTaskDescription(schedule.task_key)
  const taskOff = task?.enabled === false
  const runNowBlocked = !schedule.enabled || taskOff || unavailable

  return (
    <tr className="border-t border-neutral-100 dark:border-neutral-800">
      <th scope="row" className={`${tdClass} text-left font-medium`}>
        <div>{name}</div>
        {schedule.label && (
          <div className="text-xs font-normal text-neutral-500 dark:text-neutral-400">{schedule.label}</div>
        )}
        {description && <div className="text-xs font-normal text-neutral-500 dark:text-neutral-400">{description}</div>}
        {task && taskOff && <DisabledByConfigNote task={task} />}
        {unavailable && (
          <div className="text-xs font-normal text-amber-700 dark:text-amber-400">
            {t('tasks.scheduled.unavailable')}
          </div>
        )}
      </th>
      <td className={tdClass}>
        <div>{describeTiming(schedule.timing, fallbackZone)}</div>
        {windowNote && <div className="mt-0.5 text-xs text-amber-700 dark:text-amber-400">{windowNote}</div>}
      </td>
      <ScheduleRunCells schedule={schedule} lastRun={lastRun}>
        {(runNowState || schedule.rerun_requested) && (
          <div className="mt-0.5 text-xs text-neutral-500 dark:text-neutral-400" aria-live="polite">
            {runNowState === 'requested'
              ? t('tasks.runNow.requested')
              : runNowState === 'queued_after_current'
                ? t('tasks.runNow.queued')
                : t('tasks.scheduled.rerunPending')}
          </div>
        )}
      </ScheduleRunCells>
      <td className={tdClass}>
        <div className="flex flex-wrap gap-1.5">
          <button
            type="button"
            className={buttonClass}
            onClick={() => onRunNow(schedule)}
            disabled={runNowBlocked || runNowPending}
            aria-label={t('tasks.actions.runNowFor', { name })}
          >
            {t('tasks.actions.runNow')}
          </button>
          <button
            type="button"
            className={buttonClass}
            onClick={() => onEdit(schedule)}
            disabled={unavailable}
            aria-label={t('tasks.actions.editFor', { name })}
          >
            {t('tasks.actions.edit')}
          </button>
        </div>
      </td>
    </tr>
  )
}

/** Read-only row of a task that runs locally on every instance and has no schedule. */
function InstanceTaskRow({ task }: { task: TaskDefinition }) {
  const { t } = useTranslation()
  const description = getTaskDescription(task.key)
  const interval = describeTiming({ kind: 'interval', interval_seconds: task.instance_every_s ?? 0 })
  return (
    <tr className="border-t border-neutral-100 dark:border-neutral-800">
      <th scope="row" className={`${tdClass} text-left font-medium`}>
        <div>{getTaskLabel(task.key)}</div>
        {description && <div className="text-xs font-normal text-neutral-500 dark:text-neutral-400">{description}</div>}
        {!task.enabled && <DisabledByConfigNote task={task} />}
      </th>
      <td className={tdClass}>{t('tasks.timing.perInstance', { interval })}</td>
      <td className={`${tdClass} whitespace-nowrap`}>{t('tasks.empty')}</td>
      <td className={`${tdClass} whitespace-nowrap`}>{t('tasks.empty')}</td>
      <td className={`${tdClass} text-xs text-neutral-500 dark:text-neutral-400`}>
        {t('tasks.scheduled.instanceNoHistory')}
      </td>
      <td className={tdClass} />
    </tr>
  )
}

type SystemTasks = ReturnType<typeof useSystemTasks>

export function SystemTaskSchedules({ system }: { system: SystemTasks }) {
  const { t } = useTranslation()
  const idBase = useId()
  const {
    tasksByKey,
    schedules,
    schedulesQuery,
    visibleSchedules,
    hiddenSchedules,
    instanceTasks,
    maintenanceCount,
    hiddenFailed,
    showMaintenance,
    setMaintenanceOpen,
    setEditing,
    runNowStates,
    runNowPending,
    handleRunNow,
    isUnavailable,
    windowNoteFor,
    windowZone,
    maintenanceWindow,
    loadFailed,
  } = system
  const { runsById } = system.history
  const renderRow = (schedule: TaskSchedule) => (
    <ScheduleRow
      key={schedule.id}
      schedule={schedule}
      task={tasksByKey.get(schedule.task_key)}
      unavailable={isUnavailable(schedule)}
      lastRun={schedule.last_job_id ? runsById.get(schedule.last_job_id) : undefined}
      windowNote={windowNoteFor(schedule, maintenanceWindow, windowZone)}
      fallbackZone={windowZone}
      runNowState={pendingRunNowStatus(runNowStates[schedule.id], schedule)}
      runNowPending={runNowPending === schedule.id}
      onRunNow={handleRunNow}
      onEdit={setEditing}
    />
  )

  return (
    <SettingsSection title={t('tasks.scheduled.title')}>
      {loadFailed && <p className="text-sm text-red-600 dark:text-red-400">{t('tasks.loadError')}</p>}
      {!loadFailed && schedules.length === 0 && !schedulesQuery.isLoading && (
        <p className="text-sm text-neutral-500 dark:text-neutral-400">{t('tasks.scheduled.emptyList')}</p>
      )}
      {visibleSchedules.length > 0 && (
        <TableFrame>
          <ScheduleTableHead />
          <tbody>{visibleSchedules.map(renderRow)}</tbody>
        </TableFrame>
      )}
      {maintenanceCount > 0 && (
        <div className="space-y-2">
          <button
            type="button"
            aria-expanded={showMaintenance}
            aria-controls={`${idBase}-maintenance`}
            onClick={() => setMaintenanceOpen(!showMaintenance)}
            className="flex w-full items-center gap-2 rounded-md px-1 py-1 text-left text-sm cursor-pointer hover:bg-neutral-50 dark:hover:bg-neutral-800/50"
          >
            {showMaintenance ? (
              <ChevronDown size={14} aria-hidden="true" />
            ) : (
              <ChevronRight size={14} aria-hidden="true" />
            )}
            <span className="font-medium text-neutral-800 dark:text-neutral-200">
              {t('tasks.scheduled.maintenanceGroup', { count: maintenanceCount })}
            </span>
            {hiddenFailed.length > 0 ? (
              <span className="inline-flex items-center gap-1 text-red-700 dark:text-red-400">
                <X size={13} aria-hidden="true" />
                {t('tasks.scheduled.maintenanceFailed', { count: hiddenFailed.length })}
              </span>
            ) : (
              <span className="inline-flex items-center gap-1 text-neutral-500 dark:text-neutral-400">
                <Check size={13} aria-hidden="true" />
                {t('tasks.scheduled.maintenanceAllOk')}
              </span>
            )}
          </button>
          {showMaintenance && (
            <div id={`${idBase}-maintenance`}>
              <TableFrame>
                <ScheduleTableHead />
                <tbody>
                  {hiddenSchedules.map(renderRow)}
                  {instanceTasks.map(task => (
                    <InstanceTaskRow key={task.key} task={task} />
                  ))}
                </tbody>
              </TableFrame>
            </div>
          )}
        </div>
      )}
    </SettingsSection>
  )
}

export function SystemTaskEditor({ system }: { system: SystemTasks }) {
  const { editing, setEditing, tasksByKey, windowZone, maintenanceWindow, saveSchedule } = system
  return (
    <>
      {editing && (
        <TaskScheduleEditor
          schedule={editing}
          task={tasksByKey.get(editing.task_key)}
          defaultZone={windowZone}
          maintenanceWindow={maintenanceWindow}
          windowZone={windowZone}
          windowApplies={windowAppliesToTask(tasksByKey.get(editing.task_key), tasksByKey)}
          onClose={() => setEditing(null)}
          onSaved={saveSchedule}
        />
      )}
    </>
  )
}
