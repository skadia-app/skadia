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
