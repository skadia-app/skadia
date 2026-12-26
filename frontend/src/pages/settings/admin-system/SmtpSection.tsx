import { useState, useEffect } from 'react'
import { useTranslation } from 'react-i18next'
import { SettingsSection } from '@/components/ui/SettingsSection'
import { useToast } from '@/lib/toast'
import { putAdminSettings, sendTestEmail, type SettingsResponse } from '@/api/adminSettings'
import { getField, getValue, isSmtpDeliveryConfigured, isLocked } from './settingsValues'
import {
  LabeledInput,
  LabeledSelect,
  SectionActions,
  STATUS_BADGE_GREEN,
  STATUS_BADGE_GRAY,
  STATUS_DOT_GREEN,
  STATUS_DOT_GRAY,
} from './controls'

interface SmtpSectionProps {
  settings: SettingsResponse | null
  onSaved: () => void
}

export function SmtpSection({ settings, onSaved }: SmtpSectionProps) {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const [host, setHost] = useState('')
  const [port, setPort] = useState('587')
  const [username, setUsername] = useState('')
  const [password, setPassword] = useState('***')
  const [from, setFrom] = useState('')
  const [tlsMode, setTlsMode] = useState('starttls')
  const [saving, setSaving] = useState(false)
  const [testingEmail, setTestingEmail] = useState(false)

  useEffect(() => {
    if (!settings) return
    setHost(getValue(settings, 'smtp', 'host'))
    setPort(getValue(settings, 'smtp', 'port') || '587')
    setUsername(getValue(settings, 'smtp', 'username'))
    setPassword(getField(settings, 'smtp', 'password').has_value ? '***' : '')
    setFrom(getValue(settings, 'smtp', 'from'))
    setTlsMode(getValue(settings, 'smtp', 'tls') || 'starttls')
  }, [settings])

  const smtpConfigured = isSmtpDeliveryConfigured(host, port, username, password, from)

  async function handleSave() {
    setSaving(true)
    try {
      await putAdminSettings({
        'smtp.host': host || null,
        'smtp.port': port || null,
        'smtp.username': username || null,
        'smtp.password': password === '***' ? '***' : password || null,
        'smtp.from': from || null,
        'smtp.tls': tlsMode || null,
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
    setHost('')
    setPort('587')
    setUsername('')
    setPassword('')
    setFrom('')
    setTlsMode('starttls')
  }

  async function handleTestEmail() {
    setTestingEmail(true)
    try {
      await sendTestEmail()
      addToast({
        type: 'success',
        title: t('settings.adminSystem.smtp.testSent'),
        message: t('settings.adminSystem.smtp.checkInbox'),
      })
    } catch (err) {
      addToast({
        type: 'error',
        title: t('settings.adminSystem.smtp.testFailed'),
        message: err instanceof Error ? err.message : undefined,
        duration: 0,
      })
    } finally {
      setTestingEmail(false)
    }
  }

  return (
    <SettingsSection
      title={t('settings.adminSystem.smtp.title')}
      description={t('settings.adminSystem.smtp.description')}
    >
      <div className="flex items-center justify-between">
        <span className={smtpConfigured ? STATUS_BADGE_GREEN : STATUS_BADGE_GRAY}>
          <span className={smtpConfigured ? STATUS_DOT_GREEN : STATUS_DOT_GRAY} />
          {smtpConfigured ? t('common.configured') : t('common.notConfigured')}
        </span>
        <button
          type="button"
          onClick={handleTestEmail}
          disabled={!smtpConfigured || testingEmail}
          className="text-sm text-neutral-900 dark:text-neutral-100 underline decoration-accent-DEFAULT underline-offset-2 cursor-pointer transition-colors disabled:opacity-40 disabled:cursor-not-allowed"
        >
          {testingEmail ? t('settings.adminSystem.smtp.sending') : t('settings.adminSystem.smtp.sendTest')}
        </button>
      </div>

      <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
        <LabeledInput
          label={t('settings.adminSystem.smtp.host')}
          value={host}
          onChange={setHost}
          placeholder="smtp.example.com"
          disabled={isLocked(settings, 'smtp', 'host')}
          fieldKey="smtp.host"
          lockedHint
        />
        <LabeledInput
          label={t('settings.adminSystem.smtp.port')}
          type="number"
          value={port}
          onChange={setPort}
          placeholder="587"
          disabled={isLocked(settings, 'smtp', 'port')}
          fieldKey="smtp.port"
          lockedHint
        />
        <LabeledInput
          label={t('settings.adminSystem.smtp.username')}
          value={username}
          onChange={setUsername}
          placeholder="user@example.com"
          disabled={isLocked(settings, 'smtp', 'username')}
          fieldKey="smtp.username"
          lockedHint
        />
        <LabeledInput
          label={t('settings.adminSystem.smtp.password')}
          type="password"
          value={password}
          onChange={setPassword}
          placeholder="••••••••"
          disabled={isLocked(settings, 'smtp', 'password')}
          fieldKey="smtp.password"
          lockedHint
        />
        <LabeledInput
          label={t('settings.adminSystem.smtp.from')}
          type="email"
          value={from}
          onChange={setFrom}
          placeholder="noreply@example.com"
          disabled={isLocked(settings, 'smtp', 'from')}
          fieldKey="smtp.from"
          lockedHint
        />
        <LabeledSelect
          label={t('settings.adminSystem.smtp.tlsMode')}
          value={tlsMode}
          onChange={setTlsMode}
          disabled={isLocked(settings, 'smtp', 'tls')}
          fieldKey="smtp.tls"
          options={[
            { value: 'starttls', label: 'STARTTLS' },
            { value: 'ssl', label: 'SSL/TLS' },
            { value: 'none', label: t('settings.adminSystem.smtp.noEncryption') },
          ]}
        />
      </div>

      <SectionActions onSave={handleSave} onReset={handleReset} saving={saving} />
    </SettingsSection>
  )
}
