import { useState, useEffect } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { SettingsSection } from '@/components/ui/SettingsSection'
import Toggle from '@/components/Toggle'
import { ADMIN_SETTINGS_KEY } from '@/lib/queryKeys'
import { useToast } from '@/lib/toast'
import { getAdminSettings, putAdminSettings, type SettingsResponse } from '@/api/adminSettings'
import { getValue, isSmtpDeliveryConfigured, isLocked } from './admin-system/settingsValues'
import { AdminSettingsContext, LockedHint, LabeledSelect, SectionActions } from './admin-system/controls'
import { SmtpSection } from './admin-system/SmtpSection'
import { EmailTemplatesSection } from './admin-system/EmailTemplatesSection'
import { RegistrationSection } from './admin-system/RegistrationSection'
import { SocialLoginSection } from './admin-system/SocialLoginSection'

interface FilesystemSectionProps {
  settings: SettingsResponse | null
  onSaved: () => void
}

function FilesystemSection({ settings, onSaved }: FilesystemSectionProps) {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const [hotfolderMode, setHotfolderMode] = useState('disabled')
  const [librarySync, setLibrarySync] = useState(false)
  const [librarySyncAutoImport, setLibrarySyncAutoImport] = useState(false)
  const [timescaleCompression, setTimescaleCompression] = useState(false)
  const [showDecompressConfirm, setShowDecompressConfirm] = useState(false)
  const [saving, setSaving] = useState(false)

  useEffect(() => {
    if (!settings) return
    setHotfolderMode(getValue(settings, 'hotfolder', 'mode') || 'disabled')
    setLibrarySync(getValue(settings, 'library', 'sync_enabled') === 'true')
    setLibrarySyncAutoImport(getValue(settings, 'library', 'sync_auto_import') === 'true')
    setTimescaleCompression(getValue(settings, 'timescale', 'compression') === 'true')
  }, [settings])

  function handleTimescaleToggle(newVal: boolean) {
    if (!newVal && timescaleCompression) {
      setShowDecompressConfirm(true)
    } else {
      setTimescaleCompression(newVal)
    }
  }

  async function handleSave() {
    setSaving(true)
    try {
      await putAdminSettings({
        'hotfolder.mode': hotfolderMode || null,
        'library.sync_enabled': String(librarySync),
        'library.sync_auto_import': String(librarySyncAutoImport),
        'timescale.compression': String(timescaleCompression),
      })
      addToast({ type: 'success', title: t('settings.adminSystem.toasts.saved') })
      onSaved()
    } catch (err) {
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
    setTimescaleCompression(false)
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
                setTimescaleCompression(false)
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
            {isLocked(settings, 'timescale', 'compression') && <LockedHint fieldKey="timescale.compression" />}
          </div>
          <Toggle
            checked={timescaleCompression}
            onChange={handleTimescaleToggle}
            disabled={isLocked(settings, 'timescale', 'compression')}
            aria-label={t('settings.adminSystem.filesystem.enableTimescaleCompression')}
          />
        </div>
      </div>

      <SectionActions onSave={handleSave} onReset={handleReset} saving={saving} />
    </SettingsSection>
  )
}

export default function AdminSystemTab() {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const {
    data: settings,
    isLoading,
    isError,
    error,
    refetch,
  } = useQuery({
    queryKey: ADMIN_SETTINGS_KEY,
    queryFn: getAdminSettings,
    staleTime: 60_000,
  })

  function handleSaved() {
    queryClient.invalidateQueries({ queryKey: ADMIN_SETTINGS_KEY })
  }

  const smtpConfigured = isSmtpDeliveryConfigured(
    settings?.smtp?.host?.value ?? '',
    settings?.smtp?.port?.value ?? '',
    settings?.smtp?.username?.value ?? '',
    settings?.smtp?.password?.has_value ? '***' : (settings?.smtp?.password?.value ?? ''),
    settings?.smtp?.from?.value ?? '',
  )

  if (isLoading) {
    return (
      <div className="flex items-center justify-center py-16 text-neutral-400 text-sm">
        {t('settings.adminSystem.loading')}
      </div>
    )
  }

  if (isError) {
    return (
      <div className="flex flex-col items-center justify-center py-16 gap-3">
        <p className="text-red-500 text-sm">
          {error instanceof Error ? error.message : t('settings.adminSystem.loadFailed')}
        </p>
        <button
          type="button"
          onClick={() => refetch()}
          className="text-sm text-accent-500 hover:text-accent-600 cursor-pointer transition-colors"
        >
          {t('common.retry')}
        </button>
      </div>
    )
  }

  return (
    <AdminSettingsContext.Provider value={settings ?? null}>
      <div className="space-y-6">
        <SmtpSection settings={settings ?? null} onSaved={handleSaved} />
        <EmailTemplatesSection smtpConfigured={smtpConfigured} />
        <RegistrationSection settings={settings ?? null} smtpConfigured={smtpConfigured} onSaved={handleSaved} />
        <SocialLoginSection settings={settings ?? null} onSaved={handleSaved} />
        <FilesystemSection settings={settings ?? null} onSaved={handleSaved} />
      </div>
    </AdminSettingsContext.Provider>
  )
}
