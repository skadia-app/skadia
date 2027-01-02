import { useState, useEffect, useRef } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import type { TFunction } from 'i18next'
import type { ConflictStrategy } from '@/api/importWizard'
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
import { useImportJobPolling } from '@/hooks/useImportJobPolling'
import { isEncryptionMissing } from '@/lib/encryptionMissing'
import { saveImportJob } from './importJobStorage'
import {
  importConflictStrategyOptions,
  komootAvailabilityText,
  komootCompletionLog,
  komootPhaseLabel,
  komootProgressLabel,
  komootSelectionUnit,
  type KomootImportSelection,
} from './importLabels'

import { ImportJobLog, useImportJobLog } from './ImportJobLog'
import { ImportJobProgress } from './ImportJobProgress'
import { ImportResults } from './ImportResults'
import { SkipDeletedOption } from './SkipDeletedOption'
import { useImportJobCompletion, useImportJobReconnect } from './useImportJobLifecycle'

function errorText(error: unknown, t: TFunction): string {
  if (isEncryptionMissing(error)) return t('common.encryptionNotConfigured')
  return error instanceof Error ? error.message : String(error)
}

type KomootPhase = 'login' | 'scan' | 'config' | 'import'

export function KomootImportPanel({ jobId: requestedJobId }: { jobId?: string }) {
  const { t } = useTranslation()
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
  const [includeDeleted, setIncludeDeleted] = useState(false)
  const selectionRef = useRef<KomootImportSelection>({ importRecorded: true, importPlanned: true, importPhotos: true })

  // Import state
  const hasAcknowledgedJobRef = useRef(false)
  const restoredJobIdRef = useRef<string | null>(null)
  const startAttemptRef = useRef(0)
  const [alreadyRunning, setAlreadyRunning] = useState(false)
  const [jobId, setJobId] = useState<string | null>(null)
  const [job, setJob] = useState<KomootJob | null>(null)
  const [importing, setImporting] = useState(false)
  const [importError, setImportError] = useState<string | null>(null)
  const { log, appendLog, clearLog } = useImportJobLog()

  const lastPhaseRef = useRef<string | null>(null)
  const lastProgressRef = useRef<number>(-1)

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
      if (!j.module_results?.length) {
        appendLog(komootCompletionLog(lastProgressRef.current, selectionRef.current, t), 'completed')
      }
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

  useImportJobReconnect({
    storageKey: STORAGE_KEY,
    requestedJobId,
    hasAcknowledgedJobRef,
    fetchJob: getKomootImportJob,
    onStoredSelection: (selection: KomootImportSelection) => {
      selectionRef.current = selection
      setImportRecorded(selection.importRecorded)
      setImportPlanned(selection.importPlanned)
      setImportPhotos(selection.importPhotos)
    },
    onReconnect: savedId => {
      if (savedId !== jobId) {
        setJob(null)
        clearLog()
      }
      restoredJobIdRef.current = savedId
      setAlreadyRunning(false)
      setJobId(savedId)
      setPhase('import')
      setImporting(true)
      setImportError(null)
      lastPhaseRef.current = null
      lastProgressRef.current = -1
      appendLog(t('importsPage.log.reconnecting'))
    },
  })

  useImportJobCompletion(job, setImporting)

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
      setLoginError(errorText(e, t))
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
      // Credentials stored earlier stay stored. A sign-in of this session keeps its choice.
      if (!loggedInThisSessionRef.current) setSaveCredentials(true)
      setScanResult(result)
      setPhase('config')
    } catch (e) {
      setScanError(errorText(e, t))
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
    const attempt = ++startAttemptRef.current
    const selection = { importRecorded, importPlanned, importPhotos }
    restoredJobIdRef.current = null
    setAlreadyRunning(false)
    setPhase('import')
    setImporting(true)
    setImportError(null)
    setJob(null)
    setJobId(null)
    clearLog()
    lastPhaseRef.current = null
    importStartedRef.current = true

    try {
      const response = await komootStartImport({
        import_recorded: importRecorded,
        import_planned: importPlanned,
        import_photos: importPhotos,
        options: { conflict_strategy: conflictStrategy, include_deleted: includeDeleted },
        delete_credentials_after: !saveCredentials,
      })
      if (attempt !== startAttemptRef.current) return
      if (response.status === 'already_running') {
        // A restore may already have followed the job through completion while this start was pending.
        setAlreadyRunning(!restoredJobIdRef.current)
        if (!restoredJobIdRef.current) {
          setImporting(false)
          setPhase('config')
        }
        queryClient.invalidateQueries({ queryKey: ['active-jobs'] })
        return
      }
      const id = response.job_id
      if (typeof id !== 'string' || id.trim().length === 0) throw new Error(t('importsPage.log.importFailed'))

      hasAcknowledgedJobRef.current = true
      restoredJobIdRef.current = null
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
      clearLog()
      appendLog(t('importsPage.log.jobStarted', { id: id.slice(0, 8) }))
      queryClient.invalidateQueries({ queryKey: ['active-jobs'] })
    } catch (e) {
      if (attempt !== startAttemptRef.current) return
      setImportError(errorText(e, t))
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
                    <div className="text-xs text-neutral-500">{opt.desc}</div>
                  </div>
                </label>
              ))}
            </div>

            <SkipDeletedOption includeDeleted={includeDeleted} onChange={setIncludeDeleted} also="routes" />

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
                setAlreadyRunning(false)
              }}
              className="cursor-pointer block mt-2 text-xs text-neutral-400 hover:text-neutral-600 dark:hover:text-neutral-300 transition-colors"
            >
              {t('importsPage.komoot.loginAgain')}
            </button>
          </div>
        )}

        {alreadyRunning && (
          <p role="status" className="text-sm text-neutral-500 dark:text-neutral-400">
            {t('importsPage.komoot.alreadyRunning')}
          </p>
        )}

        {/* Phase: Import */}
        {phase === 'import' && (
          <ImportJobProgress
            jobId={jobId}
            status={job?.status}
            importing={importing}
            importError={importError}
            progress={progress}
            indeterminate={job?.status === 'running' && (!job.progress_total || job.progress_total === 0)}
            progressLabel={
              job?.progress_total &&
              job.progress_total > 0 &&
              t('importsPage.komoot.progress', {
                current: job.progress_current ?? 0,
                total: job.progress_total,
                unit: komootUnit.plural,
                progress,
              })
            }
            currentStep={
              job?.status === 'running' && job.phase
                ? t('importsPage.komoot.log.phase', { phase: komootPhaseLabel(job.phase, t) })
                : null
            }
            footer={
              job &&
              (job.status === 'completed' || job.status === 'failed') && (
                <button
                  onClick={() => {
                    setPhase('login')
                    setScanResult(null)
                    setJob(null)
                    setJobId(null)
                    clearLog()
                  }}
                  className="cursor-pointer text-xs text-neutral-400 hover:text-neutral-600 dark:hover:text-neutral-300 transition-colors"
                >
                  {t('importsPage.startNewImport')}
                </button>
              )
            }
          >
            <ImportJobLog log={log} compact />
            {!!job?.module_results?.length && <ImportResults results={job.module_results} />}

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
                <p className="text-sm font-medium text-red-800 dark:text-red-300">{t('importsPage.summary.failed')}</p>
              </div>
            )}
          </ImportJobProgress>
        )}
      </section>
    </div>
  )
}
