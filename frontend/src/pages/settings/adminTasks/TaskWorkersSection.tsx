import { useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { AlertTriangle, Check, X } from 'lucide-react'
import { fetchTaskWorkers, type TaskWorker } from '@/api/tasks'
import { SettingsSection } from '@/components/ui/SettingsSection'
import { formatRunTime } from '@/lib/taskLabels'
import { TableFrame, tdClass, thClass } from './TaskDisplay'

function WorkersTable({ workers }: { workers: TaskWorker[] }) {
  const { t } = useTranslation()
  if (workers.length === 0) {
    return <p className="text-sm text-neutral-500 dark:text-neutral-400">{t('tasks.workers.emptyList')}</p>
  }
  return (
    <TableFrame>
      <thead className="bg-neutral-50 dark:bg-neutral-800/50">
        <tr>
          <th scope="col" className={thClass}>
            {t('tasks.workers.columns.host')}
          </th>
          <th scope="col" className={thClass}>
            {t('tasks.workers.columns.state')}
          </th>
          <th scope="col" className={thClass}>
            {t('tasks.workers.columns.runsTasks')}
          </th>
          <th scope="col" className={thClass}>
            {t('tasks.workers.columns.started')}
          </th>
          <th scope="col" className={thClass}>
            {t('tasks.workers.columns.heartbeat')}
          </th>
          <th scope="col" className={thClass}>
            {t('tasks.workers.columns.volumes')}
          </th>
        </tr>
      </thead>
      <tbody>
        {workers.map(w => (
          <tr key={w.worker_id} className="border-t border-neutral-100 dark:border-neutral-800">
            <th scope="row" className={`${tdClass} text-left font-medium`}>
              <div>{w.hostname}</div>
              <div className="font-mono text-xs font-normal text-neutral-500 dark:text-neutral-400">
                {w.worker_id.slice(0, 8)}
              </div>
            </th>
            <td className={tdClass}>
              <span className="inline-flex items-center gap-1">
                {w.alive ? (
                  <Check size={13} className="text-emerald-600 dark:text-emerald-400" aria-hidden="true" />
                ) : (
                  <X size={13} className="text-red-600 dark:text-red-400" aria-hidden="true" />
                )}
                {w.alive ? t('tasks.workers.alive') : t('tasks.workers.dead')}
              </span>
            </td>
            <td className={tdClass}>{w.runs_tasks ? t('tasks.workers.yes') : t('tasks.workers.no')}</td>
            <td className={`${tdClass} whitespace-nowrap`}>{formatRunTime(w.started_at)}</td>
            <td className={`${tdClass} whitespace-nowrap`}>{formatRunTime(w.heartbeat_at)}</td>
            <td className={tdClass}>
              {(w.volumes ?? []).length > 0 ? (w.volumes ?? []).join(', ') : t('tasks.workers.noVolumes')}
            </td>
          </tr>
        ))}
      </tbody>
    </TableFrame>
  )
}

export function useTaskWorkers() {
  const query = useQuery({ queryKey: ['admin-task-workers'], queryFn: fetchTaskWorkers, refetchInterval: 30_000 })
  const aliveRunners = (query.data ?? []).filter(w => w.alive && w.runs_tasks).length
  return { query, aliveRunners }
}

type WorkerState = ReturnType<typeof useTaskWorkers>

export function TaskWorkerWarning({ workers }: { workers: WorkerState }) {
  const { t } = useTranslation()
  const { query: workersQuery, aliveRunners } = workers
  return (
    <>
      {workersQuery.isSuccess && aliveRunners === 0 && (
        <div
          role="alert"
          className="flex items-start gap-2 rounded-lg border border-amber-300 dark:border-amber-700 bg-amber-50 dark:bg-amber-900/20 p-3 text-sm text-amber-800 dark:text-amber-300"
        >
          <AlertTriangle size={16} className="mt-0.5 shrink-0" aria-hidden="true" />
          <div>
            <p className="font-medium">{t('tasks.noWorkerBanner')}</p>
            <p>{t('tasks.noWorkerBannerHint')}</p>
          </div>
        </div>
      )}
    </>
  )
}

export function TaskWorkersSection({ workers }: { workers: WorkerState }) {
  const { t } = useTranslation()
  const { query: workersQuery, aliveRunners } = workers
  return (
    <SettingsSection
      title={t('tasks.workers.title')}
      description={workersQuery.isSuccess ? t('tasks.workers.summary', { count: aliveRunners }) : undefined}
    >
      {workersQuery.isError && <p className="text-sm text-red-600 dark:text-red-400">{t('tasks.loadError')}</p>}
      {workersQuery.data && <WorkersTable workers={workersQuery.data} />}
    </SettingsSection>
  )
}
