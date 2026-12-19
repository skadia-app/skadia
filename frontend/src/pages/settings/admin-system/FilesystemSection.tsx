import { useState, useEffect } from 'react'
import { useTranslation } from 'react-i18next'
import { SettingsSection } from '@/components/ui/SettingsSection'
import Toggle from '@/components/Toggle'
import { useToast } from '@/lib/toast'
import { AdminSettingsSaveError, putAdminSettings, type SettingsResponse } from '@/api/adminSettings'
import { getValue, isLocked } from './settingsValues'
import { LockedHint, LabeledSelect, SectionActions } from './controls'

interface FilesystemSectionProps {
  settings: SettingsResponse | null
  onSaved: () => Promise<void>
}

interface CompressionSubmission {
  enabled: boolean
  accepted: boolean
}

export function FilesystemSection({ settings, onSaved }: FilesystemSectionProps) {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const [hotfolderMode, setHotfolderMode] = useState('disabled')
  const [librarySync, setLibrarySync] = useState(false)
  const [librarySyncAutoImport, setLibrarySyncAutoImport] = useState(false)
  const [compressionDraft, setCompressionDraft] = useState<{ enabled: boolean } | null>(null)
  const [compressionSubmission, setCompressionSubmission] = useState<CompressionSubmission | null>(null)
  const [showDecompressConfirm, setShowDecompressConfirm] = useState(false)
  const [saving, setSaving] = useState(false)

  useEffect(() => {
    if (!settings) return
    setHotfolderMode(getValue(settings, 'hotfolder', 'mode') || 'disabled')
    setLibrarySync(getValue(settings, 'library', 'sync_enabled') === 'true')
    setLibrarySyncAutoImport(getValue(settings, 'library', 'sync_auto_import') === 'true')
  }, [settings])

  const compressionEnabled = getValue(settings, 'timescale', 'compression') === 'true'
  const compressionLocked = isLocked(settings, 'timescale', 'compression')
  const pendingSubmission = compressionSubmission?.enabled === compressionEnabled ? null : compressionSubmission
  const pendingCompression = pendingSubmission?.enabled ?? null
  const timescaleCompression =
    compressionDraft?.enabled ?? (pendingSubmission?.accepted ? pendingSubmission.enabled : compressionEnabled)
  const compressionWaiting =
    !compressionLocked &&
    pendingCompression !== null &&
    compressionDraft?.enabled === compressionEnabled &&
    compressionDraft.enabled !== pendingCompression

  useEffect(() => {
    // Once observed, this request no longer affects consent for future changes.
    if (compressionSubmission?.enabled === compressionEnabled) setCompressionSubmission(null)
    if (pendingCompression === null && compressionDraft?.enabled === compressionEnabled) {
      setCompressionDraft(null)
    }
  }, [compressionDraft, compressionEnabled, compressionSubmission, pendingCompression])

  function stageCompression(enabled: boolean) {
    setCompressionDraft(enabled === (pendingCompression ?? compressionEnabled) ? null : { enabled })
  }

  function handleTimescaleToggle(enabled: boolean) {
    if (compressionLocked) return
    if (
      !enabled &&
      compressionDraft?.enabled !== false &&
      pendingCompression !== false &&
      (compressionEnabled || pendingCompression === true)
    ) {
      setShowDecompressConfirm(true)
      return
    }
    stageCompression(enabled)
  }

  async function handleSave() {
    const compressionChange =
      !compressionLocked && compressionDraft?.enabled !== compressionEnabled ? compressionDraft : null
    if (
      compressionWaiting &&
      hotfolderMode === (getValue(settings, 'hotfolder', 'mode') || 'disabled') &&
      librarySync === (getValue(settings, 'library', 'sync_enabled') === 'true') &&
      librarySyncAutoImport === (getValue(settings, 'library', 'sync_auto_import') === 'true')
    ) {
      // The server would ignore the reversal until the first change is visible.
      void onSaved()
      return
    }
    const updates: Record<string, string | null> = {
      'hotfolder.mode': hotfolderMode || null,
      'library.sync_enabled': String(librarySync),
      'library.sync_auto_import': String(librarySyncAutoImport),
    }
    const submission = compressionChange && { enabled: compressionChange.enabled, accepted: false }
    if (submission) {
      setCompressionSubmission(submission)
      updates['timescale.compression'] = String(submission.enabled)
    }
    setSaving(true)
    try {
      const result = await putAdminSettings(updates)
      const compressionQueued = result.changed.includes('timescale.compression')
      if (submission) {
        // Only a queued job appears in changed; a no-op cannot replace an earlier unresolved request.
        const next = compressionQueued ? { ...submission, accepted: true } : pendingSubmission
        setCompressionSubmission(current => (current === submission ? next : current))
      }
      if (!submission || compressionQueued) {
        addToast({ type: 'success', title: t('settings.adminSystem.toasts.saved') })
      }
      const refreshed = onSaved()
      if (compressionChange) {
        await refreshed
        // A no-op keeps the draft until settings actually show its target.
        // Drop only an accepted draft, not an edit made during the request.
        if (compressionQueued) {
          setCompressionDraft(current => (current === compressionChange ? null : current))
        }
      }
    } catch (err) {
      if (submission && err instanceof AdminSettingsSaveError && err.status === 400) {
        // Validation precedes enqueue. A transport error, by contrast, leaves the result unknown.
        setCompressionSubmission(current => (current === submission ? pendingSubmission : current))
      }
      addToast({
        type: 'error',
        title: t('settings.adminSystem.toasts.saveFailed'),
        message: err instanceof Error ? err.message : undefined,
        duration: 0,
      })
    } finally {
      setSaving(false)
    }
  }

  function handleReset() {
    setHotfolderMode('disabled')
    setLibrarySync(false)
    setLibrarySyncAutoImport(false)
    handleTimescaleToggle(false)
  }

  return (
    <SettingsSection
      title={t('settings.adminSystem.filesystem.title')}
      description={t('settings.adminSystem.filesystem.description')}
    >
      {showDecompressConfirm && (
        <div className="p-4 rounded-lg border border-amber-200 dark:border-amber-700 bg-amber-50 dark:bg-amber-900/20 space-y-3">
          <p className="text-sm text-amber-800 dark:text-amber-300 font-medium">
            {t('settings.adminSystem.filesystem.decompressWarning')}
          </p>
          <div className="flex gap-2">
            <button
              type="button"
              onClick={() => {
                if (!compressionLocked) stageCompression(false)
                setShowDecompressConfirm(false)
              }}
              className="px-3 py-1.5 rounded-lg bg-amber-600 hover:bg-amber-700 text-white text-sm font-medium cursor-pointer transition-colors"
            >
              {t('settings.adminSystem.filesystem.confirmDisable')}
            </button>
            <button
              type="button"
              onClick={() => setShowDecompressConfirm(false)}
              className="px-3 py-1.5 rounded-lg border border-neutral-200 dark:border-neutral-700 text-sm font-medium cursor-pointer transition-colors hover:bg-neutral-50 dark:hover:bg-neutral-800"
            >
              {t('common.cancel')}
            </button>
          </div>
        </div>
      )}

      <LabeledSelect
        label={t('settings.adminSystem.filesystem.hotfolderMode')}
        value={hotfolderMode}
        onChange={setHotfolderMode}
        disabled={isLocked(settings, 'hotfolder', 'mode')}
        fieldKey="hotfolder.mode"
        options={[
          { value: 'disabled', label: t('common.disabled') },
          { value: 'admin-only', label: t('settings.adminSystem.filesystem.adminOnly') },
          { value: 'self-service', label: t('settings.adminSystem.filesystem.selfService') },
        ]}
      />

      <div className="space-y-3 pt-2">
        {(() => {
          const isS3 = settings?._meta?.storage_backend === 's3'
          return (
            <>
              <div className="flex items-center justify-between gap-4 py-1">
                <div className="min-w-0 flex-1">
                  <span className="text-sm font-medium text-neutral-900 dark:text-neutral-100">
                    {t('settings.adminSystem.filesystem.librarySync')}
                  </span>
                  <p className="text-xs text-neutral-500 dark:text-neutral-400">
                    {t('settings.adminSystem.filesystem.librarySyncDescription')}
                  </p>
                  {isS3 && (
                    <p className="text-xs text-amber-600 dark:text-amber-400 mt-0.5">
                      {t('settings.adminSystem.filesystem.localStorageOnly')}
                    </p>
                  )}
                  {isLocked(settings, 'library', 'sync_enabled') && <LockedHint fieldKey="library.sync_enabled" />}
                </div>
                <Toggle
                  checked={librarySync}
                  onChange={setLibrarySync}
                  disabled={isS3 || isLocked(settings, 'library', 'sync_enabled')}
                  aria-label={t('settings.adminSystem.filesystem.enableLibrarySync')}
                />
              </div>

              <div className="flex items-center justify-between gap-4 py-1 pl-4 border-l-2 border-neutral-200 dark:border-neutral-700">
                <div className="min-w-0 flex-1">
                  <span
                    className={`text-sm font-medium ${!librarySync || isS3 ? 'text-neutral-400 dark:text-neutral-600' : 'text-neutral-900 dark:text-neutral-100'}`}
                  >
                    {t('settings.adminSystem.filesystem.librarySyncAutoImport')}
                  </span>
                  <p className="text-xs text-neutral-500 dark:text-neutral-400">
                    {t('settings.adminSystem.filesystem.librarySyncAutoImportDescription')}
                  </p>
                  {isS3 && (
                    <p className="text-xs text-amber-600 dark:text-amber-400 mt-0.5">
                      {t('settings.adminSystem.filesystem.localStorageOnly')}
                    </p>
                  )}
                  {isLocked(settings, 'library', 'sync_auto_import') && (
                    <LockedHint fieldKey="library.sync_auto_import" />
                  )}
                </div>
                <Toggle
                  checked={librarySyncAutoImport}
                  onChange={setLibrarySyncAutoImport}
                  disabled={isS3 || !librarySync || isLocked(settings, 'library', 'sync_auto_import')}
                  aria-label={t('settings.adminSystem.filesystem.enableLibrarySyncAutoImport')}
                />
              </div>
            </>
          )
        })()}

        <div className="flex items-center justify-between gap-4 py-1">
          <div className="min-w-0 flex-1">
            <span className="text-sm font-medium text-neutral-900 dark:text-neutral-100">
              {t('settings.adminSystem.filesystem.timescaleCompression')}
            </span>
            <p className="text-xs text-neutral-500 dark:text-neutral-400">
              {t('settings.adminSystem.filesystem.timescaleDescription')}
            </p>
            {compressionLocked && <LockedHint fieldKey="timescale.compression" />}
            {!compressionLocked && (pendingSubmission?.accepted || compressionWaiting) && (
              <p role="status" className="text-xs text-neutral-500 dark:text-neutral-400">
                {t('tasks.status.pending')}
              </p>
            )}
          </div>
          <Toggle
            checked={timescaleCompression}
            onChange={handleTimescaleToggle}
            disabled={compressionLocked}
            aria-label={t('settings.adminSystem.filesystem.enableTimescaleCompression')}
          />
        </div>
      </div>

      <SectionActions onSave={handleSave} onReset={handleReset} saving={saving} />
    </SettingsSection>
  )
}
