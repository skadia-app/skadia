import { createContext, useContext } from 'react'
import { useTranslation } from 'react-i18next'
import { NO_DICTATION } from '@/lib/dictation/textField'
import { AUTH_INPUT_CLASS } from '@/pages/auth/styles'
import type { SettingsResponse } from '@/api/adminSettings'
import { getField } from './settingsValues'

export const STATUS_BADGE_GREEN =
  'inline-flex items-center gap-1.5 px-2.5 py-1 rounded-full text-xs font-medium bg-emerald-100 text-emerald-700 dark:bg-emerald-900/30 dark:text-emerald-400'
export const STATUS_BADGE_GRAY =
  'inline-flex items-center gap-1.5 px-2.5 py-1 rounded-full text-xs font-medium bg-neutral-100 text-neutral-500 dark:bg-neutral-800 dark:text-neutral-400'
export const STATUS_DOT_GREEN = 'h-2 w-2 rounded-full bg-emerald-500'
export const STATUS_DOT_GRAY = 'h-2 w-2 rounded-full bg-neutral-400'

export const RESET_LINK_CLASS =
  'text-xs text-neutral-400 hover:text-neutral-600 dark:hover:text-neutral-300 cursor-pointer transition-colors underline-offset-2 hover:underline'
export const SAVE_BTN_CLASS =
  'px-4 py-2 rounded-lg bg-accent-DEFAULT hover:bg-accent-600 text-white text-sm font-medium cursor-pointer transition-colors disabled:opacity-50 disabled:cursor-not-allowed'
export const SECONDARY_BTN_CLASS =
  'px-3 py-1.5 rounded border border-neutral-300 dark:border-neutral-700 text-sm text-neutral-700 dark:text-neutral-200 hover:bg-neutral-100 dark:hover:bg-neutral-800 cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed transition-colors'

const ENV_VAR_NAMES: Record<string, string> = {
  'smtp.host': 'SMTP_HOST',
  'smtp.port': 'SMTP_PORT',
  'smtp.username': 'SMTP_USERNAME',
  'smtp.password': 'SMTP_PASSWORD',
  'smtp.from': 'SMTP_FROM',
  'smtp.tls': 'SMTP_TLS',
  'smtp.allow_unencrypted_auth': 'SMTP_ALLOW_UNENCRYPTED_AUTH',
  'app.name': 'APP_NAME',
  'app.url': 'APP_URL',
  'registration.mode': 'REGISTRATION_MODE',
  'auth.api_keys_enabled': 'AUTH_API_KEYS_ENABLED',
  'social.strava_client_id': 'STRAVA_CLIENT_ID',
  'social.strava_client_secret': 'STRAVA_CLIENT_SECRET',
  'social.google_client_id': 'GOOGLE_CLIENT_ID',
  'social.google_client_secret': 'GOOGLE_CLIENT_SECRET',
  'hotfolder.mode': 'HOTFOLDER_MODE',
  'library.sync_enabled': 'LIBRARY_SYNC_ENABLED',
  'library.sync_auto_import': 'LIBRARY_SYNC_AUTO_IMPORT',
  'timescale.compression': 'TIMESCALEDB_COMPRESSION',
}

// The loaded settings, so that a locked hint can name the variable the server
// reports as locking the field.
export const AdminSettingsContext = createContext<SettingsResponse | null>(null)

interface LockedHintProps {
  fieldKey: string
}

export function LockedHint({ fieldKey }: LockedHintProps) {
  const { t } = useTranslation()
  const settings = useContext(AdminSettingsContext)
  const dot = fieldKey.indexOf('.')
  const field = getField(settings, fieldKey.slice(0, dot), fieldKey.slice(dot + 1))
  const reported = field.env_var
  const varName = reported || ENV_VAR_NAMES[fieldKey] || fieldKey.toUpperCase().replace(/\./g, '_')
  if (field.invalid) {
    return (
      <p role="alert" className="text-xs text-red-600 dark:text-red-400 mt-1">
        {t('settings.adminSystem.lockedHint.invalid', { envVar: varName })}
      </p>
    )
  }
  return (
    <p className="text-xs text-neutral-400 dark:text-neutral-500 mt-1">
      {t('settings.adminSystem.lockedHint.before')} <code className="font-mono">{varName}</code>{' '}
      {t('settings.adminSystem.lockedHint.after')}
    </p>
  )
}

interface LabeledInputProps {
  label: string
  type?: string
  value: string
  onChange: (val: string) => void
  disabled?: boolean
  placeholder?: string
  fieldKey: string
  lockedHint?: boolean
}

export function LabeledInput({
  label,
  type = 'text',
  value,
  onChange,
  disabled,
  placeholder,
  fieldKey,
  lockedHint,
}: LabeledInputProps) {
  return (
    <div className="space-y-1">
      <label className="text-sm font-medium text-neutral-700 dark:text-neutral-300">{label}</label>
      <input
        type={type}
        value={value}
        onChange={e => onChange(e.target.value)}
        {...NO_DICTATION}
        disabled={disabled}
        placeholder={placeholder}
        className={`${AUTH_INPUT_CLASS} ${disabled ? 'opacity-50 cursor-not-allowed' : ''}`}
      />
      {lockedHint && disabled && <LockedHint fieldKey={fieldKey} />}
    </div>
  )
}

interface LabeledSelectProps {
  label: string
  value: string
  onChange: (val: string) => void
  disabled?: boolean
  options: { value: string; label: string }[]
  fieldKey: string
}

export function LabeledSelect({ label, value, onChange, disabled, options, fieldKey }: LabeledSelectProps) {
  return (
    <div className="space-y-1">
      <label className="text-sm font-medium text-neutral-700 dark:text-neutral-300">{label}</label>
      <select
        value={value}
        onChange={e => onChange(e.target.value)}
        disabled={disabled}
        className={`${AUTH_INPUT_CLASS} ${disabled ? 'opacity-50 cursor-not-allowed' : ''}`}
      >
        {options.map(opt => (
          <option key={opt.value} value={opt.value}>
            {opt.label}
          </option>
        ))}
      </select>
      {disabled && <LockedHint fieldKey={fieldKey} />}
    </div>
  )
}

interface SectionActionsProps {
  onSave: () => void
  onReset: () => void
  saving: boolean
}

export function SectionActions({ onSave, onReset, saving }: SectionActionsProps) {
  const { t } = useTranslation()
  return (
    <div className="flex items-center justify-between pt-2">
      <button type="button" onClick={onReset} className={RESET_LINK_CLASS}>
        {t('settings.adminSystem.actions.reset')}
      </button>
      <button type="button" onClick={onSave} disabled={saving} className={SAVE_BTN_CLASS}>
        {saving ? t('common.saving') : t('common.save')}
      </button>
    </div>
  )
}
