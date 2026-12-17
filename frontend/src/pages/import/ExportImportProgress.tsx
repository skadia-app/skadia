import { useTranslation } from 'react-i18next'
import { FALLBACK_LANGUAGE } from '@/i18n/languages'
import { formatTimestamp, importCurrentModuleLabel, importJobStatusLabel } from './importLabels'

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

export interface LogEntry {
  timestamp: Date
  message: string
  kind?: 'info' | 'error' | 'completed'
}

interface ImportPhaseProps {
  jobId: string | null
  job: ImportJob | null
  importing: boolean
  importError: string | null
  log: LogEntry[]
  logEndRef: React.RefObject<HTMLDivElement | null>
  progress: number
  fusionCount: number | null
}

export function ImportPhase({
  jobId,
  job,
  importing,
  importError,
  log,
  logEndRef,
  progress,
  fusionCount,
}: ImportPhaseProps) {
  const { t, i18n } = useTranslation()
  return (
    <div className="space-y-4">
      {importing && !jobId && (
        <p className="text-sm text-neutral-500 dark:text-neutral-400">{t('importsPage.startingJob')}</p>
      )}

      {importError && <p className="text-sm text-red-600 dark:text-red-400">{importError}</p>}

      {jobId && (
        <div className="space-y-4">
          <div className="flex items-center justify-between text-sm">
            <span
              className={`font-medium ${
                job?.status === 'completed'
                  ? 'text-green-600 dark:text-green-400'
                  : job?.status === 'failed'
                    ? 'text-red-600 dark:text-red-400'
                    : 'text-neutral-700 dark:text-neutral-300'
              }`}
            >
              {importJobStatusLabel(job?.status, t)}
            </span>
            <span className="text-xs text-neutral-500 tabular-nums font-mono">
              {t('importsPage.jobShort', { id: jobId.slice(0, 8) })}
              {job &&
                job.total_modules > 0 &&
                t('importsPage.progress.categories', {
                  completed: job.completed_modules,
                  total: job.total_modules,
                  progress,
                })}
            </span>
          </div>

          {/* Progress bar */}
          <div className="w-full h-2 bg-neutral-200 dark:bg-neutral-700 rounded-full overflow-hidden">
            <div
              className={`h-full rounded-full transition-all duration-500 ${
                job?.status === 'completed'
                  ? 'bg-green-500'
                  : job?.status === 'failed'
                    ? 'bg-red-500'
                    : 'bg-accent-DEFAULT'
              }`}
              style={{
                width:
                  job?.status === 'completed'
                    ? '100%'
                    : job?.status === 'running' && job.total_modules === 0
                      ? '10%'
                      : `${progress}%`,
              }}
            />
          </div>

          {/* Current module indicator */}
          {job?.status === 'running' && job.current_module && (
            <p className="text-xs text-neutral-500 dark:text-neutral-400 font-mono truncate">
              {importCurrentModuleLabel(job.current_module, t)}
            </p>
          )}

          {/* Terminal log */}
          {log.length > 0 && (
            <div
              className="rounded-lg bg-neutral-900 border border-neutral-800 p-3 h-48 overflow-y-auto font-mono text-xs leading-relaxed"
              aria-label={t('importsPage.log.label')}
            >
              {log.map((entry, i) => (
                <div key={i} className="flex gap-3">
                  <span className="shrink-0 text-neutral-500 select-none">
                    {formatTimestamp(entry.timestamp, i18n.resolvedLanguage ?? i18n.language ?? FALLBACK_LANGUAGE)}
                  </span>
                  <span
                    className={
                      entry.kind === 'error'
                        ? 'text-red-400'
                        : entry.kind === 'completed'
                          ? 'text-green-400'
                          : 'text-neutral-200'
                    }
                  >
                    {entry.message}
                  </span>
                </div>
              ))}
              <div ref={logEndRef} />
            </div>
          )}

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
                {job.errors &&
                  job.errors.length > 0 &&
                  t('importsPage.summary.errorCount', { count: job.errors.length })}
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
        </div>
      )}
    </div>
  )
}
