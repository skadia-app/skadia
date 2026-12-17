import { useState, useEffect, useRef } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import {
  scanGarminExport,
  scanStravaExport,
  getFusionQueue,
  type ScanResult,
  type ImportOptions,
} from '@/api/importWizard'
import { isImportJobTerminal, useImportJobPolling } from '@/hooks/useImportJobPolling'
import { ConfigPhase, ScanResultsView, StepIndicator, type WizardPhase } from './ExportImportPhases'
import { ImportPhase, type ImportJob, type LogEntry } from './ExportImportProgress'
import { removeSavedImportJob, saveImportJob } from './importJobStorage'
import { importCurrentModuleLabel } from './importLabels'

// Max log entries to keep
const MAX_LOG_ENTRIES = 200

interface ExportImportPanelProps {
  platform: 'garmin' | 'strava'
  defaultPath: string
  dirLabel: string
  dirHint: string
  dirPlaceholder: string
  startFn: (path: string, modules: string[], options: ImportOptions) => Promise<string>
  pollFn: (jobId: string, signal: AbortSignal) => Promise<ImportJob>
  scanZipFn: (file: File, onUploaded?: () => void) => Promise<{ source_path: string; scan_result: ScanResult }>
  pathImportEnabled: boolean
  capsLoading: boolean
}

export function ExportImportPanel({
  platform,
  defaultPath,
  dirLabel,
  dirHint,
  dirPlaceholder,
  startFn,
  pollFn,
  scanZipFn,
  pathImportEnabled,
  capsLoading,
}: ExportImportPanelProps) {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const STORAGE_KEY = `skadia-import-job-${platform}`

  const [sourcePath, setSourcePath] = useState(defaultPath)
  const [uploadStatus, setUploadStatus] = useState<'idle' | 'uploading' | 'scanning'>('idle')
  const [scanning, setScanning] = useState(false)
  const [scanError, setScanError] = useState<string | null>(null)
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
  const [job, setJob] = useState<ImportJob | null>(null)
  const [importing, setImporting] = useState(false)
  const [importError, setImportError] = useState<string | null>(null)
  const [log, setLog] = useState<LogEntry[]>([])

  const [fusionCount, setFusionCount] = useState<number | null>(null)

  const logEndRef = useRef<HTMLDivElement | null>(null)
  const lastModuleRef = useRef<string | null>(null)

  useImportJobPolling(jobId, pollFn, j => {
    setJob(j)

    if (j.current_module && j.current_module !== lastModuleRef.current) {
      lastModuleRef.current = j.current_module
      appendLog(importCurrentModuleLabel(j.current_module, t))
    }

    if (j.status === 'completed') {
      appendLog(t('importsPage.log.completedModules', { count: j.completed_modules }), 'completed')
    }
    if (j.status === 'failed') {
      appendLog(t('importsPage.log.importFailed'), 'error')
      j.errors?.forEach(err => appendLog(t('importsPage.log.errorWithMessage', { message: err }), 'error'))
    }
  })

  // Reconnect: restore a running job from localStorage
  // Check job status first; reconnect only when it is still running.
  useEffect(() => {
    const saved = localStorage.getItem(STORAGE_KEY)
    if (!saved) return
    const lifetime = new AbortController()
    const stillRestoring = () =>
      !lifetime.signal.aborted && !hasAcknowledgedJobRef.current && localStorage.getItem(STORAGE_KEY) === saved
    ;(async () => {
      try {
        const { jobId: savedId } = JSON.parse(saved) as { jobId: string }
        if (!savedId) {
          localStorage.removeItem(STORAGE_KEY)
          return
        }

        const j = await pollFn(savedId, lifetime.signal)
        if (!stillRestoring()) return
        if (isImportJobTerminal(j.status)) {
          // Job already finished; clean up localStorage and keep the UI in scan phase.
          localStorage.removeItem(STORAGE_KEY)
          return
        }
        // Job is still running; reconnect.
        setJobId(savedId)
        setPhase('import')
        setImporting(true)
        setImportError(null)
        lastModuleRef.current = null
        appendLog(t('importsPage.log.reconnecting'))
      } catch {
        // Job is no longer in the DB or the network failed; clear localStorage without reconnecting.
        if (stillRestoring()) localStorage.removeItem(STORAGE_KEY)
      }
    })()
    return () => {
      lifetime.abort()
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])

  // Auto-scroll log to bottom
  useEffect(() => {
    logEndRef.current?.scrollIntoView({ behavior: 'smooth' })
  }, [log])

  // Check fusion candidates when the job completes.
  useEffect(() => {
    if (job && isImportJobTerminal(job.status)) {
      setImporting(false)
      removeSavedImportJob(STORAGE_KEY, job.id)

      if (job.status === 'completed') {
        getFusionQueue(5)
          .then(resp => setFusionCount(resp.items.length))
          .catch(() => setFusionCount(null))
      }
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [job])

  function appendLog(message: string, kind: LogEntry['kind'] = 'info') {
    setLog(prev => {
      const next = [...prev, { timestamp: new Date(), message, kind }]
      if (next.length > MAX_LOG_ENTRIES) return next.slice(next.length - MAX_LOG_ENTRIES)
      return next
    })
  }

  async function handleAnalyse() {
    const path = sourcePath.trim()
    if (!path) return
    setScanning(true)
    setScanError(null)
    setScanResult(null)
    try {
      const fn = platform === 'garmin' ? scanGarminExport : scanStravaExport
      const result = await fn(path)
      setScanResult(result)
      // Phase stays "scan"; the user reviews results and continues explicitly.
    } catch (e) {
      setScanError(e instanceof Error ? e.message : String(e))
    } finally {
      setScanning(false)
    }
  }

  async function handleZIPUpload(file: File) {
    setUploadStatus('uploading')
    setScanError(null)
    setScanResult(null)
    setLog([])

    try {
      const { source_path, scan_result } = await scanZipFn(file, () => setUploadStatus('scanning'))
      setSourcePath(source_path)
      setScanResult(scan_result)
      const cats = Object.entries(scan_result)
        .filter(([, stats]) => stats !== undefined)
        .map(([cat]) => cat)
      setImportOptions(prev => ({ ...prev, categories: cats }))
      setPhase('config')
    } catch (e) {
      setScanError(e instanceof Error ? e.message : String(e))
    } finally {
      setUploadStatus('idle')
    }
  }

  async function handleStartImport() {
    const categoriesToImport = importOptions.categories ?? []

    setPhase('import')
    setImporting(true)
    setImportError(null)
    setJob(null)
    setJobId(null)
    setLog([])
    setFusionCount(null)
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

      const id = await startFn(sourcePath.trim(), modulesToRun, importOptions)
      if (typeof id !== 'string' || id.trim().length === 0) throw new Error(t('importsPage.log.importFailed'))

      hasAcknowledgedJobRef.current = true
      saveImportJob(STORAGE_KEY, id)
      lastModuleRef.current = null
      setJob(null)
      setJobId(id)
      setImporting(true)
      setLog([])
      appendLog(t('importsPage.log.jobStarted', { id: id.slice(0, 8) }))

      // Refresh the active-job indicator immediately.
      queryClient.invalidateQueries({ queryKey: ['active-jobs'] })
    } catch (e) {
      setImportError(e instanceof Error ? e.message : String(e))
      setImporting(false)
      // Stay on import phase so the error is visible — do NOT go back to config silently
    }
  }

  const progress = job && job.total_modules > 0 ? Math.round((job.completed_modules / job.total_modules) * 100) : 0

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
              {pathImportEnabled ? dirLabel : t('importsPage.uploadExport')}
            </h2>
            <p className="text-sm text-neutral-500 dark:text-neutral-400 mt-1">
              {pathImportEnabled ? dirHint : t('importsPage.uploadExportHint')}
            </p>
          </div>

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
              placeholder={dirPlaceholder}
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
          <ImportPhase
            jobId={jobId}
            job={job}
            importing={importing}
            importError={importError}
            log={log}
            logEndRef={logEndRef}
            progress={progress}
            fusionCount={fusionCount}
          />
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
        {/* New import button — only after import completes */}
        {phase === 'import' && job && (job.status === 'completed' || job.status === 'failed') && (
          <button
            onClick={() => {
              setPhase('scan')
              setScanResult(null)
              setScanError(null)
              setJob(null)
              setJobId(null)
              setLog([])
              setImportOptions({ conflict_strategy: 'enrich_missing' })
            }}
            className="cursor-pointer mt-4 text-xs text-neutral-400 hover:text-neutral-600 dark:hover:text-neutral-300 transition-colors"
          >
            {t('importsPage.startNewImport')}
          </button>
        )}
      </section>
    </div>
  )
}
