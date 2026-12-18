import type { ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { importJobStatusLabel } from './importLabels'

interface ImportJobProgressProps {
  jobId: string | null
  status: string | undefined
  importing: boolean
  importError: string | null
  progress: number
  indeterminate: boolean
  progressLabel: ReactNode
  currentStep: string | null
  children: ReactNode
  footer?: ReactNode
}

export function ImportJobProgress({
  jobId,
  status,
  importing,
  importError,
  progress,
  indeterminate,
  progressLabel,
  currentStep,
  children,
  footer,
}: ImportJobProgressProps) {
  const { t } = useTranslation()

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
                status === 'completed'
                  ? 'text-green-600 dark:text-green-400'
                  : status === 'failed'
                    ? 'text-red-600 dark:text-red-400'
                    : 'text-neutral-700 dark:text-neutral-300'
              }`}
            >
              {importJobStatusLabel(status, t)}
            </span>
            <span className="text-xs text-neutral-500 tabular-nums font-mono">
              {t('importsPage.jobShort', { id: jobId.slice(0, 8) })}
              {progressLabel}
            </span>
          </div>

          <div className="w-full h-2 bg-neutral-200 dark:bg-neutral-700 rounded-full overflow-hidden">
            <div
              className={`h-full rounded-full transition-all duration-500 ${
                status === 'completed' ? 'bg-green-500' : status === 'failed' ? 'bg-red-500' : 'bg-accent-DEFAULT'
              }`}
              style={{ width: status === 'completed' ? '100%' : indeterminate ? '10%' : `${progress}%` }}
            />
          </div>

          {currentStep !== null && (
            <p className="text-xs text-neutral-500 dark:text-neutral-400 font-mono truncate">{currentStep}</p>
          )}

          {children}
        </div>
      )}
      {footer}
    </div>
  )
}
