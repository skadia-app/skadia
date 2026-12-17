import { useState, useEffect } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { SettingsSection } from '@/components/ui/SettingsSection'
import Toggle from '@/components/Toggle'
import { ADMIN_SETTINGS_KEY } from '@/lib/queryKeys'
import { useToast } from '@/lib/toast'
import { AUTH_INPUT_CLASS } from '@/pages/auth/styles'
import { getAdminSettings, putAdminSettings, type SettingsResponse } from '@/api/adminSettings'
import { getField, getValue, isSmtpDeliveryConfigured, isLocked } from './admin-system/settingsValues'
import {
  AdminSettingsContext,
  LockedHint,
  LabeledSelect,
  SectionActions,
  STATUS_BADGE_GREEN,
  STATUS_BADGE_GRAY,
  STATUS_DOT_GREEN,
  STATUS_DOT_GRAY,
} from './admin-system/controls'
import { SmtpSection } from './admin-system/SmtpSection'
import { EmailTemplatesSection } from './admin-system/EmailTemplatesSection'
import { RegistrationSection } from './admin-system/RegistrationSection'

interface ProviderBlockProps {
  name: string
  clientId: string
  clientSecret: string
  onClientIdChange: (val: string) => void
  onClientSecretChange: (val: string) => void
  clientIdKey: string
  clientSecretKey: string
  clientIdLocked: boolean
  clientSecretLocked: boolean
}

function ProviderBlock({
  name,
  clientId,
  clientSecret,
  onClientIdChange,
  onClientSecretChange,
  clientIdKey,
  clientSecretKey,
  clientIdLocked,
  clientSecretLocked,
}: ProviderBlockProps) {
  const { t } = useTranslation()
  const [open, setOpen] = useState(false)
  const active =
    (clientId.trim() !== '' && clientSecret.trim() !== '' && clientSecret !== '***') ||
    (clientId.trim() !== '' && clientSecret === '***')

  return (
    <div className="border border-neutral-200 dark:border-neutral-700 rounded-lg overflow-hidden">
      <button
        type="button"
        onClick={() => setOpen(v => !v)}
        className="w-full flex items-center justify-between px-4 py-3 cursor-pointer hover:bg-neutral-50 dark:hover:bg-neutral-800/40 transition-colors text-left"
      >
        <span className="text-sm font-medium text-neutral-900 dark:text-neutral-100">{name}</span>
        <div className="flex items-center gap-3">
          <span className={active ? STATUS_BADGE_GREEN : STATUS_BADGE_GRAY}>
            <span className={active ? STATUS_DOT_GREEN : STATUS_DOT_GRAY} />
            {active ? t('common.active') : t('common.inactive')}
          </span>
          <span className={`text-neutral-400 transition-transform duration-200 ${open ? 'rotate-180' : ''}`}>▾</span>
        </div>
      </button>
      {open && (
        <div className="px-4 pb-4 pt-2 space-y-3 border-t border-neutral-100 dark:border-neutral-800">
          <div className="space-y-1">
            <label className="text-sm font-medium text-neutral-700 dark:text-neutral-300">Client ID</label>
            <input
              type="text"
              value={clientId}
              onChange={e => onClientIdChange(e.target.value)}
              disabled={clientIdLocked}
              placeholder="Client ID"
              className={`${AUTH_INPUT_CLASS} ${clientIdLocked ? 'opacity-50 cursor-not-allowed' : ''}`}
            />
            {clientIdLocked && <LockedHint fieldKey={clientIdKey} />}
          </div>
          <div className="space-y-1">
            <label className="text-sm font-medium text-neutral-700 dark:text-neutral-300">Client Secret</label>
            <input
              type="password"
              value={clientSecret}
              onChange={e => onClientSecretChange(e.target.value)}
              disabled={clientSecretLocked}
              placeholder="Client Secret"
              className={`${AUTH_INPUT_CLASS} ${clientSecretLocked ? 'opacity-50 cursor-not-allowed' : ''}`}
            />
            {clientSecretLocked && <LockedHint fieldKey={clientSecretKey} />}
          </div>
        </div>
      )}
    </div>
  )
}

interface SocialLoginSectionProps {
  settings: SettingsResponse | null
  onSaved: () => void
}

function SocialLoginSection({ settings, onSaved }: SocialLoginSectionProps) {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const [stravaClientId, setStravaClientId] = useState('')
  const [stravaClientSecret, setStravaClientSecret] = useState('***')
  const [googleClientId, setGoogleClientId] = useState('')
  const [googleClientSecret, setGoogleClientSecret] = useState('***')
  const [saving, setSaving] = useState(false)
  const oauthEncryptionConfigured = settings?._meta?.oauth_encryption_configured !== 'false'

  useEffect(() => {
    if (!settings) return
    setStravaClientId(getValue(settings, 'social', 'strava_client_id'))
    setStravaClientSecret(getField(settings, 'social', 'strava_client_secret').has_value ? '***' : '')
    setGoogleClientId(getValue(settings, 'social', 'google_client_id'))
    setGoogleClientSecret(getField(settings, 'social', 'google_client_secret').has_value ? '***' : '')
  }, [settings])

  async function handleSave() {
    setSaving(true)
    try {
      await putAdminSettings({
        'social.strava_client_id': stravaClientId || null,
        'social.strava_client_secret': stravaClientSecret === '***' ? '***' : stravaClientSecret || null,
        'social.google_client_id': googleClientId || null,
        'social.google_client_secret': googleClientSecret === '***' ? '***' : googleClientSecret || null,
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
    setStravaClientId('')
    setStravaClientSecret('')
    setGoogleClientId('')
    setGoogleClientSecret('')
  }

  return (
    <SettingsSection
      title={t('settings.adminSystem.social.title')}
      description={t('settings.adminSystem.social.description')}
    >
      <div className="space-y-3">
        {!oauthEncryptionConfigured && (
          <div className="rounded border border-amber-300 bg-amber-50 px-3 py-2 text-sm text-amber-800 dark:border-amber-700 dark:bg-amber-950/30 dark:text-amber-200">
            {t('settings.adminSystem.social.missingEncryptionKey')}
          </div>
        )}
        <ProviderBlock
          name="Strava"
          clientId={stravaClientId}
          clientSecret={stravaClientSecret}
          onClientIdChange={setStravaClientId}
          onClientSecretChange={setStravaClientSecret}
          clientIdKey="social.strava_client_id"
          clientSecretKey="social.strava_client_secret"
          clientIdLocked={isLocked(settings, 'social', 'strava_client_id')}
          clientSecretLocked={isLocked(settings, 'social', 'strava_client_secret')}
        />
        <ProviderBlock
          name="Google"
          clientId={googleClientId}
          clientSecret={googleClientSecret}
          onClientIdChange={setGoogleClientId}
          onClientSecretChange={setGoogleClientSecret}
          clientIdKey="social.google_client_id"
          clientSecretKey="social.google_client_secret"
          clientIdLocked={isLocked(settings, 'social', 'google_client_id')}
          clientSecretLocked={isLocked(settings, 'social', 'google_client_secret')}
        />
      </div>

      <SectionActions onSave={handleSave} onReset={handleReset} saving={saving} />
    </SettingsSection>
  )
}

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
