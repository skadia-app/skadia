import { useTranslation } from 'react-i18next'
import type { ImportOptions, ScanResult } from '@/api/importWizard'
import { importCategoryLabel, importConflictStrategyOptions, importFoundLabel } from './importLabels'

export type WizardPhase = 'scan' | 'config' | 'import'

interface StepIndicatorProps {
  phase: WizardPhase
}

// Narrow screens only have room for the name of the current step.
function stepLabelClass(offset: number): string {
  if (offset === 0) return 'text-neutral-900 dark:text-neutral-100'
  return offset < 0
    ? 'max-sm:sr-only text-neutral-600 dark:text-neutral-400'
    : 'max-sm:sr-only text-neutral-400 dark:text-neutral-500'
}

export function StepIndicator({ phase }: StepIndicatorProps) {
  const { t } = useTranslation()
  const steps: { id: WizardPhase; label: string; num: number }[] = [
    { id: 'scan', label: t('importsPage.steps.scan'), num: 1 },
    { id: 'config', label: t('importsPage.steps.config'), num: 2 },
    { id: 'import', label: t('importsPage.steps.import'), num: 3 },
  ]
  const currentIdx = steps.findIndex(s => s.id === phase)
  return (
    <div className="flex items-center gap-0 mb-6">
      {steps.map((step, idx) => {
        const isActive = step.id === phase
        const isDone = idx < currentIdx
        return (
          <div
            key={step.id}
            aria-current={isActive ? 'step' : undefined}
            className="flex items-center flex-1 last:flex-none"
          >
            <div className="flex items-center gap-2">
              <div
                className={`w-7 h-7 rounded-full flex items-center justify-center text-xs font-semibold shrink-0 transition-colors ${
                  isDone
                    ? 'bg-green-500 text-white'
                    : isActive
                      ? 'bg-accent-DEFAULT text-white'
                      : 'bg-neutral-200 dark:bg-neutral-700 text-neutral-500 dark:text-neutral-400'
                }`}
              >
                {isDone ? (
                  <svg className="w-4 h-4" fill="none" viewBox="0 0 24 24" stroke="currentColor" strokeWidth={2.5}>
                    <path strokeLinecap="round" strokeLinejoin="round" d="M5 13l4 4L19 7" />
                  </svg>
                ) : (
                  step.num
                )}
              </div>
              <span className={`text-sm font-medium whitespace-nowrap ${stepLabelClass(idx - currentIdx)}`}>
                {step.label}
              </span>
            </div>
            {idx < steps.length - 1 && (
              <div
                className={`flex-1 h-px mx-3 transition-colors ${
                  isDone ? 'bg-green-400' : 'bg-neutral-200 dark:bg-neutral-700'
                }`}
              />
            )}
          </div>
        )
      })}
    </div>
  )
}

// ---------------------------------------------------------------------------
// Phase 1: Scan — results display (scan is triggered from card 1)
// ---------------------------------------------------------------------------

interface ScanResultsProps {
  result: ScanResult
  onContinue: (result: ScanResult) => void
}

export function ScanResultsView({ result, onContinue }: ScanResultsProps) {
  const { t } = useTranslation()
  const hasAny = Object.values(result).some(v => v !== undefined)
  if (!hasAny) {
    return <p className="text-sm text-neutral-500 dark:text-neutral-400">{t('importsPage.noImportableData')}</p>
  }
  return (
    <div className="space-y-4">
      <div className="grid grid-cols-2 gap-3">
        {Object.entries(result).map(([cat, stats]) =>
          stats ? (
            <div key={cat} className="rounded-xl border border-neutral-200 dark:border-neutral-800 p-3">
              <div className="font-medium text-sm">{importCategoryLabel(cat, t)}</div>
              <div className="text-xs text-neutral-500 mt-0.5">{importFoundLabel(stats, t)}</div>
            </div>
          ) : null,
        )}
      </div>
      <button
        onClick={() => onContinue(result)}
        className="cursor-pointer px-4 py-2 rounded-lg text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 transition-colors"
      >
        {t('importsPage.continueToConfig')}
      </button>
    </div>
  )
}

// ---------------------------------------------------------------------------
// Phase 2: Config
// ---------------------------------------------------------------------------

interface ConfigPhaseProps {
  platform: 'garmin' | 'strava'
  scanResult: ScanResult
  options: ImportOptions
  onChange: (o: ImportOptions) => void
  onStart: () => void
}

export function ConfigPhase({ platform, scanResult, options, onChange, onStart }: ConfigPhaseProps) {
  const { t } = useTranslation()
  const categories = Object.entries(scanResult)
    .filter(([, stats]) => stats !== undefined)
    .map(([cat]) => cat)

  const selectedCategories = options.categories ?? categories

  const showDateRange = selectedCategories.includes('activities')
  const invalidRange = showDateRange && !!options.date_from && !!options.date_to && options.date_from > options.date_to

  return (
    <div className="space-y-6">
      {/* Category toggles */}
      <div className="space-y-2">
        <h3 className="text-sm font-medium text-neutral-700 dark:text-neutral-300">{t('importsPage.whatToImport')}</h3>
        {categories.map(cat => {
          const stats = scanResult[cat]!
          const selected = selectedCategories.includes(cat)
          return (
            <label key={cat} className="flex items-center gap-3 cursor-pointer">
              <input
                type="checkbox"
                checked={selected}
                onChange={e => {
                  const next = e.target.checked
                    ? [...selectedCategories.filter(c => c !== cat), cat]
                    : selectedCategories.filter(c => c !== cat)
                  onChange({ ...options, categories: next })
                }}
                className="w-4 h-4 accent-accent-DEFAULT"
              />
              <span className="flex-1 text-sm">{importCategoryLabel(cat, t)}</span>
              <span className="text-xs text-neutral-400">{importFoundLabel(stats, t)}</span>
            </label>
          )
        })}
      </div>

      {/* Date range */}
      {showDateRange && (
        <div>
          <h3 className="text-sm font-medium text-neutral-700 dark:text-neutral-300 mb-2">
            {t('importsPage.dateRangeOptional')}
          </h3>
          <div className="flex items-center gap-2">
            <input
              type="date"
              aria-label={t('importsPage.dateFrom')}
              aria-invalid={invalidRange}
              value={options.date_from ?? ''}
              onChange={e => onChange({ ...options, date_from: e.target.value || undefined })}
              className="border border-neutral-300 dark:border-neutral-700 rounded-lg px-3 py-1.5 text-sm bg-white dark:bg-neutral-900 text-neutral-900 dark:text-neutral-100"
            />
            <span className="text-neutral-400">–</span>
            <input
              type="date"
              aria-label={t('importsPage.dateTo')}
              aria-invalid={invalidRange}
              value={options.date_to ?? ''}
              onChange={e => onChange({ ...options, date_to: e.target.value || undefined })}
              className="border border-neutral-300 dark:border-neutral-700 rounded-lg px-3 py-1.5 text-sm bg-white dark:bg-neutral-900 text-neutral-900 dark:text-neutral-100"
            />
          </div>
          {invalidRange && (
            <p role="alert" className="mt-1 text-sm text-red-600 dark:text-red-400">
              {t('importsPage.diagnostics.invalidDateRange')}
            </p>
          )}
        </div>
      )}

      {/* Conflict strategy */}
      <div>
        <h3 className="text-sm font-medium text-neutral-700 dark:text-neutral-300 mb-2">
          {t('importsPage.conflict.title')}
        </h3>
        <div className="space-y-2">
          {importConflictStrategyOptions(t).map(opt => (
            <label key={opt.value} className="flex gap-3 cursor-pointer">
              <input
                type="radio"
                name={`strategy-${platform}`}
                value={opt.value}
                checked={options.conflict_strategy === opt.value}
                onChange={() => onChange({ ...options, conflict_strategy: opt.value })}
                className="mt-0.5 accent-accent-DEFAULT"
              />
              <div>
                <div className="text-sm font-medium">{opt.label}</div>
                <div className="text-xs text-neutral-500">{opt.desc}</div>
              </div>
            </label>
          ))}
        </div>
      </div>

      {platform === 'garmin' && showDateRange && (
        <label className="flex gap-3 cursor-pointer">
          <input
            type="checkbox"
            checked={!options.include_deleted}
            onChange={e => onChange({ ...options, include_deleted: !e.target.checked })}
            className="mt-0.5 w-4 h-4 shrink-0 accent-accent-DEFAULT"
          />
          <span>
            <span className="block text-sm font-medium">{t('importsPage.skipDeleted.label')}</span>
            <span className="block text-xs text-neutral-500">{t('importsPage.skipDeleted.desc')}</span>
          </span>
        </label>
      )}

      <button
        onClick={onStart}
        disabled={selectedCategories.length === 0 || invalidRange}
        className="px-4 py-2 rounded-lg text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 disabled:opacity-50 disabled:cursor-not-allowed cursor-pointer transition-colors"
      >
        {t('importsPage.startImport')}
      </button>
    </div>
  )
}
