import { useState, useEffect } from 'react'
import { useTranslation } from 'react-i18next'
import { SettingsSection } from '@/components/ui/SettingsSection'
import { useToast } from '@/lib/toast'
import { AUTH_INPUT_CLASS } from '@/pages/auth/styles'
import { putAdminSettings, type SettingsResponse } from '@/api/adminSettings'
import { getField, getValue, isLocked } from './settingsValues'
import {
  LockedHint,
  SectionActions,
  STATUS_BADGE_GREEN,
  STATUS_BADGE_GRAY,
  STATUS_DOT_GREEN,
  STATUS_DOT_GRAY,
} from './controls'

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

export function SocialLoginSection({ settings, onSaved }: SocialLoginSectionProps) {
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
