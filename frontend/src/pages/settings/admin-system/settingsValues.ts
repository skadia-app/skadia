import { type SettingsResponse, type SettingField } from '@/api/adminSettings'

export function getField(settings: SettingsResponse | null, section: string, key: string): SettingField {
  return settings?.[section]?.[key] ?? { value: '', source: 'default' }
}

export function getValue(settings: SettingsResponse | null, section: string, key: string): string {
  return getField(settings, section, key).value ?? ''
}

export function isSmtpDeliveryConfigured(host: string, port: string, username: string, password: string, from: string) {
  const hasCredentials = username.trim() !== '' || password !== ''
  const credentialsComplete = !hasCredentials || (username.trim() !== '' && password !== '')
  return host.trim() !== '' && port.trim() !== '' && from.trim() !== '' && credentialsComplete
}

export function isLocked(settings: SettingsResponse | null, section: string, key: string): boolean {
  return getField(settings, section, key).locked === true
}

/** Whether a save may name the key: the server knows it and no environment variable locks it. */
export function canSave(settings: SettingsResponse | null, section: string, key: string): boolean {
  return settings?.[section]?.[key] !== undefined && !isLocked(settings, section, key)
}
