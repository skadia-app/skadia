import { type SettingsResponse, type SettingField } from '@/api/adminSettings'

export function getField(settings: SettingsResponse | null, section: string, key: string): SettingField {
  return settings?.[section]?.[key] ?? { value: '', source: 'default' }
}

export function getValue(settings: SettingsResponse | null, section: string, key: string): string {
  return getField(settings, section, key).value ?? ''
}

export interface SmtpValues {
  host: string
  port: string
  username: string
  password: string
  from: string
  tlsMode: string
  allowUnencryptedAuth: boolean
}

/**
 * Whether the username and the password cross the network without encryption. They do not when the mail server runs
 * on the same machine: the server has the same list of names (SMTPDeliveryConfig.localHost in settings/smtp.go).
 */
export function signsInUnencrypted({ host, username, tlsMode }: SmtpValues): boolean {
  return tlsMode === 'none' && username.trim() !== '' && !['localhost', '127.0.0.1', '::1'].includes(host.trim())
}

/** Whether the server can send with these values, like parseSMTPDeliveryConfig in settings/smtp.go. */
export function isSmtpDeliveryConfigured(values: SmtpValues): boolean {
  const { host, port, username, password, from, allowUnencryptedAuth } = values
  const credentialsComplete = (username.trim() !== '') === (password !== '')
  return (
    host.trim() !== '' &&
    port.trim() !== '' &&
    from.trim() !== '' &&
    credentialsComplete &&
    (!signsInUnencrypted(values) || allowUnencryptedAuth)
  )
}

export function isLocked(settings: SettingsResponse | null, section: string, key: string): boolean {
  return getField(settings, section, key).locked === true
}

/** Whether a save may name the key: the server knows it and no environment variable locks it. */
export function canSave(settings: SettingsResponse | null, section: string, key: string): boolean {
  return settings?.[section]?.[key] !== undefined && !isLocked(settings, section, key)
}
