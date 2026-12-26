import { useState, useEffect } from 'react'
import { useTranslation } from 'react-i18next'
import { SettingsSection } from '@/components/ui/SettingsSection'
import Toggle from '@/components/Toggle'
import ConfirmModal from '@/components/ConfirmModal'
import { useToast } from '@/lib/toast'
import { AUTH_INPUT_CLASS } from '@/pages/auth/styles'
import { putAdminSettings, type SettingsResponse } from '@/api/adminSettings'
import { getField, getValue, isLocked } from './settingsValues'
import { LockedHint, LabeledInput, SectionActions } from './controls'

interface RegistrationSectionProps {
  settings: SettingsResponse | null
  smtpConfigured: boolean
  onSaved: () => void
}

export function RegistrationSection({ settings, smtpConfigured, onSaved }: RegistrationSectionProps) {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const [registrationMode, setRegistrationMode] = useState('invite')
  const [originalRegistrationMode, setOriginalRegistrationMode] = useState('invite')
  const [appName, setAppName] = useState('')
  const [originalAppName, setOriginalAppName] = useState('')
  const [appUrl, setAppUrl] = useState('')
  const [originalAppUrl, setOriginalAppUrl] = useState('')
  const [apiKeysEnabled, setApiKeysEnabled] = useState(true)
  const [originalApiKeysEnabled, setOriginalApiKeysEnabled] = useState(true)
  const [saving, setSaving] = useState(false)
  const [confirmHttpsSwitch, setConfirmHttpsSwitch] = useState(false)

  useEffect(() => {
    if (!settings) return
    const mode = getValue(settings, 'registration', 'mode') || 'invite'
    setRegistrationMode(mode)
    setOriginalRegistrationMode(mode)
    const name = getValue(settings, 'app', 'name')
    setAppName(name)
    setOriginalAppName(name)
    const url = getValue(settings, 'app', 'url')
    setAppUrl(url)
    setOriginalAppUrl(url)
    const apiKeys = getValue(settings, 'auth', 'api_keys_enabled') !== 'false'
    setApiKeysEnabled(apiKeys)
    setOriginalApiKeysEnabled(apiKeys)
  }, [settings])

  const appUrlChanged = appUrl !== originalAppUrl

  // Session renewal and provider sign-in depend on cookies. An http page
  // may reject the Secure cookies after the URL change reaches this server.
  // The confirmation does not imply immediate logout on every server.
  function handleSave() {
    if (
      appUrlChanged &&
      !isLocked(settings, 'app', 'url') &&
      appUrl.startsWith('https://') &&
      !originalAppUrl.startsWith('https://') &&
      !window.isSecureContext
    ) {
      setConfirmHttpsSwitch(true)
      return
    }
    void save()
  }

  function canSave(section: string, key: string) {
    return settings?.[section]?.[key] !== undefined && !isLocked(settings, section, key)
  }

  async function save() {
    const payload: Record<string, string | null> = {}
    if (registrationMode !== originalRegistrationMode && canSave('registration', 'mode')) {
      payload['registration.mode'] = registrationMode || null
    }
    if (appName !== originalAppName && canSave('app', 'name')) {
      payload['app.name'] = appName || null
    }
    if (appUrlChanged && canSave('app', 'url')) {
      payload['app.url'] = appUrl || null
    }
    if (apiKeysEnabled !== originalApiKeysEnabled && canSave('auth', 'api_keys_enabled')) {
      payload['auth.api_keys_enabled'] = apiKeysEnabled ? 'true' : 'false'
    }
    if (Object.keys(payload).length === 0) return

    setSaving(true)
    try {
      await putAdminSettings(payload)
      addToast({ type: 'success', title: t('settings.adminSystem.toasts.saved') })
      if ('registration.mode' in payload) setOriginalRegistrationMode(registrationMode)
      if ('app.name' in payload) setOriginalAppName(appName)
      if ('app.url' in payload) setOriginalAppUrl(appUrl)
      if ('auth.api_keys_enabled' in payload) setOriginalApiKeysEnabled(apiKeysEnabled)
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
    if (!isLocked(settings, 'registration', 'mode')) setRegistrationMode('invite')
    if (!isLocked(settings, 'app', 'name')) setAppName('')
    if (!isLocked(settings, 'app', 'url')) setAppUrl('')
    if (!isLocked(settings, 'auth', 'api_keys_enabled')) setApiKeysEnabled(true)
  }

  const REGISTRATION_MODES = [
    {
      value: 'invite',
      label: t('settings.adminSystem.registration.modes.invite.label'),
      description: t('settings.adminSystem.registration.modes.invite.description'),
    },
    {
      value: 'open',
      label: t('settings.adminSystem.registration.modes.open.label'),
      description: t('settings.adminSystem.registration.modes.open.description'),
    },
    {
      value: 'approval',
      label: t('settings.adminSystem.registration.modes.approval.label'),
      description: t('settings.adminSystem.registration.modes.approval.description'),
    },
  ]

  return (
    <SettingsSection
      title={t('settings.adminSystem.registration.title')}
      description={t('settings.adminSystem.registration.description')}
    >
      <div className="space-y-3">
        <label className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
          {t('settings.adminSystem.registration.modeLabel')}
        </label>
        <div className="space-y-2">
          {REGISTRATION_MODES.map(mode => (
            <label
              key={mode.value}
              className={`flex items-start gap-3 p-3 rounded-lg border cursor-pointer transition-colors ${
                registrationMode === mode.value
                  ? 'border-accent-400 bg-accent-DEFAULT/10 dark:bg-accent-DEFAULT/15 dark:border-accent-600'
                  : 'border-neutral-200 dark:border-neutral-700 hover:border-neutral-300 dark:hover:border-neutral-600'
              } ${isLocked(settings, 'registration', 'mode') ? 'opacity-50 cursor-not-allowed' : ''}`}
            >
              <input
                type="radio"
                name="registration_mode"
                value={mode.value}
                checked={registrationMode === mode.value}
                onChange={() => setRegistrationMode(mode.value)}
                disabled={isLocked(settings, 'registration', 'mode')}
                className="mt-0.5 accent-accent-DEFAULT"
              />
              <div>
                <span className="text-sm font-medium text-neutral-900 dark:text-neutral-100">{mode.label}</span>
                <p className="text-xs text-neutral-600 dark:text-neutral-300">{mode.description}</p>
              </div>
            </label>
          ))}
        </div>
        {isLocked(settings, 'registration', 'mode') && <LockedHint fieldKey="registration.mode" />}
        {registrationMode === 'open' && !smtpConfigured && (
          <div className="flex items-start gap-2 p-3 rounded-lg bg-amber-50 dark:bg-amber-900/20 border border-amber-200 dark:border-amber-700">
            <span className="text-amber-500 flex-shrink-0 mt-0.5">⚠</span>
            <p className="text-sm text-amber-700 dark:text-amber-400">
              {t('settings.adminSystem.registration.openNeedsSmtp')}
            </p>
          </div>
        )}
      </div>

      <div className="grid grid-cols-1 sm:grid-cols-2 gap-4 pt-2">
        <LabeledInput
          label={t('settings.adminSystem.registration.appName')}
          value={appName}
          onChange={setAppName}
          placeholder="Skadia"
          disabled={isLocked(settings, 'app', 'name')}
          fieldKey="app.name"
          lockedHint
        />
        <div className="space-y-1">
          <label className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
            {t('settings.adminSystem.registration.appUrl')}
          </label>
          <input
            type="text"
            value={appUrl}
            onChange={e => setAppUrl(e.target.value)}
            placeholder="https://skadia.example.com"
            disabled={isLocked(settings, 'app', 'url')}
            className={`${AUTH_INPUT_CLASS} ${isLocked(settings, 'app', 'url') ? 'opacity-50 cursor-not-allowed' : ''}`}
          />
          {isLocked(settings, 'app', 'url') && <LockedHint fieldKey="app.url" />}
          {!isLocked(settings, 'app', 'url') &&
            (getField(settings, 'app', 'url').unavailable || getField(settings, 'app', 'url').invalid) && (
              <p role="alert" className="text-xs text-red-600 dark:text-red-400 mt-1">
                {t(
                  getField(settings, 'app', 'url').invalid
                    ? 'settings.adminSystem.registration.appUrlInvalid'
                    : 'settings.adminSystem.registration.appUrlUnavailable',
                )}
              </p>
            )}
          {appUrlChanged && !isLocked(settings, 'app', 'url') && (
            <div className="flex items-start gap-2 p-2 rounded-lg bg-amber-50 dark:bg-amber-900/20 border border-amber-200 dark:border-amber-700 mt-1">
              <span className="text-amber-500 flex-shrink-0">⚠</span>
              <p className="text-xs text-amber-700 dark:text-amber-400">
                {t('settings.adminSystem.registration.oauthRedirectHint')}
                {originalAppUrl.startsWith('https://') && (appUrl.startsWith('http://') || appUrl === '') && (
                  <span className="block mt-1">{t('settings.adminSystem.registration.httpsRollbackHint')}</span>
                )}
              </p>
            </div>
          )}
        </div>
      </div>

      <div className="pt-2 border-t border-neutral-100 dark:border-neutral-800 space-y-1">
        <div className="flex items-center justify-between gap-4">
          <div>
            <p className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
              {t('admin.system.apiKeys.toggleLabel')}
            </p>
            <p className="text-xs text-neutral-500 dark:text-neutral-400">
              {t('admin.system.apiKeys.toggleDescription')}
            </p>
          </div>
          <Toggle
            checked={apiKeysEnabled}
            onChange={setApiKeysEnabled}
            disabled={isLocked(settings, 'auth', 'api_keys_enabled')}
            aria-label={t('admin.system.apiKeys.toggleLabel')}
          />
        </div>
        {isLocked(settings, 'auth', 'api_keys_enabled') && <LockedHint fieldKey="auth.api_keys_enabled" />}
      </div>

      <SectionActions onSave={handleSave} onReset={handleReset} saving={saving} />
      {confirmHttpsSwitch && (
        <ConfirmModal
          title={t('settings.adminSystem.registration.httpsSwitch.title')}
          message={t('settings.adminSystem.registration.httpsSwitch.message', { url: appUrl })}
          confirmLabel={t('settings.adminSystem.registration.httpsSwitch.confirm')}
          confirmClass="bg-accent-DEFAULT hover:bg-accent-600"
          onConfirm={() => {
            setConfirmHttpsSwitch(false)
            void save()
          }}
          onClose={() => setConfirmHttpsSwitch(false)}
        />
      )}
    </SettingsSection>
  )
}
