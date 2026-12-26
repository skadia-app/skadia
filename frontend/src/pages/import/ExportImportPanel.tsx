import { useState, useRef, useEffect } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { getFusionQueue, type ScanResult, type ImportOptions } from '@/api/importWizard'
import { useImportJobPolling } from '@/hooks/useImportJobPolling'
import { ConfigPhase, ScanResultsView, StepIndicator, type WizardPhase } from './ExportImportPhases'
import { ExportImportProgress } from './ExportImportProgress'
import { exportImportApi, type ExportImportJob, type ExportImportSource } from './exportImportApi'
import { saveImportJob } from './importJobStorage'
import { importReasonLabel, importRequestReason, isImportUploadBusy } from '@/lib/importDiagnostics'
import { importCurrentModuleLabel, importJobErrorLabel } from './importLabels'
import { StravaLanguageModal, StravaLanguageNotice } from './StravaExportLanguage'

import { useImportJobLog } from './ImportJobLog'
import { useImportJobCompletion, useImportJobReconnect } from './useImportJobLifecycle'

const SOURCE_LABELS = {
  garmin: {
    title: 'importsPage.sources.garmin.dirLabel',
    hint: 'importsPage.sources.garmin.dirHint',
    placeholder: 'importsPage.sources.garmin.dirPlaceholder',
  },
  strava: {
    title: 'importsPage.sources.strava.dirLabel',
    hint: 'importsPage.sources.strava.dirHint',
    placeholder: 'importsPage.sources.strava.dirPlaceholder',
  },
} as const

interface ExportImportPanelProps {
  platform: ExportImportSource
  pathImportEnabled: boolean
  capsLoading: boolean
}

export function ExportImportPanel({ platform, pathImportEnabled, capsLoading }: ExportImportPanelProps) {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const STORAGE_KEY = `skadia-import-job-${platform}`
  const source = exportImportApi[platform]
  const labels = SOURCE_LABELS[platform]

  const [sourcePath, setSourcePath] = useState('')
  const [uploadStatus, setUploadStatus] = useState<'idle' | 'uploading' | 'scanning'>('idle')
  const [scanning, setScanning] = useState(false)
  const [scanError, setScanError] = useState<string | null>(null)
  const [languageRejected, setLanguageRejected] = useState(false)
  const fileInputRef = useRef<HTMLInputElement | null>(null)

  // Wizard state
  const [phase, setPhase] = useState<WizardPhase>('scan')
  const [scanResult, setScanResult] = useState<ScanResult | null>(null)
  const [importOptions, setImportOptions] = useState<ImportOptions>({
    conflict_strategy: 'enrich_missing',
  })

  // Import job state
  const hasAcknowledgedJobRef = useRef(false)
  const [jobId, setJobId] = useState<string | null>(null)
  const [job, setJob] = useState<ExportImportJob | null>(null)
  const [importing, setImporting] = useState(false)
  const [importError, setImportError] = useState<string | null>(null)
  const [uploadBusy, setUploadBusy] = useState(false)
  const { log, appendLog, clearLog } = useImportJobLog()

  const [fusionSummary, setFusionSummary] = useState<{ jobId: string; count: number } | null>(null)

  const lastModuleRef = useRef<string | null>(null)

  useImportJobPolling(jobId, source.fetchJob, j => {
    setJob(j)

    const current = j.status === 'running' ? j.current_module : null
    if (current && current !== lastModuleRef.current) appendLog(importCurrentModuleLabel(current, t))
    lastModuleRef.current = current

    if (j.status === 'completed') {
      appendLog(t('importsPage.log.completedModules', { count: j.completed_modules }), 'completed')
    }
    if (j.status === 'failed') {
      appendLog(t('importsPage.log.importFailed'), 'error')
      j.errors?.forEach(err =>
        appendLog(t('importsPage.log.errorWithMessage', { message: importJobErrorLabel(err, t) }), 'error'),
      )
    }
  })

  useImportJobReconnect({
    storageKey: STORAGE_KEY,
    hasAcknowledgedJobRef,
    fetchJob: source.fetchJob,
    onReconnect: savedId => {
      setJobId(savedId)
      setPhase('import')
      setImporting(true)
      setImportError(null)
      lastModuleRef.current = null
      appendLog(t('importsPage.log.reconnecting'))
    },
  })

  useImportJobCompletion(job, setImporting)

  // A completion lookup belongs only to the job that initiated it.
  useEffect(() => {
    if (job?.status !== 'completed') return
    const lifetime = new AbortController()
    getFusionQueue(5, lifetime.signal)
      .then(resp => {
        if (!lifetime.signal.aborted) setFusionSummary({ jobId: job.id, count: resp.items.length })
      })
      .catch(() => {
        if (!lifetime.signal.aborted) setFusionSummary(null)
      })
    return () => lifetime.abort()
  }, [job])

  function reportScanError(error: unknown) {
    const reason = importRequestReason(error)
    setScanError(importReasonLabel(reason, t))
    setLanguageRejected(platform === 'strava' && reason === 'unsupported export language')
  }

  async function handleAnalyse() {
    const path = sourcePath.trim()
    if (!path) return
    setScanning(true)
    setScanError(null)
    setScanResult(null)
    try {
      const result = await source.scan(path)
      setScanResult(result)
      // Phase stays "scan"; the user reviews results and continues explicitly.
    } catch (e) {
      reportScanError(e)
    } finally {
      setScanning(false)
    }
  }

  async function handleZIPUpload(file: File) {
    setUploadStatus('uploading')
    setScanError(null)
    setScanResult(null)
    clearLog()

    try {
      const { source_path, scan_result } = await source.uploadZip(file, () => setUploadStatus('scanning'))
      setSourcePath(source_path)
      setScanResult(scan_result)
      const cats = Object.entries(scan_result)
        .filter(([, stats]) => stats !== undefined)
        .map(([cat]) => cat)
      setImportOptions(prev => ({ ...prev, categories: cats }))
      setPhase('config')
    } catch (e) {
      reportScanError(e)
    } finally {
      setUploadStatus('idle')
    }
  }

  async function handleStartImport() {
    const categoriesToImport = importOptions.categories ?? []

    setPhase('import')
    setImporting(true)
    setImportError(null)
    setUploadBusy(false)
    setJob(null)
    setJobId(null)
    clearLog()
    setFusionSummary(null)
    lastModuleRef.current = null

    try {
      // Derive module names from scanResult — avoids a redundant detectFn call
      // (which could fail if a temp dir was cleaned up between scan and start).
      const modulesToRun = scanResult
        ? Object.entries(scanResult)
            .filter(
              ([cat, stats]) =>
                stats !== undefined && (categoriesToImport.length === 0 || categoriesToImport.includes(cat)),
            )
            .map(([cat]) => cat)
        : categoriesToImport

      const options = { ...importOptions }
      if (!modulesToRun.includes('activities')) {
        delete options.date_from
        delete options.date_to
      }
      const id = await source.start(sourcePath.trim(), modulesToRun, options)
      if (typeof id !== 'string' || id.trim().length === 0) throw new Error(t('importsPage.log.importFailed'))

      hasAcknowledgedJobRef.current = true
      saveImportJob(STORAGE_KEY, id)
      lastModuleRef.current = null
      setJob(null)
      setJobId(id)
      setImporting(true)
      clearLog()
      appendLog(t('importsPage.status.running'))

      // Refresh the active-job indicator immediately.
      queryClient.invalidateQueries({ queryKey: ['active-jobs'] })
    } catch (e) {
      setImportError(importReasonLabel(importRequestReason(e), t))
      setUploadBusy(isImportUploadBusy(e))
      setImporting(false)
      // Stay on import phase so the error is visible — do NOT go back to config silently
    }
  }

  return (
    <div className="space-y-6">
      {/* Hidden file input for ZIP upload */}
      <input
        ref={fileInputRef}
        type="file"
        accept=".zip,application/zip,application/x-zip-compressed"
        className="hidden"
        onChange={e => {
          const file = e.target.files?.[0]
          if (file) handleZIPUpload(file)
          // Reset so same file can be re-selected
          e.target.value = ''
        }}
      />

      {/* Source section */}
      {capsLoading ? (
        <section className="border border-neutral-200 dark:border-neutral-800 rounded-xl p-6">
          <div className="animate-pulse space-y-3">
            <div className="h-5 bg-neutral-200 dark:bg-neutral-700 rounded w-48" />
            <div className="h-4 bg-neutral-200 dark:bg-neutral-700 rounded w-3/4" />
            <div className="h-10 bg-neutral-200 dark:bg-neutral-700 rounded" />
          </div>
        </section>
      ) : (
        <section className="border border-neutral-200 dark:border-neutral-800 rounded-xl p-6 space-y-4">
          <div>
            <h2 className="text-lg font-medium text-neutral-900 dark:text-neutral-100">
              {pathImportEnabled ? t(labels.title) : t('importsPage.uploadExport')}
            </h2>
            <p className="text-sm text-neutral-500 dark:text-neutral-400 mt-1">
              {pathImportEnabled ? t(labels.hint) : t('importsPage.uploadExportHint')}
            </p>
          </div>

          {platform === 'strava' && phase === 'scan' && !scanResult && <StravaLanguageNotice />}

          {/* Path input — only shown when server has IMPORT_ALLOWED_DIRS configured */}
          {pathImportEnabled && (
            <input
              type="text"
              value={sourcePath}
              onChange={e => {
                setSourcePath(e.target.value)
                if (phase !== 'scan') {
                  setPhase('scan')
                  setScanResult(null)
                  setScanError(null)
                }
              }}
              placeholder={t(labels.placeholder)}
              disabled={(phase === 'import' && importing) || uploadStatus !== 'idle'}
              className="w-full rounded-lg border border-neutral-300 dark:border-neutral-700 bg-white dark:bg-neutral-900 px-3 py-2 text-sm text-neutral-900 dark:text-neutral-100 placeholder-neutral-400 focus:outline-none focus:ring-2 focus:ring-accent-DEFAULT disabled:opacity-50 disabled:cursor-not-allowed"
            />
          )}

          {/* Action buttons — only in scan phase before results are shown */}
          {phase === 'scan' && uploadStatus === 'idle' && !scanResult && (
            <div className="flex flex-col items-stretch gap-3">
              {pathImportEnabled && (
                <>
                  <button
                    onClick={handleAnalyse}
                    disabled={scanning || !sourcePath.trim()}
                    className="flex items-center justify-center gap-2 px-4 py-2 rounded-lg text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 disabled:opacity-50 disabled:cursor-not-allowed cursor-pointer transition-colors"
                  >
                    {scanning ? (
                      <>
                        <svg className="w-4 h-4 animate-spin shrink-0" fill="none" viewBox="0 0 24 24">
                          <circle className="opacity-25" cx="12" cy="12" r="10" stroke="currentColor" strokeWidth="4" />
                          <path className="opacity-75" fill="currentColor" d="M4 12a8 8 0 018-8v8H4z" />
                        </svg>
                        {t('importsPage.analyzing')}
                      </>
                    ) : (
                      t('importsPage.analyze')
                    )}
                  </button>
                  {scanError && <p className="text-sm text-red-600 dark:text-red-400">{scanError}</p>}
                  <div className="flex items-center gap-3">
                    <div className="flex-1 h-px bg-neutral-200 dark:bg-neutral-700" />
                    <span className="text-xs text-neutral-400">{t('importsPage.orUploadZip')}</span>
                    <div className="flex-1 h-px bg-neutral-200 dark:bg-neutral-700" />
                  </div>
                </>
              )}
              {scanError && !pathImportEnabled && <p className="text-sm text-red-600 dark:text-red-400">{scanError}</p>}
              <button
                onClick={() => fileInputRef.current?.click()}
                className="cursor-pointer flex items-center justify-center gap-2 px-4 py-2 rounded-lg text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 transition-colors"
              >
                <svg className="w-4 h-4 shrink-0" fill="none" viewBox="0 0 24 24" stroke="currentColor" strokeWidth="2">
                  <path
                    strokeLinecap="round"
                    strokeLinejoin="round"
                    d="M4 16v1a2 2 0 002 2h12a2 2 0 002-2v-1M12 12V4m0 0l-3 3m3-3l3 3"
                  />
                </svg>
                {t('importsPage.uploadZip')}
              </button>
            </div>
          )}

          {/* Upload / scan in progress indicator */}
          {uploadStatus !== 'idle' && (
            <div className="flex items-center gap-2 text-sm text-neutral-500 dark:text-neutral-400">
              <svg className="w-4 h-4 animate-spin shrink-0" fill="none" viewBox="0 0 24 24">
                <circle className="opacity-25" cx="12" cy="12" r="10" stroke="currentColor" strokeWidth="4" />
                <path className="opacity-75" fill="currentColor" d="M4 12a8 8 0 018-8v8H4z" />
              </svg>
              {uploadStatus === 'uploading' ? t('importsPage.uploadingZip') : t('importsPage.scanning')}
            </div>
          )}
        </section>
      )}

      {/* Wizard panel */}
      <section className="border border-neutral-200 dark:border-neutral-800 rounded-xl p-6">
        <StepIndicator phase={phase} />

        {phase === 'scan' && !scanning && scanResult && (
          <ScanResultsView
            result={scanResult}
            onContinue={result => {
              const cats = Object.entries(result)
                .filter(([, stats]) => stats !== undefined)
                .map(([cat]) => cat)
              setImportOptions(prev => ({ ...prev, categories: cats }))
              setPhase('config')
            }}
          />
        )}

        {phase === 'scan' && scanning && (
          <p className="text-sm text-neutral-500 dark:text-neutral-400">{t('importsPage.analyzing')}</p>
        )}

        {phase === 'config' && scanResult && (
          <ConfigPhase
            platform={platform}
            scanResult={scanResult}
            options={importOptions}
            onChange={setImportOptions}
            onStart={handleStartImport}
          />
        )}

        {phase === 'import' && (
          <ExportImportProgress
            jobId={jobId}
            job={job}
            importing={importing}
            importError={importError}
            log={log}
            fusionCount={job?.status === 'completed' && fusionSummary?.jobId === job.id ? fusionSummary.count : null}
          />
        )}

        {phase === 'import' && importError && uploadBusy && (
          <button
            onClick={handleStartImport}
            disabled={importing}
            className="cursor-pointer mt-4 px-3 py-1.5 rounded-lg text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 disabled:opacity-50 disabled:cursor-not-allowed transition-colors"
          >
            {t('common.retry')}
          </button>
        )}

        {/* Back navigation */}
        {phase === 'config' && (
          <button
            onClick={() => {
              setPhase('scan')
              setScanResult(null)
              setScanError(null)
              setScanning(false)
            }}
            className="cursor-pointer mt-4 text-xs text-neutral-400 hover:text-neutral-600 dark:hover:text-neutral-300 transition-colors"
          >
            {t('importsPage.backToAnalysis')}
          </button>
        )}
        {phase === 'import' && (importError || job?.status === 'completed' || job?.status === 'failed') && (
          <button
            onClick={() => {
              setPhase('scan')
              setScanResult(null)
              setScanError(null)
              setJob(null)
              setJobId(null)
              setImportError(null)
              if (importError) setSourcePath('')
              clearLog()
              setImportOptions({ conflict_strategy: 'enrich_missing' })
            }}
            className="cursor-pointer mt-4 text-xs text-neutral-400 hover:text-neutral-600 dark:hover:text-neutral-300 transition-colors"
          >
            {t('importsPage.startNewImport')}
          </button>
        )}
      </section>

      {languageRejected && <StravaLanguageModal onClose={() => setLanguageRejected(false)} />}
    </div>
  )
}
