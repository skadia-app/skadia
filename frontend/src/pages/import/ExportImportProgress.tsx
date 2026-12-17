import { useTranslation } from 'react-i18next'
import { ImportJobLog, type ImportLogEntry } from './ImportJobLog'
import { ImportJobProgress } from './ImportJobProgress'
import { importCurrentModuleLabel } from './importLabels'

export interface ImportJob {
  id: string
  status: string
  source_path: string
  total_modules: number
  completed_modules: number
  current_module: string | null
  started_at: string | null
  completed_at: string | null
  created_at: string
  errors?: string[] | null
}

interface ImportPhaseProps {
  jobId: string | null
  job: ImportJob | null
  importing: boolean
  importError: string | null
  log: ImportLogEntry[]
  progress: number
  fusionCount: number | null
}

export function ImportPhase({ jobId, job, importing, importError, log, progress, fusionCount }: ImportPhaseProps) {
  const { t } = useTranslation()
  return (
    <ImportJobProgress
      jobId={jobId}
      status={job?.status}
      importing={importing}
      importError={importError}
      progress={progress}
      indeterminate={job?.status === 'running' && job.total_modules === 0}
      progressLabel={
        job &&
        job.total_modules > 0 &&
        t('importsPage.progress.categories', {
          completed: job.completed_modules,
          total: job.total_modules,
          progress,
        })
      }
      currentStep={
        job?.status === 'running' && job.current_module ? importCurrentModuleLabel(job.current_module, t) : null
      }
    >
      <ImportJobLog log={log} />

      {/* Completion summary */}
      {job?.status === 'completed' && (
        <div
          className={`rounded-lg p-3 border ${
            job.errors && job.errors.length > 0
              ? 'bg-yellow-50 dark:bg-yellow-900/20 border-yellow-200 dark:border-yellow-800'
              : 'bg-green-50 dark:bg-green-900/20 border-green-200 dark:border-green-800'
          }`}
        >
          <p
            className={`text-sm font-medium ${
              job.errors && job.errors.length > 0
                ? 'text-yellow-800 dark:text-yellow-300'
                : 'text-green-800 dark:text-green-300'
            }`}
          >
            {t('importsPage.summary.completed', {
              completed: job.completed_modules,
              total: job.total_modules,
            })}
            {job.errors && job.errors.length > 0 && t('importsPage.summary.errorCount', { count: job.errors.length })}
          </p>
          <p
            className={`text-xs mt-1 ${
              job.errors && job.errors.length > 0
                ? 'text-yellow-700 dark:text-yellow-400'
                : 'text-green-700 dark:text-green-400'
            }`}
          >
            {t('importsPage.summary.activitiesVisible')}
          </p>
          {job.errors && job.errors.length > 0 && (
            <details className="mt-2">
              <summary className="text-xs text-yellow-700 dark:text-yellow-400 cursor-pointer hover:underline">
                {t('importsPage.summary.showErrors')}
              </summary>
              <ul className="mt-1 space-y-0.5 max-h-32 overflow-y-auto">
                {job.errors.map((err, i) => (
                  <li key={i} className="text-xs text-yellow-700 dark:text-yellow-400 font-mono break-all">
                    {err}
                  </li>
                ))}
              </ul>
            </details>
          )}
        </div>
      )}

      {/* Fusion candidates hint */}
      {job?.status === 'completed' && fusionCount !== null && fusionCount > 0 && (
        <div className="rounded-lg bg-blue-50 dark:bg-blue-900/20 border border-blue-200 dark:border-blue-800 p-3 mt-3">
          <p className="text-sm font-medium text-blue-800 dark:text-blue-300">
            {t('importsPage.fusion.found', {
              count: fusionCount,
              displayCount: fusionCount >= 5 ? t('importsPage.fusion.several') : fusionCount,
            })}
          </p>
          <p className="text-xs text-blue-700 dark:text-blue-400 mt-1">{t('importsPage.fusion.description')}</p>
          <a
            href="/workshop/fusion"
            className="inline-block mt-2 text-xs font-medium text-blue-600 dark:text-blue-400 hover:underline"
          >
            {t('importsPage.fusion.review')}
          </a>
        </div>
      )}

      {/* Failure summary */}
      {job?.status === 'failed' && (
        <div className="rounded-lg bg-red-50 dark:bg-red-900/20 border border-red-200 dark:border-red-800 p-3 space-y-1">
          <p className="text-sm font-medium text-red-800 dark:text-red-300">{t('importsPage.summary.failed')}</p>
          {job.errors && job.errors.length > 0 && (
            <ul className="mt-1 space-y-0.5">
              {job.errors.map((err, i) => (
                <li key={i} className="text-xs text-red-700 dark:text-red-400 font-mono">
                  {err}
                </li>
              ))}
            </ul>
          )}
        </div>
      )}
    </ImportJobProgress>
  )
}
