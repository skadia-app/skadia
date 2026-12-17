import { useState, useRef, useEffect } from 'react'
import { useNavigate } from 'react-router-dom'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { useUser } from '@/providers/UserProvider'
import { useToast } from '@/lib/toast'
import { clearToken } from '@/lib/auth'
import { AUTH_INPUT_CLASS } from '@/pages/auth/styles'
import { ModalShell } from '@/components/ui/ModalShell'
import {
  deleteAccount,
  startDataExport,
  getLatestDataExport,
  getDataExportStatus,
  createDataExportDownloadSession,
  type DataExportStatus,
} from '@/api/auth'
import { triggerNativeDownload } from '@/api/client'
import { FALLBACK_LANGUAGE } from '@/i18n/languages'
import { SettingsSection as Section } from '@/components/ui/SettingsSection'
import ApiKeysSection from './ApiKeysSection'
import { getAccountErrorMessage } from './account/accountErrorMessage'
import { abortableSleep } from './account/abortableSleep'
import type { MultipartManifest, MultipartManifestPart } from './account/backupImport'
import DataImportSection from './account/DataImportSection'
import EmailSection from './account/EmailSection'
import PasswordSection from './account/PasswordSection'
import PreferencesSection from './account/PreferencesSection'
import ProfileSection from './account/ProfileSection'
import SessionsSection from './account/SessionsSection'

export { formatDataImportProgressMessage } from './account/backupImport'

// ── Data Import Section ─────────────────────────────────────────────────────

const accountDeletionConfirmation = 'ACCOUNT LÖSCHEN'

function isValidMultipartPartName(name: string): boolean {
  return name === 'metadata.zip' || /^files-\d{4}\.zip$/.test(name)
}

function multipartExpectedParts(manifest: MultipartManifest): MultipartManifestPart[] {
  const parts = Array.isArray(manifest.parts) ? manifest.parts.filter(part => isValidMultipartPartName(part.name)) : []
  if (!parts.some(part => part.name === 'metadata.zip')) {
    return [{ name: 'metadata.zip', role: 'metadata' }, ...parts]
  }
  return parts
}

// ── Danger Zone Section ─────────────────────────────────────────────────────

function formatExportExpiry(iso: string | undefined, locale: string): string | null {
  if (!iso) return null
  return new Intl.DateTimeFormat(locale, {
    dateStyle: 'medium',
    timeStyle: 'short',
  }).format(new Date(iso))
}

function DangerZoneSection() {
  const { t, i18n } = useTranslation()
  const { hasPassword } = useUser()
  const navigate = useNavigate()
  const { addToast } = useToast()
  const queryClient = useQueryClient()
  const [deleteDialogOpen, setDeleteDialogOpen] = useState(false)
  const [deletePw, setDeletePw] = useState('')
  const [deleteConfirmation, setDeleteConfirmation] = useState('')
  const [exporting, setExporting] = useState(false)

  const exportAbortRef = useRef<AbortController | null>(null)

  // Cleanup polling on unmount
  useEffect(() => {
    return () => {
      exportAbortRef.current?.abort()
    }
  }, [])

  const { data: latestExport } = useQuery({
    queryKey: ['data-export-latest'],
    queryFn: getLatestDataExport,
    refetchOnWindowFocus: true,
    staleTime: 30_000,
  })

  const deleteMut = useMutation({
    mutationFn: deleteAccount,
    onSuccess: () => {
      clearToken()
      navigate('/login?message=deletion_scheduled', { replace: true })
    },
    onError: err => {
      addToast({ type: 'error', title: getAccountErrorMessage(err), duration: 0 })
    },
  })

  async function downloadDataExport(status: DataExportStatus) {
    if (status.unavailable_reason === 'artifact_missing') {
      addToast({
        type: 'error',
        title: t('account.dataExport.downloadFailedTitle'),
        message: t('account.dataExport.artifactMissing'),
        duration: 0,
      })
      queryClient.invalidateQueries({ queryKey: ['data-export-latest'] })
      return
    }
    if (status.unavailable_reason === 'artifact_backend_unavailable') {
      addToast({
        type: 'error',
        title: t('account.dataExport.downloadFailedTitle'),
        message: t('account.dataExport.backendUnavailable'),
        duration: 0,
      })
      return
    }
    if (!status.download_session_url && (!status.parts || status.parts.length === 0)) {
      addToast({ type: 'error', title: t('account.dataExport.invalidUrlTitle'), duration: 0 })
      return
    }
    try {
      const today = new Date().toISOString().slice(0, 10) // YYYY-MM-DD
      if (status.artifact_format === 'multipart' && status.parts && status.parts.length > 0) {
        const session = await createDataExportDownloadSession(status.job_id, { all: true })
        if (session.objects && session.objects.length > 0) {
          for (const object of session.objects) {
            triggerNativeDownload(object.url, object.name)
          }
        } else {
          triggerNativeDownload(session.url, `skadia-export-${today}-manifest.json`)
        }
      } else {
        const session = await createDataExportDownloadSession(status.job_id, { single: true })
        triggerNativeDownload(session.url, `skadia-export-${today}.zip`)
      }

      const detailParts: string[] = []
      if (status.sha256) detailParts.push(`SHA-256: ${status.sha256}`)
      if (status.size_bytes) {
        detailParts.push(`${(status.size_bytes / 1024 / 1024).toFixed(1)} MB`)
      }
      addToast({
        type: 'success',
        title: t('account.dataExport.completedTitle'),
        message: detailParts.length > 0 ? detailParts.join(' / ') : undefined,
        duration: 0,
      })
    } catch {
      addToast({ type: 'error', title: t('account.dataExport.downloadFailedTitle'), duration: 0 })
      queryClient.invalidateQueries({ queryKey: ['data-export-latest'] })
    }
  }

  async function handleExport() {
    const abort = new AbortController()
    exportAbortRef.current = abort
    setExporting(true)
    try {
      const { job_id } = await startDataExport()
      queryClient.invalidateQueries({ queryKey: ['data-export-latest'] })
      addToast({ type: 'info', title: t('account.dataExport.startedTitle') })

      // Poll for completion (max 10 min = 120 × 5s)
      for (let i = 0; i < 120; i++) {
        if (abort.signal.aborted) return
        await abortableSleep(5000, abort.signal)
        const status = await getDataExportStatus(job_id)
        if (
          status.status === 'completed' &&
          (status.download_session_url || (status.parts && status.parts.length > 0))
        ) {
          await downloadDataExport(status)
          queryClient.invalidateQueries({ queryKey: ['data-export-latest'] })
          return
        }
        if (
          status.status === 'failed' &&
          status.partial &&
          (status.download_session_url || (status.parts && status.parts.length > 0))
        ) {
          await downloadDataExport(status)
          queryClient.invalidateQueries({ queryKey: ['data-export-latest'] })
          addToast({
            type: 'warning',
            title: t('account.dataExport.failedTitle'),
            message: t('account.dataExport.partialDownloaded'),
            duration: 0,
          })
          return
        }
        if (status.status === 'failed') {
          if (status.error === 'export_failed') {
            addToast({
              type: 'error',
              title: t('account.dataExport.failedTitle'),
              message: t('account.dataExport.failedGeneric'),
              duration: 0,
            })
          } else {
            addToast({
              type: 'error',
              title: t('account.dataExport.failedTitle'),
              message: status.error ?? t('account.dataExport.unknownError'),
              duration: 0,
            })
          }
          return
        }
      }
      addToast({
        type: 'error',
        title: t('account.dataExport.timeoutTitle'),
        message: t('account.dataExport.timeoutMessage'),
        duration: 0,
      })
    } catch (e) {
      if (e instanceof DOMException && e.name === 'AbortError') return
      if (!abort.signal.aborted) {
        addToast({ type: 'error', title: t('account.dataExport.failedTitle'), duration: 0 })
      }
    } finally {
      setExporting(false)
      exportAbortRef.current = null
    }
  }

  function handleDeleteSubmit(e: React.FormEvent) {
    e.preventDefault()
    if (hasPassword) {
      deleteMut.mutate({ password: deletePw })
    } else {
      deleteMut.mutate({ confirmation: accountDeletionConfirmation })
    }
  }

  const deleteConfirmationPhrase = t('account.delete.confirmationPhrase')
  const latestExportExpiry = formatExportExpiry(latestExport?.expires_at, i18n.language || FALLBACK_LANGUAGE)
  const latestVisibleExport =
    latestExport && (latestExport.status === 'completed' || latestExport.partial) ? latestExport : null
  const latestExportAvailable = latestVisibleExport
    ? !latestVisibleExport.unavailable_reason &&
      Boolean(
        latestVisibleExport.download_session_url || (latestVisibleExport.parts && latestVisibleExport.parts.length > 0),
      ) &&
      (!latestVisibleExport.expires_at || new Date(latestVisibleExport.expires_at).getTime() > Date.now())
    : false

  return (
    <Section title={t('account.danger.title')} danger>
      <div className="space-y-4">
        {/* Data Export */}
        <div className="flex items-center justify-between">
          <div>
            <p className="text-sm font-medium text-neutral-900 dark:text-neutral-100">
              {t('account.dataExport.title')}
            </p>
            <p className="text-xs text-neutral-500 dark:text-neutral-400">{t('account.dataExport.description')}</p>
          </div>
          <button
            onClick={handleExport}
            disabled={exporting}
            className="px-3 py-1.5 rounded-lg border border-neutral-200 dark:border-neutral-700 text-sm text-neutral-700 dark:text-neutral-300 hover:bg-neutral-50 dark:hover:bg-neutral-800 transition-colors cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed"
          >
            {exporting ? t('account.dataExport.exporting') : t('account.dataExport.export')}
          </button>
        </div>

        {latestVisibleExport && (
          <div className="rounded-lg border border-neutral-200 dark:border-neutral-700 px-3 py-2 bg-neutral-50 dark:bg-neutral-900/40">
            <div className="flex items-center justify-between gap-3">
              <div className="min-w-0">
                <p className="text-xs font-medium text-neutral-800 dark:text-neutral-200">
                  {t('account.dataExport.latestHeading')}
                </p>
                <p className="text-xs text-neutral-500 dark:text-neutral-400">
                  {latestExportAvailable ? t('account.dataExport.available') : t('account.dataExport.expired')}
                  {latestExportExpiry ? ` · ${t('account.dataExport.expiresPrefix')} ${latestExportExpiry}` : ''}
                </p>
              </div>
              {latestExportAvailable && (
                <button
                  type="button"
                  onClick={() => {
                    void downloadDataExport(latestVisibleExport)
                  }}
                  className="flex-shrink-0 px-3 py-1.5 rounded-lg border border-neutral-200 dark:border-neutral-700 text-sm text-neutral-700 dark:text-neutral-300 hover:bg-white dark:hover:bg-neutral-800 transition-colors cursor-pointer"
                >
                  {latestVisibleExport.artifact_format === 'multipart'
                    ? t('account.dataExport.downloadAllParts')
                    : t('account.dataExport.download')}
                </button>
              )}
            </div>
            {latestVisibleExport.parts && latestVisibleExport.parts.length > 0 && (
              <div className="mt-2 divide-y divide-neutral-200 dark:divide-neutral-800">
                {latestVisibleExport.parts.map(part => (
                  <div key={part.name} className="flex items-center justify-between gap-3 py-1.5 text-xs">
                    <div className="min-w-0">
                      <p className="truncate font-medium text-neutral-700 dark:text-neutral-300">{part.name}</p>
                      <p className="truncate text-neutral-500 dark:text-neutral-500">
                        {part.size_bytes ? `${(part.size_bytes / 1024 / 1024).toFixed(1)} MB` : ''}
                        {part.sha256 ? ` · SHA-256: ${part.sha256}` : ''}
                        {part.web_import_supported === false ? ` · ${t('account.dataExport.webImportCliOnly')}` : ''}
                      </p>
                    </div>
                    {latestExportAvailable && (
                      <button
                        type="button"
                        onClick={() => {
                          void createDataExportDownloadSession(latestVisibleExport.job_id, { part: part.name })
                            .then(session => triggerNativeDownload(session.url, part.name))
                            .catch(() =>
                              addToast({
                                type: 'error',
                                title: t('account.dataExport.downloadFailedTitle'),
                                duration: 0,
                              }),
                            )
                        }}
                        className="flex-shrink-0 px-2 py-1 rounded border border-neutral-200 dark:border-neutral-700 text-neutral-700 dark:text-neutral-300 hover:bg-white dark:hover:bg-neutral-800 transition-colors cursor-pointer"
                      >
                        {t('account.dataExport.download')}
                      </button>
                    )}
                  </div>
                ))}
              </div>
            )}
          </div>
        )}

        <div className="border-t border-red-200 dark:border-red-800/60" />

        {/* Delete Account */}
        <div className="flex items-center justify-between">
          <div>
            <p className="text-sm font-medium text-red-700 dark:text-red-400">{t('account.delete.title')}</p>
            <p className="text-xs text-neutral-500 dark:text-neutral-400">{t('account.delete.description')}</p>
          </div>
          <button
            onClick={() => setDeleteDialogOpen(true)}
            className="px-3 py-1.5 rounded-lg border border-red-300 dark:border-red-800 text-sm text-red-600 dark:text-red-400 hover:bg-red-50 dark:hover:bg-red-950/30 transition-colors cursor-pointer"
          >
            {t('account.delete.title')}
          </button>
        </div>
      </div>

      {deleteDialogOpen && (
        <ModalShell onClose={() => setDeleteDialogOpen(false)}>
          <h3 className="text-lg font-semibold text-red-700 dark:text-red-400 mb-2">{t('account.delete.title')}</h3>
          <div className="p-3 rounded-lg bg-red-50 dark:bg-red-950/30 border border-red-200 dark:border-red-800 mb-4">
            <p className="text-sm text-red-700 dark:text-red-400">{t('account.delete.warning')}</p>
          </div>
          <form onSubmit={handleDeleteSubmit} className="space-y-4">
            {hasPassword ? (
              <div className="space-y-1">
                <label className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
                  {t('account.password.confirm')}
                </label>
                <input
                  type="password"
                  value={deletePw}
                  onChange={e => setDeletePw(e.target.value)}
                  className={AUTH_INPUT_CLASS}
                  required
                  autoComplete="current-password"
                  autoFocus
                />
              </div>
            ) : (
              <div className="space-y-1">
                <label className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
                  {t('account.delete.typeConfirmationPrefix')}{' '}
                  <span className="font-mono font-bold">{deleteConfirmationPhrase}</span>{' '}
                  {t('account.delete.typeConfirmationSuffix')}
                </label>
                <input
                  type="text"
                  value={deleteConfirmation}
                  onChange={e => setDeleteConfirmation(e.target.value)}
                  className={AUTH_INPUT_CLASS}
                  required
                  autoFocus
                  placeholder={t('account.delete.confirmationPlaceholder')}
                />
              </div>
            )}
            <div className="flex gap-3 justify-end">
              <button
                type="button"
                onClick={() => setDeleteDialogOpen(false)}
                className="px-4 py-2 rounded-lg text-sm text-neutral-600 dark:text-neutral-400 hover:bg-neutral-100 dark:hover:bg-neutral-800 transition-colors cursor-pointer"
              >
                {t('account.actions.cancel')}
              </button>
              <button
                type="submit"
                disabled={deleteMut.isPending || (!hasPassword && deleteConfirmation !== deleteConfirmationPhrase)}
                className="px-4 py-2 rounded-lg bg-red-600 text-white text-sm font-medium hover:bg-red-700 transition-colors cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed"
              >
                {deleteMut.isPending ? t('account.delete.deleting') : t('account.delete.confirmDelete')}
              </button>
            </div>
          </form>
        </ModalShell>
      )}
    </Section>
  )
}

// ── Main Tab Component ──────────────────────────────────────────────────────

export default function AccountSettingsTab() {
  return (
    <div className="space-y-6">
      <ProfileSection />
      <PreferencesSection />
      <EmailSection />
      <PasswordSection />
      <SessionsSection />
      <ApiKeysSection />
      <DataImportSection resolveMultipartParts={multipartExpectedParts} />
      <DangerZoneSection />
    </div>
  )
}
