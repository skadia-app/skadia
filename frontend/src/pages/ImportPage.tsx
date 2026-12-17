import { useState, useEffect, useRef, Suspense, lazy } from 'react'
import { useSearchParams } from 'react-router-dom'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { apiClient, apiUploadWithProgress } from '@/api/client'
import type { ScanResult, ImportOptions, ConflictStrategy } from '@/api/importWizard'
import { fetchImportQueueCount } from '@/api/importQueue'
import { getCapabilities } from '@/api/routes'
import {
  komootLogin,
  komootScan,
  komootStartImport,
  komootCredentialsStatus,
  komootDeleteCredentials,
  getKomootImportJob,
  type KomootScanResult,
  type KomootJob,
} from '@/api/komoot'
import { isImportJobTerminal, useImportJobPolling } from '@/hooks/useImportJobPolling'
import { FALLBACK_LANGUAGE } from '@/i18n/languages'

import { ExportImportPanel } from './import/ExportImportPanel'
import type { ImportJob, LogEntry } from './import/ExportImportProgress'
import { removeSavedImportJob, saveImportJob } from './import/importJobStorage'
import {
  formatTimestamp,
  importConflictStrategyOptions,
  importJobStatusLabel,
  komootAvailabilityText,
  komootCompletionLog,
  komootPhaseLabel,
  komootProgressLabel,
  komootSelectionUnit,
  type KomootImportSelection,
} from './import/importLabels'

export {
  importCategoryLabel,
  importConflictStrategyOptions,
  importCurrentModuleLabel,
  importFoundLabel,
  importJobStatusLabel,
  komootAvailabilityText,
  komootCompletionLog,
  komootPhaseLabel,
  komootProgressLabel,
  type KomootImportSelection,
} from './import/importLabels'

const ImportQueueTab = lazy(() => import('@/components/ImportQueueTab'))

// ---------------------------------------------------------------------------
// API helpers — Garmin
// ---------------------------------------------------------------------------

async function startGarminImportJob(sourcePath: string, modules: string[], options: ImportOptions): Promise<string> {
  const res = await apiClient<{ job_id: string }>('/import/garmin/start', {
    method: 'POST',
    body: { source_path: sourcePath, modules, options },
  })
  return res.job_id
}

async function getGarminImportJob(jobId: string, signal: AbortSignal): Promise<ImportJob> {
  return apiClient<ImportJob>(`/import/garmin/jobs/${jobId}`, { signal })
}

async function uploadGarminZIPScan(
  file: File,
  onUploaded?: () => void,
): Promise<{ source_path: string; scan_result: ScanResult }> {
  const fd = new FormData()
  fd.append('file', file)
  return apiUploadWithProgress('/import/garmin/upload-zip-scan', fd, onUploaded)
}

// ---------------------------------------------------------------------------
// API helpers — Strava
// ---------------------------------------------------------------------------

async function startStravaImportJob(sourcePath: string, modules: string[], options: ImportOptions): Promise<string> {
  const res = await apiClient<{ job_id: string }>('/import/strava/start', {
    method: 'POST',
    body: { source_path: sourcePath, modules, options },
  })
  return res.job_id
}

async function getStravaImportJob(jobId: string, signal: AbortSignal): Promise<ImportJob> {
  return apiClient<ImportJob>(`/import/strava/jobs/${jobId}`, { signal })
}

async function uploadStravaZIPScan(
  file: File,
  onUploaded?: () => void,
): Promise<{ source_path: string; scan_result: ScanResult }> {
  const fd = new FormData()
  fd.append('file', file)
  return apiUploadWithProgress('/import/strava/upload-zip-scan', fd, onUploaded)
}

// Max log entries to keep
const MAX_LOG_ENTRIES = 200

// ---------------------------------------------------------------------------
// Default prefill paths
// ---------------------------------------------------------------------------

const DEFAULT_GARMIN_PATH = ''
const DEFAULT_STRAVA_PATH = ''

// ---------------------------------------------------------------------------
// KomootImportPanel — Login → Scan → Config → Import
// ---------------------------------------------------------------------------

type KomootPhase = 'login' | 'scan' | 'config' | 'import'

function KomootImportPanel() {
  const { t, i18n } = useTranslation()
  const queryClient = useQueryClient()
  const STORAGE_KEY = 'skadia-import-job-komoot'

  const [phase, setPhase] = useState<KomootPhase>('login')

  // Login state
  const [email, setEmail] = useState('')
  const [password, setPassword] = useState('')
  const [loginLoading, setLoginLoading] = useState(false)
  const [loginError, setLoginError] = useState<string | null>(null)

  // Scan state
  const [scanResult, setScanResult] = useState<KomootScanResult | null>(null)
  const [scanLoading, setScanLoading] = useState(false)
  const [scanError, setScanError] = useState<string | null>(null)

  // Credential persistence
  const [saveCredentials, setSaveCredentials] = useState(false)
  const [hasStoredCredentials, setHasStoredCredentials] = useState<boolean | null>(null)
  const [storedEmail, setStoredEmail] = useState('')
  const [deletingCredentials, setDeletingCredentials] = useState(false)

  // Track whether credentials were saved during this session (for cleanup on unmount)
  const loggedInThisSessionRef = useRef(false)
  const saveCredentialsRef = useRef(false)
  const importStartedRef = useRef(false)

  // Config state
  const [importRecorded, setImportRecorded] = useState(true)
  const [importPlanned, setImportPlanned] = useState(true)
  const [importPhotos, setImportPhotos] = useState(true)
  const [conflictStrategy, setConflictStrategy] = useState<ConflictStrategy>('enrich_missing')
  const selectionRef = useRef<KomootImportSelection>({ importRecorded: true, importPlanned: true, importPhotos: true })

  // Import state
  const hasAcknowledgedJobRef = useRef(false)
  const [jobId, setJobId] = useState<string | null>(null)
  const [job, setJob] = useState<KomootJob | null>(null)
  const [importing, setImporting] = useState(false)
  const [importError, setImportError] = useState<string | null>(null)
  const [log, setLog] = useState<LogEntry[]>([])

  const logEndRef = useRef<HTMLDivElement | null>(null)
  const lastPhaseRef = useRef<string | null>(null)
  const lastProgressRef = useRef<number>(-1)

  function appendLog(message: string, kind: LogEntry['kind'] = 'info') {
    setLog(prev => {
      const next = [...prev, { timestamp: new Date(), message, kind }]
      if (next.length > MAX_LOG_ENTRIES) return next.slice(next.length - MAX_LOG_ENTRIES)
      return next
    })
  }

  useImportJobPolling(jobId, getKomootImportJob, j => {
    setJob(j)

    if (j.phase && j.phase !== lastPhaseRef.current) {
      lastPhaseRef.current = j.phase
      appendLog(t('importsPage.komoot.log.phase', { phase: komootPhaseLabel(j.phase, t) }))
    }

    const cur = j.progress_current ?? 0
    const total = j.progress_total ?? 0
    if (j.phase === 'import' && total > 0 && cur !== lastProgressRef.current) {
      lastProgressRef.current = cur
      appendLog(komootProgressLabel(cur, total, selectionRef.current, t))
    }

    if (j.status === 'completed') {
      appendLog(komootCompletionLog(lastProgressRef.current, selectionRef.current, t), 'completed')
    }
    if (j.status === 'failed') {
      appendLog(t('importsPage.log.importFailed'), 'error')
    }
  })

  // Keep refs in sync for cleanup effect
  useEffect(() => {
    saveCredentialsRef.current = saveCredentials
  }, [saveCredentials])
  useEffect(() => {
    selectionRef.current = { importRecorded, importPlanned, importPhotos }
  }, [importRecorded, importPlanned, importPhotos])

  // Check if stored credentials exist
  useEffect(() => {
    komootCredentialsStatus()
      .then(res => {
        setHasStoredCredentials(res.has_credentials)
        if (res.email) setStoredEmail(res.email)
      })
      .catch(() => setHasStoredCredentials(false))
  }, [])

  // Cleanup: delete temp credentials on unmount if user logged in but didn't persist
  useEffect(() => {
    return () => {
      if (loggedInThisSessionRef.current && !saveCredentialsRef.current && !importStartedRef.current) {
        komootDeleteCredentials().catch(() => {})
      }
    }
  }, [])

  // Reconnect: stored running job
  useEffect(() => {
    const saved = localStorage.getItem(STORAGE_KEY)
    if (!saved) return
    const lifetime = new AbortController()
    const stillRestoring = () =>
      !lifetime.signal.aborted && !hasAcknowledgedJobRef.current && localStorage.getItem(STORAGE_KEY) === saved
    ;(async () => {
      try {
        const { jobId: savedId, selection } = JSON.parse(saved) as { jobId: string; selection?: KomootImportSelection }
        if (!savedId) {
          localStorage.removeItem(STORAGE_KEY)
          return
        }
        const j = await getKomootImportJob(savedId, lifetime.signal)
        if (!stillRestoring()) return
        if (isImportJobTerminal(j.status)) {
          localStorage.removeItem(STORAGE_KEY)
          return
        }
        if (selection) {
          selectionRef.current = selection
          setImportRecorded(selection.importRecorded)
          setImportPlanned(selection.importPlanned)
          setImportPhotos(selection.importPhotos)
        }
        setJobId(savedId)
        setPhase('import')
        setImporting(true)
        setImportError(null)
        lastPhaseRef.current = null
        lastProgressRef.current = -1
        appendLog(t('importsPage.log.reconnecting'))
      } catch {
        if (stillRestoring()) localStorage.removeItem(STORAGE_KEY)
      }
    })()
    return () => {
      lifetime.abort()
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])

  useEffect(() => {
    logEndRef.current?.scrollIntoView({ behavior: 'smooth' })
  }, [log])

  useEffect(() => {
    if (job && isImportJobTerminal(job.status)) {
      setImporting(false)
      removeSavedImportJob(STORAGE_KEY, job.id)
    }
  }, [job])

  async function handleLogin() {
    if (!email.trim() || !password) return
    setLoginLoading(true)
    setLoginError(null)
    try {
      const res = await komootLogin(email.trim(), password, saveCredentials)
      if (res.status !== 'ok') {
        setLoginError(res.error ?? t('importsPage.komoot.invalidCredentials'))
        return
      }
      loggedInThisSessionRef.current = true
      if (res.scan) {
        setScanResult(res.scan)
        setPhase('config')
      } else {
        setPhase('scan')
        await handleScan()
      }
    } catch (e) {
      setLoginError(e instanceof Error ? e.message : String(e))
    } finally {
      setLoginLoading(false)
    }
  }

  async function handleScan() {
    setScanLoading(true)
    setScanError(null)
    try {
      const result = await komootScan()
      if (!result.has_credentials) {
        setPhase('login')
        setScanError(t('importsPage.komoot.missingStoredCredentials'))
        return
      }
      setSaveCredentials(true) // Credentials exist in DB, so treat this as "save" mode.
      setScanResult(result)
      setPhase('config')
    } catch (e) {
      setScanError(e instanceof Error ? e.message : String(e))
    } finally {
      setScanLoading(false)
    }
  }

  async function handleDeleteCredentials() {
    setDeletingCredentials(true)
    try {
      await komootDeleteCredentials()
      setHasStoredCredentials(false)
      setStoredEmail('')
    } catch {
      // ignore — user can retry
    } finally {
      setDeletingCredentials(false)
    }
  }

  async function handleStartImport() {
    const selection = { importRecorded, importPlanned, importPhotos }
    setPhase('import')
    setImporting(true)
    setImportError(null)
    setJob(null)
    setJobId(null)
    setLog([])
    lastPhaseRef.current = null
    importStartedRef.current = true

    try {
      const id = await komootStartImport({
        import_recorded: importRecorded,
        import_planned: importPlanned,
        import_photos: importPhotos,
        options: { conflict_strategy: conflictStrategy },
        delete_credentials_after: !saveCredentials,
      })
      if (typeof id !== 'string' || id.trim().length === 0) throw new Error(t('importsPage.log.importFailed'))

      hasAcknowledgedJobRef.current = true
      saveImportJob(STORAGE_KEY, id, selection)
      // A reconnect may have restored older options while the new job was starting.
      selectionRef.current = selection
      setImportRecorded(selection.importRecorded)
      setImportPlanned(selection.importPlanned)
      setImportPhotos(selection.importPhotos)
      lastPhaseRef.current = null
      setJob(null)
      setJobId(id)
      setImporting(true)
      setLog([])
      appendLog(t('importsPage.log.jobStarted', { id: id.slice(0, 8) }))
      queryClient.invalidateQueries({ queryKey: ['active-jobs'] })
    } catch (e) {
      setImportError(e instanceof Error ? e.message : String(e))
      setImporting(false)
    }
  }

  const progress =
    job && job.progress_total && job.progress_total > 0 && job.progress_current != null
      ? Math.round((job.progress_current / job.progress_total) * 100)
      : 0
  const currentKomootSelection = { importRecorded, importPlanned, importPhotos }
  const komootUnit = komootSelectionUnit(currentKomootSelection, t)
  return (
    <div className="space-y-6">
      {/* Step indicator */}
      <section className="border border-neutral-200 dark:border-neutral-800 rounded-xl p-6">
        {/* Progress steps */}
        <div className="flex items-center gap-0 mb-6">
          {(['login', 'config', 'import'] as const).map((step, idx) => {
            const labels = {
              login: t('importsPage.komoot.phases.login'),
              config: t('importsPage.komoot.phases.config'),
              import: t('importsPage.steps.import'),
            }
            const currentIdx = ['login', 'config', 'import'].indexOf(phase === 'scan' ? 'login' : phase)
            const isActive = step === (phase === 'scan' ? 'login' : phase)
            const isDone = idx < currentIdx
            return (
              <div key={step} className="flex items-center flex-1 last:flex-none">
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
                      idx + 1
                    )}
                  </div>
                  <span
                    className={`text-sm font-medium whitespace-nowrap ${isActive ? 'text-neutral-900 dark:text-neutral-100' : isDone ? 'text-neutral-600 dark:text-neutral-400' : 'text-neutral-400 dark:text-neutral-500'}`}
                  >
                    {labels[step]}
                  </span>
                </div>
                {idx < 2 && (
                  <div
                    className={`flex-1 h-px mx-3 transition-colors ${isDone ? 'bg-green-400' : 'bg-neutral-200 dark:bg-neutral-700'}`}
                  />
                )}
              </div>
            )
          })}
        </div>

        {/* Phase: Login */}
        {(phase === 'login' || phase === 'scan') && (
          <div className="space-y-4">
            <p className="text-sm text-neutral-500 dark:text-neutral-400">{t('importsPage.komoot.loginDescription')}</p>
            <div className="space-y-3 max-w-sm">
              <div>
                <label className="block text-sm font-medium text-neutral-700 dark:text-neutral-300 mb-1">
                  {t('importsPage.komoot.email')}
                </label>
                <input
                  type="email"
                  value={email}
                  onChange={e => setEmail(e.target.value)}
                  placeholder={t('importsPage.komoot.emailPlaceholder')}
                  disabled={loginLoading || scanLoading}
                  className="w-full rounded-lg border border-neutral-300 dark:border-neutral-700 bg-white dark:bg-neutral-900 px-3 py-2 text-sm text-neutral-900 dark:text-neutral-100 placeholder-neutral-400 focus:outline-none focus:ring-2 focus:ring-accent-DEFAULT disabled:opacity-50 disabled:cursor-not-allowed"
                />
              </div>
              <div>
                <label className="block text-sm font-medium text-neutral-700 dark:text-neutral-300 mb-1">
                  {t('importsPage.komoot.password')}
                </label>
                <input
                  type="password"
                  value={password}
                  onChange={e => setPassword(e.target.value)}
                  onKeyDown={e => {
                    if (e.key === 'Enter') handleLogin()
                  }}
                  disabled={loginLoading || scanLoading}
                  className="w-full rounded-lg border border-neutral-300 dark:border-neutral-700 bg-white dark:bg-neutral-900 px-3 py-2 text-sm text-neutral-900 dark:text-neutral-100 placeholder-neutral-400 focus:outline-none focus:ring-2 focus:ring-accent-DEFAULT disabled:opacity-50 disabled:cursor-not-allowed"
                />
              </div>
              <label className="flex items-start gap-2.5 cursor-pointer">
                <input
                  type="checkbox"
                  checked={saveCredentials}
                  onChange={e => setSaveCredentials(e.target.checked)}
                  disabled={loginLoading || scanLoading}
                  className="mt-0.5 w-4 h-4 accent-accent-DEFAULT"
                />
                <div>
                  <span className="text-sm text-neutral-700 dark:text-neutral-300">
                    {t('importsPage.komoot.saveCredentials')}
                  </span>
                  <p className="text-xs text-neutral-400 dark:text-neutral-500 mt-0.5">
                    {saveCredentials
                      ? t('importsPage.komoot.saveCredentialsOn')
                      : t('importsPage.komoot.saveCredentialsOff')}
                  </p>
                </div>
              </label>
            </div>
            {loginError && <p className="text-sm text-red-600 dark:text-red-400">{loginError}</p>}
            {scanError && <p className="text-sm text-red-600 dark:text-red-400">{scanError}</p>}
            <div className="flex flex-wrap items-center gap-3">
              <button
                onClick={handleLogin}
                disabled={loginLoading || !email.trim() || !password}
                className="flex items-center gap-2 px-4 py-2 rounded-lg text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 disabled:opacity-50 disabled:cursor-not-allowed cursor-pointer transition-colors"
              >
                {loginLoading ? (
                  <>
                    <svg className="w-4 h-4 animate-spin shrink-0" fill="none" viewBox="0 0 24 24">
                      <circle className="opacity-25" cx="12" cy="12" r="10" stroke="currentColor" strokeWidth="4" />
                      <path className="opacity-75" fill="currentColor" d="M4 12a8 8 0 018-8v8H4z" />
                    </svg>
                    {t('importsPage.komoot.connecting')}
                  </>
                ) : (
                  t('importsPage.komoot.loginAndScan')
                )}
              </button>
              {hasStoredCredentials && (
                <button
                  onClick={handleScan}
                  disabled={scanLoading || loginLoading}
                  className="px-4 py-2 rounded-lg text-sm font-medium border border-neutral-300 dark:border-neutral-600 text-neutral-700 dark:text-neutral-300 hover:bg-neutral-50 dark:hover:bg-neutral-800 disabled:opacity-50 disabled:cursor-not-allowed cursor-pointer transition-colors"
                >
                  {scanLoading ? t('importsPage.komoot.scanning') : t('importsPage.komoot.useStoredCredentials')}
                </button>
              )}
            </div>
            {hasStoredCredentials && (
              <div className="flex items-center gap-2 mt-1">
                <p className="text-xs text-neutral-400 dark:text-neutral-500">
                  {t('importsPage.komoot.storedCredentials')}{' '}
                  <span className="font-medium text-neutral-500 dark:text-neutral-400">{storedEmail}</span>
                </p>
                <button
                  onClick={handleDeleteCredentials}
                  disabled={deletingCredentials}
                  className="text-xs text-red-500 hover:text-red-600 dark:text-red-400 dark:hover:text-red-300 disabled:opacity-50 disabled:cursor-not-allowed cursor-pointer transition-colors"
                >
                  {deletingCredentials ? t('importsPage.komoot.deleting') : t('importsPage.komoot.delete')}
                </button>
              </div>
            )}
          </div>
        )}

        {/* Phase: Config */}
        {phase === 'config' && scanResult && (
          <div className="space-y-5">
            {/* Scan summary */}
            <div className="grid grid-cols-3 gap-3">
              {[
                { label: t('importsPage.komoot.summary.recordedTours'), value: scanResult.recorded_count, new_: null },
                { label: t('importsPage.komoot.summary.plannedRoutes'), value: scanResult.planned_count, new_: null },
                { label: t('importsPage.komoot.summary.newItems'), value: scanResult.new_count, new_: null },
              ].map(item => (
                <div key={item.label} className="rounded-xl border border-neutral-200 dark:border-neutral-800 p-3">
                  <div className="text-lg font-semibold tabular-nums">{item.value}</div>
                  <div className="text-xs text-neutral-500 mt-0.5">{item.label}</div>
                </div>
              ))}
            </div>

            {/* Import options */}
            <div className="space-y-2">
              <h3 className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
                {t('importsPage.komoot.whatToImport')}
              </h3>
              <label className="flex items-center gap-3 cursor-pointer">
                <input
                  type="checkbox"
                  checked={importRecorded}
                  onChange={e => setImportRecorded(e.target.checked)}
                  className="w-4 h-4 accent-accent-DEFAULT"
                />
                <span className="text-sm">{t('importsPage.komoot.recordedActivities')}</span>
                <span className="text-xs text-neutral-400">
                  {t('importsPage.komoot.tourCount', { count: scanResult.recorded_count })}
                </span>
              </label>
              <label className="flex items-center gap-3 cursor-pointer">
                <input
                  type="checkbox"
                  checked={importPlanned}
                  onChange={e => setImportPlanned(e.target.checked)}
                  className="w-4 h-4 accent-accent-DEFAULT"
                />
                <span className="text-sm">{t('importsPage.komoot.plannedRoutes')}</span>
                <span className="text-xs text-neutral-400">
                  {t('importsPage.komoot.tourCount', { count: scanResult.planned_count })}
                </span>
              </label>
              <label className="flex items-center gap-3 cursor-pointer">
                <input
                  type="checkbox"
                  checked={importPhotos}
                  onChange={e => setImportPhotos(e.target.checked)}
                  className="w-4 h-4 accent-accent-DEFAULT"
                  disabled={!importRecorded}
                />
                <span className={`text-sm ${!importRecorded ? 'text-neutral-400' : ''}`}>
                  {t('importsPage.komoot.importPhotos')}
                </span>
              </label>
              {importPhotos && importRecorded && (
                <p className="text-xs text-neutral-400 pl-7">{t('importsPage.komoot.photoCountHint')}</p>
              )}
            </div>

            {/* Conflict strategy */}
            <div className="space-y-2">
              <h3 className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
                {t('importsPage.conflict.title')}
              </h3>
              {importConflictStrategyOptions(t).map(opt => (
                <label key={opt.value} className="flex gap-3 cursor-pointer">
                  <input
                    type="radio"
                    name="komoot-strategy"
                    value={opt.value}
                    checked={conflictStrategy === opt.value}
                    onChange={() => setConflictStrategy(opt.value)}
                    className="mt-0.5 accent-accent-DEFAULT"
                  />
                  <div>
                    <div className="text-sm font-medium">{opt.label}</div>
                    <div className="text-xs text-neutral-500">
                      {opt.value === 'enrich_missing' ? t('importsPage.komoot.conflictKomootDesc') : opt.desc}
                    </div>
                  </div>
                </label>
              ))}
            </div>

            <button
              onClick={handleStartImport}
              disabled={!importRecorded && !importPlanned}
              className="px-4 py-2 rounded-lg text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 disabled:opacity-50 disabled:cursor-not-allowed cursor-pointer transition-colors"
            >
              {t('importsPage.startImport')}
            </button>

            <button
              onClick={() => {
                setPhase('login')
                setScanResult(null)
                setLoginError(null)
                setScanError(null)
              }}
              className="cursor-pointer block mt-2 text-xs text-neutral-400 hover:text-neutral-600 dark:hover:text-neutral-300 transition-colors"
            >
              {t('importsPage.komoot.loginAgain')}
            </button>
          </div>
        )}

        {/* Phase: Import */}
        {phase === 'import' && (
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
                    {job?.progress_total &&
                      job.progress_total > 0 &&
                      t('importsPage.komoot.progress', {
                        current: job.progress_current ?? 0,
                        total: job.progress_total,
                        unit: komootUnit.plural,
                        progress,
                      })}
                  </span>
                </div>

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
                          : job?.status === 'running' && (!job.progress_total || job.progress_total === 0)
                            ? '10%'
                            : `${progress}%`,
                    }}
                  />
                </div>

                {job?.status === 'running' && job.phase && (
                  <p className="text-xs text-neutral-500 dark:text-neutral-400 font-mono truncate">
                    {t('importsPage.komoot.log.phase', { phase: komootPhaseLabel(job.phase, t) })}
                  </p>
                )}

                {log.length > 0 && (
                  <div
                    className="rounded-lg bg-neutral-900 border border-neutral-800 p-3 h-40 overflow-y-auto font-mono text-xs leading-relaxed"
                    aria-label={t('importsPage.log.label')}
                  >
                    {log.map((entry, i) => (
                      <div key={i} className="flex gap-3">
                        <span className="shrink-0 text-neutral-500 select-none">
                          {formatTimestamp(
                            entry.timestamp,
                            i18n.resolvedLanguage ?? i18n.language ?? FALLBACK_LANGUAGE,
                          )}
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

                {job?.status === 'completed' && (
                  <div className="rounded-lg bg-green-50 dark:bg-green-900/20 border border-green-200 dark:border-green-800 p-3">
                    <p className="text-sm font-medium text-green-800 dark:text-green-300">
                      {t('importsPage.komoot.importCompleted')}
                    </p>
                    <p className="text-xs text-green-700 dark:text-green-400 mt-1">
                      {komootAvailabilityText(currentKomootSelection, t)}
                    </p>
                    {!saveCredentials && (
                      <p className="text-xs text-green-700 dark:text-green-400 mt-1">
                        {t('importsPage.komoot.credentialsDeleted')}
                      </p>
                    )}
                  </div>
                )}

                {job?.status === 'failed' && (
                  <div className="rounded-lg bg-red-50 dark:bg-red-900/20 border border-red-200 dark:border-red-800 p-3">
                    <p className="text-sm font-medium text-red-800 dark:text-red-300">
                      {t('importsPage.summary.failed')}
                    </p>
                  </div>
                )}
              </div>
            )}

            {job && (job.status === 'completed' || job.status === 'failed') && (
              <button
                onClick={() => {
                  setPhase('login')
                  setScanResult(null)
                  setJob(null)
                  setJobId(null)
                  setLog([])
                }}
                className="cursor-pointer text-xs text-neutral-400 hover:text-neutral-600 dark:hover:text-neutral-300 transition-colors"
              >
                {t('importsPage.startNewImport')}
              </button>
            )}
          </div>
        )}
      </section>
    </div>
  )
}

// ---------------------------------------------------------------------------
// Main page with tabs
// ---------------------------------------------------------------------------

export type ImportSource = 'garmin' | 'strava' | 'komoot'
type TabId = ImportSource | 'queue'

export function ImportSourcePanel({ source }: { source: ImportSource }) {
  const { t } = useTranslation()
  const { data: capabilities, isPending: capsLoading } = useQuery({
    queryKey: ['capabilities'],
    queryFn: getCapabilities,
    staleTime: 30_000,
  })
  const pathImportEnabled = capabilities?.import_path_enabled ?? false

  if (source === 'garmin') {
    return (
      <ExportImportPanel
        platform="garmin"
        defaultPath={DEFAULT_GARMIN_PATH}
        dirLabel={t('importsPage.sources.garmin.dirLabel')}
        dirHint={t('importsPage.sources.garmin.dirHint')}
        dirPlaceholder={t('importsPage.sources.garmin.dirPlaceholder')}
        startFn={startGarminImportJob}
        pollFn={getGarminImportJob}
        scanZipFn={uploadGarminZIPScan}
        pathImportEnabled={pathImportEnabled}
        capsLoading={capsLoading}
      />
    )
  }

  if (source === 'strava') {
    return (
      <ExportImportPanel
        platform="strava"
        defaultPath={DEFAULT_STRAVA_PATH}
        dirLabel={t('importsPage.sources.strava.dirLabel')}
        dirHint={t('importsPage.sources.strava.dirHint')}
        dirPlaceholder={t('importsPage.sources.strava.dirPlaceholder')}
        startFn={startStravaImportJob}
        pollFn={getStravaImportJob}
        scanZipFn={uploadStravaZIPScan}
        pathImportEnabled={pathImportEnabled}
        capsLoading={capsLoading}
      />
    )
  }

  return <KomootImportPanel />
}

export default function ImportPage() {
  const { t } = useTranslation()
  const [searchParams] = useSearchParams()
  const tabParam = searchParams.get('tab')
  const [activeTab, setActiveTab] = useState<TabId>(
    (['garmin', 'strava', 'komoot', 'queue'].includes(tabParam ?? '') ? tabParam : 'garmin') as TabId,
  )

  // Sync tab when URL query param changes (e.g. from ImportHub navigation)
  useEffect(() => {
    if (tabParam && ['garmin', 'strava', 'komoot', 'queue'].includes(tabParam)) {
      setActiveTab(tabParam as TabId)
    }
  }, [tabParam])

  // Queue count for badge
  const { data: queueCount = 0 } = useQuery({
    queryKey: ['import-queue-count'],
    queryFn: fetchImportQueueCount,
    staleTime: 30_000,
    retry: false,
  })

  return (
    <div className="max-w-3xl mx-auto space-y-8 py-6 px-4">
      <div>
        <h1 className="text-2xl font-semibold text-neutral-900 dark:text-neutral-100">{t('importsPage.title')}</h1>
        <p className="mt-1 text-sm text-neutral-500 dark:text-neutral-400">{t('importsPage.description')}</p>
      </div>

      {/* Tab bar */}
      <div className="flex gap-1 border-b border-neutral-200 dark:border-neutral-800">
        {(['garmin', 'strava', 'komoot', 'queue'] as TabId[]).map(tabId => (
          <button
            key={tabId}
            onClick={() => setActiveTab(tabId)}
            className={`cursor-pointer relative px-4 py-2 text-sm font-medium border-b-2 transition-colors -mb-px ${
              activeTab === tabId
                ? 'border-accent-DEFAULT text-accent-DEFAULT'
                : 'border-transparent text-neutral-500 dark:text-neutral-400 hover:text-neutral-900 dark:hover:text-neutral-100'
            }`}
          >
            {tabId === 'garmin' && 'Garmin'}
            {tabId === 'strava' && 'Strava'}
            {tabId === 'komoot' && 'Komoot'}
            {tabId === 'queue' && (
              <span className="flex items-center gap-1.5">
                {t('importsPage.tabs.queue')}
                {queueCount > 0 && (
                  <span className="inline-flex items-center justify-center w-4 h-4 rounded-full bg-orange-500 text-white text-[10px] font-bold leading-none">
                    {queueCount > 9 ? '9+' : queueCount}
                  </span>
                )}
              </span>
            )}
          </button>
        ))}
      </div>

      {/* Tab content — panels are always mounted to preserve state during tab switches */}
      <div className={activeTab !== 'garmin' ? 'hidden' : ''}>
        <ImportSourcePanel source="garmin" />
      </div>

      <div className={activeTab !== 'strava' ? 'hidden' : ''}>
        <ImportSourcePanel source="strava" />
      </div>

      <div className={activeTab !== 'komoot' ? 'hidden' : ''}>
        <ImportSourcePanel source="komoot" />
      </div>

      {activeTab === 'queue' && (
        <Suspense
          fallback={
            <div className="flex items-center justify-center py-12 text-neutral-400 text-sm">
              {t('importsPage.loading')}
            </div>
          }
        >
          <ImportQueueTab />
        </Suspense>
      )}
    </div>
  )
}
