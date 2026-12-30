import { useMemo, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { TASK_RUNS_PAGE_SIZE, type TaskRun, type TaskSchedule } from '@/api/tasks'
import { SettingsSection } from '@/components/ui/SettingsSection'
import { RunMessageLine, RunStatusBadge } from '@/components/tasks/RunDisplay'
import {
  formatDuration,
  formatRunTime,
  getFailure,
  getRunNote,
  getSkipReasonText,
  getTaskLabel,
  getTriggeredByLabel,
  runDisplayStatus,
} from '@/lib/taskLabels'
import { buttonClass, tdClass, thClass, FailureNote, ownerLabel, OwnerName, TableFrame } from './TaskDisplay'
import type { RunCancelProps, useTaskRunHistory } from './useTaskRunHistory'

function RunOutcome({ run, cancelling }: { run: TaskRun; cancelling: boolean }) {
  const { t } = useTranslation()
  const status = runDisplayStatus(run)
  const failure = status === 'failed' ? getFailure(run) : null
  const skipNote = status === 'skipped' ? getSkipReasonText(run.skip_reason) : null
  const note = status === 'completed' || status === 'failed' || status === 'cancelled' ? getRunNote(run) : null
  return (
    <>
      <RunStatusBadge status={status} />
      {failure && <FailureNote failure={failure} />}
      {skipNote && <div className="mt-0.5 text-xs text-neutral-500 dark:text-neutral-400">{skipNote}</div>}
      {note && <RunMessageLine message={note} tone="note" />}
      {cancelling && (
        <div className="mt-0.5 text-xs text-neutral-500 dark:text-neutral-400">{t('tasks.cancel.requested')}</div>
      )}
    </>
  )
}

interface RunHistoryTableProps extends RunCancelProps {
  runs: TaskRun[]
  /** The schedules of the runs, to name the event that started a run. */
  schedules?: readonly Pick<TaskSchedule, 'id' | 'timing'>[]
  /** Adds the owner column for runs of users' tasks. */
  showOwner?: boolean
}

function RunHistoryTable({
  runs,
  schedules = [],
  showOwner = false,
  cancelPending,
  cancelRequested,
  onCancel,
}: RunHistoryTableProps) {
  const { t } = useTranslation()
  const eventKeyBySchedule = useMemo(
    () => new Map(schedules.map(s => [s.id, s.timing.event_key] as const)),
    [schedules],
  )
  return (
    <TableFrame>
      <thead className="bg-neutral-50 dark:bg-neutral-800/50">
        <tr>
          <th scope="col" className={thClass}>
            {t('tasks.history.columns.task')}
          </th>
          {showOwner && (
            <th scope="col" className={thClass}>
              {t('tasks.userTasks.owner')}
            </th>
          )}
          <th scope="col" className={thClass}>
            {t('tasks.history.columns.start')}
          </th>
          <th scope="col" className={thClass}>
            {t('tasks.history.columns.duration')}
          </th>
          <th scope="col" className={thClass}>
            {t('tasks.history.columns.result')}
          </th>
          <th scope="col" className={thClass}>
            {t('tasks.history.columns.trigger')}
          </th>
          <th scope="col" className={thClass}>
            {t('tasks.history.columns.actions')}
          </th>
        </tr>
      </thead>
      <tbody>
        {runs.map(run => {
          const name = getTaskLabel(run.task_key)
          const cancelling = run.status === 'running' && (run.cancel_requested || cancelRequested.has(run.id))
          return (
            <tr key={run.id} className="border-t border-neutral-100 dark:border-neutral-800">
              <th scope="row" className={`${tdClass} text-left font-medium`}>
                {name}
              </th>
              {showOwner && (
                <td className={tdClass}>
                  <OwnerName owner={run.owner} />
                </td>
              )}
              <td className={`${tdClass} whitespace-nowrap`}>{formatRunTime(run.started_at)}</td>
              <td className={`${tdClass} whitespace-nowrap`}>{formatDuration(run.started_at, run.finished_at)}</td>
              <td className={tdClass}>
                <RunOutcome run={run} cancelling={Boolean(cancelling)} />
              </td>
              <td className={tdClass}>
                {getTriggeredByLabel(
                  run.triggered_by,
                  run.schedule_id ? eventKeyBySchedule.get(run.schedule_id) : null,
                )}
                {run.attempt > 1 && (
                  <div className="text-xs text-neutral-500 dark:text-neutral-400">
                    {t('tasks.history.attempt', { attempt: run.attempt })}
                  </div>
                )}
              </td>
              <td className={tdClass}>
                {run.status === 'running' && run.cancellable && (
                  <button
                    type="button"
                    className={buttonClass}
                    onClick={() => onCancel(run)}
                    disabled={cancelPending === run.id || cancelling}
                    aria-label={
                      showOwner
                        ? t('tasks.userTasks.cancelRunFor', { name, owner: ownerLabel(run.owner, t('tasks.empty')) })
                        : t('tasks.actions.cancelRunFor', { name })
                    }
                  >
                    {t('tasks.actions.cancelRun')}
                  </button>
                )}
              </td>
            </tr>
          )
        })}
      </tbody>
    </TableFrame>
  )
}

export function TaskRunHistory({
  history,
  schedules,
  showOwner,
  cancel,
  children,
}: {
  history: ReturnType<typeof useTaskRunHistory>
  schedules: readonly Pick<TaskSchedule, 'id' | 'timing'>[]
  showOwner?: boolean
  cancel: RunCancelProps
  children?: ReactNode
}) {
  const { t } = useTranslation()
  const { query, runs } = history
  return (
    <SettingsSection
      title={t('tasks.history.title')}
      description={t('tasks.history.description', { count: TASK_RUNS_PAGE_SIZE })}
    >
      {children}
      {query.isError && <p className="text-sm text-red-600 dark:text-red-400">{t('tasks.loadError')}</p>}
      {query.isSuccess && runs.length === 0 && (
        <p className="text-sm text-neutral-500 dark:text-neutral-400">{t('tasks.history.emptyList')}</p>
      )}
      {runs.length > 0 && <RunHistoryTable runs={runs} schedules={schedules} showOwner={showOwner} {...cancel} />}
      {query.hasNextPage && (
        <button
          type="button"
          className={buttonClass}
          onClick={() => void query.fetchNextPage()}
          disabled={query.isFetchingNextPage}
        >
          {t('tasks.actions.loadMore')}
        </button>
      )}
    </SettingsSection>
  )
}
