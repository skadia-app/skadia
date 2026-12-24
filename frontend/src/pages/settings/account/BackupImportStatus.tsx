import { Link } from 'react-router-dom'
import { useState, type RefObject } from 'react'
import { useTranslation } from 'react-i18next'
import type { ImportResult } from './backupImport'

interface BackupImportProgressProps {
  progressCurrent: number
  progressTotal: number
  logLines: readonly string[]
  logEndRef: RefObject<HTMLDivElement | null>
}

export function BackupImportProgress({
  progressCurrent,
  progressTotal,
  logLines,
  logEndRef,
}: BackupImportProgressProps) {
  const { t } = useTranslation()
  const progressPct = progressTotal > 0 ? Math.round((progressCurrent / progressTotal) * 100) : 0
  return (
    <div className="space-y-4">
      {/* Progress bar */}
      <div className="space-y-1">
        <div className="flex justify-between text-xs text-neutral-500 dark:text-neutral-400">
          <span>
            {progressTotal > 0 ? `${progressCurrent} / ${progressTotal}` : t('account.dataImport.processing')}
          </span>
          {progressTotal > 0 && <span>{progressPct} %</span>}
        </div>
        <div className="h-2 rounded-full bg-neutral-200 dark:bg-neutral-700 overflow-hidden">
          <div
            className="h-full bg-accent-DEFAULT rounded-full transition-all duration-500"
            style={{ width: progressTotal > 0 ? `${progressPct}%` : '100%' }}
          />
        </div>
      </div>

      {/* Scrolling log */}
      <div className="h-48 overflow-y-auto rounded-lg bg-neutral-50 dark:bg-neutral-900 border border-neutral-200 dark:border-neutral-700 p-3 font-mono text-xs text-neutral-700 dark:text-neutral-300 space-y-0.5">
        {logLines.length === 0 && (
          <p className="text-neutral-400 dark:text-neutral-500">{t('account.dataImport.waitingForStatus')}</p>
        )}
        {logLines.map((line, idx) => (
          <p key={idx} className={line.startsWith('●') ? 'text-accent-DEFAULT' : 'text-green-600 dark:text-green-400'}>
            {line}
          </p>
        ))}
        <div ref={logEndRef} />
      </div>
    </div>
  )
}

interface BackupImportResultProps {
  result: ImportResult
  errorsExpanded: boolean
  onToggleErrors: () => void
  onReset: () => void
}

export function BackupImportResult({ result, errorsExpanded, onToggleErrors, onReset }: BackupImportResultProps) {
  const { t } = useTranslation()
  const [notesOpen, setNotesOpen] = useState(false)
  return (
    <div className="space-y-4">
      {/* Summary row */}
      <div className="flex flex-wrap gap-4 text-sm">
        <span className="text-green-600 dark:text-green-400 font-medium">
          {t('account.dataImport.resultImported', { count: result.imported })}
        </span>
        {result.skipped > 0 && (
          <span className="text-neutral-500 dark:text-neutral-400">
            {t('account.dataImport.resultSkipped', { count: result.skipped })}
          </span>
        )}
        {result.errors.length > 0 && (
          <span className="text-red-600 dark:text-red-400">
            {t('account.dataImport.resultErrors', { count: result.errors.length })}
          </span>
        )}
      </div>

      {/* Collapsible error list */}
      {result.errors.length > 0 && (
        <div className="rounded-lg border border-red-200 dark:border-red-800 overflow-hidden">
          <button
            type="button"
            onClick={onToggleErrors}
            className="w-full flex items-center justify-between px-3 py-2 text-sm font-medium text-red-700 dark:text-red-400 bg-red-50 dark:bg-red-950/30 hover:bg-red-100 dark:hover:bg-red-950/50 transition-colors cursor-pointer"
          >
            {t('account.dataImport.errorsHeading')}
            <span className="text-xs">{errorsExpanded ? '▲' : '▼'}</span>
          </button>
          {errorsExpanded && (
            <ul className="px-3 py-2 space-y-1 font-mono text-xs text-neutral-700 dark:text-neutral-300 max-h-40 overflow-y-auto">
              {result.errors.map((err, idx) => (
                <li key={idx} className="text-red-600 dark:text-red-400">
                  {err}
                </li>
              ))}
            </ul>
          )}
        </div>
      )}

      {!!result.warnings?.length && (
        <details
          className="rounded-lg border border-amber-200 dark:border-amber-800 overflow-hidden"
          onToggle={e => setNotesOpen(e.currentTarget.open)}
        >
          <summary className="px-3 py-2 text-sm font-medium text-amber-800 dark:text-amber-300 bg-amber-50 dark:bg-amber-950/30 hover:bg-amber-100 dark:hover:bg-amber-950/50 transition-colors cursor-pointer">
            {t('account.dataImport.resultWarnings', { count: result.warnings.length })}
          </summary>
          {notesOpen && (
            <ul className="px-3 py-2 space-y-1 font-mono text-xs text-neutral-700 dark:text-neutral-300 max-h-40 overflow-y-auto break-words">
              {result.warnings.map((warning, idx) => (
                <li key={idx}>{warning}</li>
              ))}
            </ul>
          )}
        </details>
      )}

      {result.workshopNotice && (
        <p className="rounded-lg border border-neutral-200 bg-neutral-50 px-3 py-2 text-sm dark:border-neutral-700 dark:bg-neutral-800/50">
          {t('account.dataImport.workshopNotice')}{' '}
          <Link to="/gear?tab=review" className="text-accent-DEFAULT hover:underline">
            {t('account.dataImport.workshopNoticeLink')}
          </Link>
        </p>
      )}

      {/* Hint: enrichment */}
      <p className="text-xs text-neutral-500 dark:text-neutral-400">{t('account.dataImport.resultEnrichmentHint')}</p>

      {/* Hint: OAuth */}
      <p className="text-xs text-neutral-500 dark:text-neutral-400">{t('account.dataImport.resultOAuthHint')}</p>

      {/* New import button */}
      <button
        type="button"
        onClick={onReset}
        className="px-4 py-2 rounded-lg border border-neutral-200 dark:border-neutral-700 text-sm text-neutral-700 dark:text-neutral-300 hover:bg-neutral-50 dark:hover:bg-neutral-800 transition-colors cursor-pointer"
      >
        {t('account.dataImport.newImport')}
      </button>
    </div>
  )
}
