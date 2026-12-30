import { useMemo } from 'react'
import { useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { fetchTaskDbJobs } from '@/api/tasks'
import { SettingsSection } from '@/components/ui/SettingsSection'
import { RunStatusBadge } from '@/components/tasks/RunDisplay'
import { describeTiming, formatRunTime } from '@/lib/taskLabels'
import { TableFrame, tdClass, thClass } from './TaskDisplay'

const DB_JOBS_KEY = ['admin-task-db-jobs'] as const

/** Run status of a database job in the run status vocabulary (`Success` → `completed`). */
export function dbJobRunStatus(status: string | null): string | null {
  if (!status) return null
  const lower = status.toLowerCase()
  return lower === 'success' ? 'completed' : lower
}

/** Read-only list of the jobs the database schedules and runs itself. */
export function DbJobsSection() {
  const { t } = useTranslation()
  const query = useQuery({ queryKey: DB_JOBS_KEY, queryFn: fetchTaskDbJobs, refetchInterval: 60_000 })
  const jobs = useMemo(
    () => [...(query.data ?? [])].sort((a, b) => a.name.localeCompare(b.name) || a.job_id - b.job_id),
    [query.data],
  )

  return (
    <SettingsSection title={t('tasks.dbJobs.title')} description={t('tasks.dbJobs.description')}>
      {query.isError && <p className="text-sm text-red-600 dark:text-red-400">{t('tasks.loadError')}</p>}
      {query.isSuccess && jobs.length === 0 && (
        <p className="text-sm text-neutral-500 dark:text-neutral-400">{t('tasks.dbJobs.empty')}</p>
      )}
      {jobs.length > 0 && (
        <TableFrame>
          <thead className="bg-neutral-50 dark:bg-neutral-800/50">
            <tr>
              <th scope="col" className={thClass}>
                {t('tasks.dbJobs.name')}
              </th>
              <th scope="col" className={thClass}>
                {t('tasks.dbJobs.interval')}
              </th>
              <th scope="col" className={thClass}>
                {t('tasks.dbJobs.nextStart')}
              </th>
              <th scope="col" className={thClass}>
                {t('tasks.dbJobs.lastRun')}
              </th>
              <th scope="col" className={thClass}>
                {t('tasks.dbJobs.failures')}
              </th>
            </tr>
          </thead>
          <tbody>
            {jobs.map(job => {
              const status = dbJobRunStatus(job.last_run_status)
              return (
                <tr key={job.job_id} className="border-t border-neutral-100 dark:border-neutral-800">
                  <th scope="row" className={`${tdClass} text-left font-medium`}>
                    <div>{job.name || job.proc_name}</div>
                    <div className="text-xs font-normal text-neutral-500 dark:text-neutral-400">
                      <code className="break-all font-mono">{job.proc_name}</code>
                      {job.hypertable_name && (
                        <>
                          {' · '}
                          <code className="break-all font-mono">{job.hypertable_name}</code>
                        </>
                      )}
                    </div>
                  </th>
                  <td className={`${tdClass} whitespace-nowrap`}>
                    {job.schedule_interval_s > 0
                      ? describeTiming({ kind: 'interval', interval_seconds: job.schedule_interval_s })
                      : t('tasks.empty')}
                  </td>
                  <td className={`${tdClass} whitespace-nowrap`}>{formatRunTime(job.next_start)}</td>
                  <td className={tdClass}>
                    <div className="whitespace-nowrap">
                      {job.last_run_started_at ? formatRunTime(job.last_run_started_at) : t('tasks.scheduled.never')}
                    </div>
                    {status && <RunStatusBadge status={status} />}
                  </td>
                  <td
                    className={`${tdClass} tabular-nums ${job.total_failures > 0 ? 'text-red-700 dark:text-red-400' : ''}`}
                  >
                    {job.total_failures}
                  </td>
                </tr>
              )
            })}
          </tbody>
        </TableFrame>
      )}
    </SettingsSection>
  )
}
