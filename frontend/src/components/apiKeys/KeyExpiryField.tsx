import { type ReactNode, useMemo } from 'react'
import { useTranslation } from 'react-i18next'
import { AUTH_INPUT_CLASS } from '@/pages/auth/styles'
import { dateInputInDays, type KeyExpiry, type KeyExpiryOption, MAX_KEY_DAYS } from './keyExpiry'

interface KeyExpiryFieldProps {
  id: string
  value: KeyExpiry
  onChange: (next: KeyExpiry) => void
  /** Longest allowed lifetime; below the general limit a key must expire. */
  maxDays?: number
  disabled?: boolean
  /** Hint below the field. */
  children?: ReactNode
}

/** Chooses how long a new key is valid. */
export function KeyExpiryField({
  id,
  value,
  onChange,
  maxDays = MAX_KEY_DAYS,
  disabled,
  children,
}: KeyExpiryFieldProps) {
  const { t } = useTranslation()
  const minDate = useMemo(() => dateInputInDays(1), [])
  const maxDate = useMemo(() => dateInputInDays(maxDays), [maxDays])

  return (
    <div className="space-y-2">
      <label htmlFor={id} className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
        {t('account.apiKeys.create.expiryLabel')}
      </label>
      <select
        id={id}
        value={value.option}
        disabled={disabled}
        onChange={e => onChange({ ...value, option: e.target.value as KeyExpiryOption })}
        className={AUTH_INPUT_CLASS}
      >
        <option value="30">{t('account.apiKeys.expiry.days30')}</option>
        <option value="90">{t('account.apiKeys.expiry.days90')}</option>
        {maxDays >= 365 && <option value="365">{t('account.apiKeys.expiry.days365')}</option>}
        <option value="custom">{t('account.apiKeys.expiry.custom')}</option>
        {maxDays >= MAX_KEY_DAYS && <option value="never">{t('account.apiKeys.expiry.never')}</option>}
      </select>

      {value.option === 'custom' && (
        <input
          type="date"
          value={value.customDate}
          min={minDate}
          max={maxDate}
          disabled={disabled}
          onChange={e => onChange({ ...value, customDate: e.target.value })}
          aria-label={t('account.apiKeys.expiry.customDateLabel')}
          required
          className={AUTH_INPUT_CLASS}
        />
      )}
      {children}
    </div>
  )
}
