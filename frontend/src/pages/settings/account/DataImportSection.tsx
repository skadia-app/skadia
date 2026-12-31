import { useQueryClient } from '@tanstack/react-query'
import { invalidateImportedSportSettings } from '@/lib/queryKeys'
import { useState, useRef, useEffect } from 'react'
import { useTranslation } from 'react-i18next'
import {
  startDataImport,
  getDataImportStatus,
  createMultipartDataImport,
  uploadMultipartDataImportPart,
  startMultipartDataImport,
  cancelMultipartDataImport,
} from '@/api/auth'
import { SettingsSection as Section } from '@/components/ui/SettingsSection'
import { useToast } from '@/lib/toast'
import { abortableSleep } from './abortableSleep'
import { MultipartFilesPicker, SingleZipPicker } from './BackupImportFilePicker'
import { BackupImportProgress, BackupImportResult } from './BackupImportStatus'
import {
  formatDataImportFailure,
  formatDataImportProgressMessage,
  formatDataImportUploadFailure,
  parseImportResult,
  webImportPartLimitBytes,
  type ImportResult,
  type MultipartManifest,
  type MultipartManifestPart,
} from './backupImport'

type ImportPhase = 'upload' | 'progress' | 'result'
type ImportMode = 'single' | 'multipart'

export default function DataImportSection({
  resolveMultipartParts,
}: {
  resolveMultipartParts: (manifest: MultipartManifest) => MultipartManifestPart[]
}) {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const { addToast } = useToast()
  const [phase, setPhase] = useState<ImportPhase>('upload')
  const [importMode, setImportMode] = useState<ImportMode>('single')
  const [selectedFile, setSelectedFile] = useState<File | null>(null)
  const [singleFileError, setSingleFileError] = useState<string | null>(null)
  const [multipartFiles, setMultipartFiles] = useState<File[]>([])
  const [multipartManifest, setMultipartManifest] = useState<MultipartManifest | null>(null)
  const [multipartParts, setMultipartParts] = useState<MultipartManifestPart[]>([])
  const [multipartError, setMultipartError] = useState<string | null>(null)
  const [activeUploadJobID, setActiveUploadJobIDState] = useState<string | null>(null)
  const [cancellingJobID, setCancellingJobID] = useState<string | null>(null)
  const [uploading, setUploading] = useState(false)
  const [logLines, setLogLines] = useState<string[]>([])
  const [progressCurrent, setProgressCurrent] = useState(0)
  const [progressTotal, setProgressTotal] = useState(0)
  const [result, setResult] = useState<ImportResult | null>(null)
  const [errorsExpanded, setErrorsExpanded] = useState(false)
  const importAbortRef = useRef<AbortController | null>(null)
  const activeUploadRef = useRef<{ id: string; abort: AbortController | null } | null>(null)
  const pendingCancelRef = useRef<object | null>(null)
  const logEndRef = useRef<HTMLDivElement | null>(null)
  const fileInputRef = useRef<HTMLInputElement | null>(null)
  const multipartInputRef = useRef<HTMLInputElement | null>(null)

  useEffect(() => {
    return () => {
      importAbortRef.current?.abort()
      activeUploadRef.current = null
    }
  }, [])

  function setActiveUploadJobID(id: string | null) {
    activeUploadRef.current = id ? { id, abort: importAbortRef.current } : null
    setActiveUploadJobIDState(id)
  }

  // Auto-scroll log to bottom whenever new lines arrive
  useEffect(() => {
    if (typeof logEndRef.current?.scrollIntoView === 'function') {
      logEndRef.current.scrollIntoView({ behavior: 'smooth' })
    }
  }, [logLines])

  async function pollImportJob(jobID: string, abort: AbortController) {
    // Poll every 2 s (max ~30 min = 900 iterations)
    for (let i = 0; i < 900; i++) {
      if (abort.signal.aborted) return
      await abortableSleep(2000, abort.signal)
      const status = await getDataImportStatus(jobID, abort.signal)
      if (abort.signal.aborted) return

      if (status.import_upload?.parts?.length) {
        const received = status.import_upload.parts.filter(part => part.received).length
        const total = status.import_upload.parts.length
        setProgressCurrent(received)
        setProgressTotal(total)
      } else if (status.progress_total && status.progress_total > 0) {
        setProgressCurrent(status.progress_current ?? 0)
        setProgressTotal(status.progress_total)
      }

      const statusMessage = formatDataImportProgressMessage(status, t)
      if (statusMessage) {
        const prefix = status.status === 'running' ? '●' : '✓'
        const line = `${prefix} ${statusMessage}`
        setLogLines(prev => {
          const last = prev[prev.length - 1] ?? ''
          if (last === line) return prev
          if (last.startsWith('●') && line.startsWith('✓')) {
            return [...prev.slice(0, -1), line]
          }
          return [...prev, line]
        })
      }

      // The profile is committed before later import phases can fail.
      if (status.status === 'completed' || status.status === 'failed') {
        invalidateImportedSportSettings(queryClient)
      }
      if (status.status === 'completed') {
        const parsed = parseImportResult(status)
        setResult(parsed)
        setPhase('result')
        addToast({ type: 'success', title: t('account.dataImport.completedTitle') })
        return
      }
      if (status.status === 'failed') {
        const errMsg = formatDataImportFailure(status, t)
        addToast({ type: 'error', title: t('account.dataImport.failedTitle'), message: errMsg, duration: 0 })
        setResult({ imported: 0, skipped: 0, errors: [errMsg] })
        setPhase('result')
        return
      }
    }
    addToast({
      type: 'error',
      title: t('account.dataImport.timeoutTitle'),
      message: t('account.dataImport.timeoutMessage'),
      duration: 0,
    })
    setPhase('upload')
  }

  async function handleImport() {
    if (importMode === 'multipart') {
      await handleMultipartImport()
      return
    }
    if (!selectedFile) return
    importAbortRef.current?.abort()
    const abort = new AbortController()
    importAbortRef.current = abort
    setUploading(true)
    try {
      const { job_id } = await startDataImport(selectedFile)
      if (abort.signal.aborted) return
      setActiveUploadJobID(null)
      addToast({ type: 'info', title: t('account.dataImport.startedTitle') })
      setUploading(false)
      setPhase('progress')
      setLogLines([])
      await pollImportJob(job_id, abort)
    } catch (e) {
      if (abort.signal.aborted || (e instanceof DOMException && e.name === 'AbortError')) return
      addToast({
        type: 'error',
        title: t('account.dataImport.failedTitle'),
        message: formatDataImportUploadFailure(e, t),
        duration: 0,
      })
      setPhase('upload')
    } finally {
      if (importAbortRef.current === abort) {
        if (!abort.signal.aborted) setUploading(false)
        importAbortRef.current = null
      }
    }
  }

  function handleSingleFileSelection(file: File | null) {
    if (file && !file.name.toLowerCase().endsWith('.zip')) {
      setSelectedFile(null)
      setSingleFileError(t('account.dataImport.zipRequired'))
      return
    }
    setSingleFileError(null)
    setSelectedFile(file)
  }

  async function handleMultipartFileSelection(files: FileList | null) {
    const selected = Array.from(files ?? [])
    setMultipartFiles(selected)
    setMultipartManifest(null)
    setMultipartParts([])
    setMultipartError(null)
    const manifestFile = selected.find(file => file.name === 'manifest.json')
    if (!manifestFile) {
      if (selected.length > 0) setMultipartError(t('account.dataImport.manifestMissing'))
      return
    }
    try {
      const parsed = JSON.parse(await manifestFile.text()) as MultipartManifest
      if (parsed.format_version !== 1 || parsed.multipart !== true) {
        setMultipartError(t('account.dataImport.manifestNotMultipart'))
        return
      }
      const expected = resolveMultipartParts(parsed)
      if (expected.length === 0) {
        setMultipartError(t('account.dataImport.manifestNoParts'))
        return
      }
      setMultipartManifest(parsed)
      setMultipartParts(expected)
    } catch {
      setMultipartError(t('account.dataImport.manifestReadFailed'))
    }
  }

  async function handleMultipartImport() {
    if (!multipartManifest || multipartMissingNames.length > 0 || multipartOversizedFiles.length > 0) return
    importAbortRef.current?.abort()
    const abort = new AbortController()
    importAbortRef.current = abort
    setUploading(true)
    setLogLines([])
    setProgressCurrent(0)
    setProgressTotal(multipartParts.length)
    try {
      const session = await createMultipartDataImport(multipartManifest)
      if (abort.signal.aborted) return
      setActiveUploadJobID(session.job_id)
      for (const part of multipartParts) {
        if (abort.signal.aborted) return
        const file = multipartFileByName.get(part.name)
        if (!file) throw new Error(`missing part ${part.name}`)
        await uploadMultipartDataImportPart(session.job_id, file)
        if (abort.signal.aborted) return
        setProgressCurrent(current => current + 1)
        setLogLines(prev => [...prev, t('account.dataImport.partUploaded', { name: part.name })])
      }
      await startMultipartDataImport(session.job_id)
      if (abort.signal.aborted) return
      setActiveUploadJobID(null)
      addToast({ type: 'info', title: t('account.dataImport.startedTitle') })
      setUploading(false)
      setPhase('progress')
      await pollImportJob(session.job_id, abort)
    } catch (e) {
      if (abort.signal.aborted || (e instanceof DOMException && e.name === 'AbortError')) return
      addToast({
        type: 'error',
        title: t('account.dataImport.failedTitle'),
        message: formatDataImportUploadFailure(e, t),
        duration: 0,
      })
      setPhase('upload')
    } finally {
      if (importAbortRef.current === abort) {
        if (!abort.signal.aborted) setUploading(false)
        importAbortRef.current = null
      }
    }
  }

  async function handleCancelMultipartUpload() {
    const upload = activeUploadRef.current
    if (!upload || pendingCancelRef.current === upload) return
    pendingCancelRef.current = upload
    setCancellingJobID(upload.id)
    const isCurrent = () => activeUploadRef.current === upload && !upload.abort?.signal.aborted
    try {
      await cancelMultipartDataImport(upload.id)
      if (!isCurrent()) return
      upload.abort?.abort()
      setCancellingJobID(null)
      setActiveUploadJobID(null)
      // A replacement may still be waiting for its own job to be accepted.
      if (!importAbortRef.current || importAbortRef.current === upload.abort) {
        setUploading(false)
        setPhase('upload')
      }
    } catch {
      if (isCurrent()) {
        addToast({ type: 'error', title: t('common.error'), duration: 0 })
      }
    } finally {
      if (pendingCancelRef.current === upload) {
        pendingCancelRef.current = null
        if (isCurrent()) setCancellingJobID(null)
      }
    }
  }

  function handleReset() {
    setPhase('upload')
    setSelectedFile(null)
    setSingleFileError(null)
    setMultipartFiles([])
    setMultipartManifest(null)
    setMultipartParts([])
    setMultipartError(null)
    setActiveUploadJobID(null)
    setLogLines([])
    setProgressCurrent(0)
    setProgressTotal(0)
    setResult(null)
    setErrorsExpanded(false)
    if (fileInputRef.current) fileInputRef.current.value = ''
    if (multipartInputRef.current) multipartInputRef.current.value = ''
  }

  const multipartFileByName = new Map(multipartFiles.map(file => [file.name, file]))
  const multipartMissingNames = multipartParts.map(part => part.name).filter(name => !multipartFileByName.has(name))
  const multipartOversizedFiles = multipartParts
    .map(part => multipartFileByName.get(part.name))
    .filter((file): file is File => Boolean(file && file.size > webImportPartLimitBytes))
  const canStartImport =
    importMode === 'single'
      ? Boolean(selectedFile)
      : Boolean(
          multipartManifest &&
            multipartMissingNames.length === 0 &&
            multipartOversizedFiles.length === 0 &&
            !multipartError,
        )

  return (
    <Section title={t('account.dataImport.title')} description={t('account.dataImport.description')}>
      {phase === 'upload' && (
        <div className="space-y-4">
          <div className="inline-flex rounded-lg border border-neutral-200 dark:border-neutral-700 overflow-hidden">
            <button
              type="button"
              onClick={() => setImportMode('single')}
              className={`px-3 py-1.5 text-sm transition-colors cursor-pointer ${importMode === 'single' ? 'bg-neutral-900 text-white dark:bg-neutral-100 dark:text-neutral-900' : 'text-neutral-700 dark:text-neutral-300 hover:bg-neutral-50 dark:hover:bg-neutral-800'}`}
            >
              {t('account.dataImport.singleZip')}
            </button>
            <button
              type="button"
              onClick={() => setImportMode('multipart')}
              className={`px-3 py-1.5 text-sm transition-colors cursor-pointer ${importMode === 'multipart' ? 'bg-neutral-900 text-white dark:bg-neutral-100 dark:text-neutral-900' : 'text-neutral-700 dark:text-neutral-300 hover:bg-neutral-50 dark:hover:bg-neutral-800'}`}
            >
              {t('account.dataImport.multipartExport')}
            </button>
          </div>

          {importMode === 'single' ? (
            <SingleZipPicker
              inputRef={fileInputRef}
              selectedFile={selectedFile}
              singleFileError={singleFileError}
              onSelect={handleSingleFileSelection}
            />
          ) : (
            <MultipartFilesPicker
              inputRef={multipartInputRef}
              selectedCount={multipartFiles.length}
              hasManifest={Boolean(multipartManifest)}
              parts={multipartParts}
              fileByName={multipartFileByName}
              error={multipartError}
              missingNames={multipartMissingNames}
              hasOversizedParts={multipartOversizedFiles.length > 0}
              onSelect={handleMultipartFileSelection}
            />
          )}

          <div className="flex items-center gap-3">
            <button
              type="button"
              onClick={handleImport}
              disabled={!canStartImport || uploading}
              className="px-4 py-2 rounded-lg bg-accent-DEFAULT text-white text-sm font-medium hover:bg-accent-600 transition-colors cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed"
            >
              {uploading ? t('account.dataImport.uploading') : t('account.dataImport.upload')}
            </button>
            {activeUploadJobID && (
              <button
                type="button"
                onClick={() => {
                  void handleCancelMultipartUpload()
                }}
                disabled={cancellingJobID === activeUploadJobID}
                className="px-3 py-2 rounded-lg border border-neutral-200 dark:border-neutral-700 text-sm text-neutral-700 dark:text-neutral-300 hover:bg-neutral-50 dark:hover:bg-neutral-800 transition-colors cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed"
              >
                {t('account.actions.cancel')}
              </button>
            )}
          </div>
        </div>
      )}

      {phase === 'progress' && (
        <BackupImportProgress
          progressCurrent={progressCurrent}
          progressTotal={progressTotal}
          logLines={logLines}
          logEndRef={logEndRef}
        />
      )}

      {phase === 'result' && result && (
        <BackupImportResult
          result={result}
          errorsExpanded={errorsExpanded}
          onToggleErrors={() => setErrorsExpanded(v => !v)}
          onReset={handleReset}
        />
      )}
    </Section>
  )
}
