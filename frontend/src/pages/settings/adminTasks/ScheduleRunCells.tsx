import { useTranslation } from 'react-i18next'
import type { RunNowResponse, TaskRun, TaskSchedule } from '@/api/tasks'
import { RunMessageLine, RunStatusBadge } from '@/components/tasks/RunDisplay'
import {
  formatRunTime,
  getRunNote,
  getScheduleFailure,
  getScheduleOffReason,
  getSkipReasonText,
  scheduleDisplayStatus,
} from '@/lib/taskLabels'
import { pendingRunNowStatus } from '@/lib/taskSchedule'
import { FailureNote, tdClass } from './TaskDisplay'

function scheduleOutcome(schedule: TaskSchedule<object>, lastRun: TaskRun | undefined) {
  const lastStatus = scheduleDisplayStatus(schedule)
  // The engine's reason for switching the schedule off is its stored error, not a failure of the last run.
  const offReason = getScheduleOffReason(schedule)
  const failure = lastStatus === 'failed' && !offReason ? getScheduleFailure(schedule, lastRun) : null
  const skipNote = lastStatus === 'skipped' && !offReason ? getSkipReasonText(schedule.last_error) : null
  const note =
    schedule.last_status && (lastStatus === 'completed' || lastStatus === 'failed' || lastStatus === 'cancelled')
      ? getRunNote({
          status: schedule.last_status,
          message_code: schedule.last_message_code ?? null,
          params: schedule.last_params ?? null,
        })
      : null
  return { lastStatus, offReason, failure, skipNote, note }
}

/** Timing and outcome cells shared by system and user schedules. */
export function ScheduleRunCells({
  schedule,
  lastRun,
  runNowState = pendingRunNowStatus(undefined, schedule),
}: {
  schedule: TaskSchedule<object>
  lastRun: TaskRun | undefined
  runNowState?: RunNowResponse['status']
}) {
  const { t } = useTranslation()
  const running = Boolean(schedule.running_job_id)
  const { lastStatus, offReason, failure, skipNote, note } = scheduleOutcome(schedule, lastRun)
  return (
    <>
      <td className={`${tdClass} whitespace-nowrap`}>
        {!schedule.enabled
          ? t('tasks.scheduled.disabled')
          : running
            ? t('tasks.scheduled.running')
            : formatRunTime(schedule.next_run_at)}
        {offReason && (
          <div className="mt-0.5 whitespace-normal text-xs text-neutral-500 dark:text-neutral-400">{offReason}</div>
        )}
      </td>
      <td className={`${tdClass} whitespace-nowrap`}>
        {schedule.last_run_at ? formatRunTime(schedule.last_run_at) : t('tasks.scheduled.never')}
      </td>
      <td className={tdClass}>
        {running ? (
          <RunStatusBadge status="running" />
        ) : lastStatus ? (
          <RunStatusBadge status={lastStatus} />
        ) : (
          t('tasks.empty')
        )}
        {failure && <FailureNote failure={failure} />}
        {skipNote && <div className="mt-0.5 text-xs text-neutral-500 dark:text-neutral-400">{skipNote}</div>}
        {note && <RunMessageLine message={note} tone="note" />}
        {(runNowState || schedule.rerun_requested) && <PendingRun state={runNowState} />}
      </td>
    </>
  )
}

function PendingRun({ state: runNowState }: { state: RunNowResponse['status'] | undefined }) {
  const { t } = useTranslation()
  return (
    <div className="mt-0.5 text-xs text-neutral-500 dark:text-neutral-400" aria-live="polite">
      {runNowState === 'requested'
        ? t('tasks.runNow.requested')
        : runNowState === 'queued_after_current'
          ? t('tasks.runNow.queued')
          : t('tasks.scheduled.rerunPending')}
    </div>
  )
}
