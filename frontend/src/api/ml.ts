import { apiClient } from './client'

// ─── ML Status ───────────────────────────────────────────────────────────────

export interface MLStatus {
  available: boolean
}

export async function getMLStatus(): Promise<MLStatus> {
  return apiClient<MLStatus>('/ml/status')
}

// ─── Notification / User Settings ────────────────────────────────────────────

export type NotifyKey = 'notify_enrichment' | 'notify_anomaly' | 'notify_gear' | 'notify_chat'

export type UserMLSettings = Record<NotifyKey, boolean>

export async function getUserMLSettings(): Promise<UserMLSettings> {
  return apiClient<UserMLSettings>('/settings/ml/user')
}

export async function updateUserMLSetting(key: NotifyKey, value: boolean): Promise<void> {
  await apiClient<void>(`/settings/ml/user/${key}`, {
    method: 'PUT',
    body: value,
  })
}

// ─── Devices ─────────────────────────────────────────────────────────────────

export interface Device {
  id: string
  platform: string
  device_name?: string | null
  created_at: string
}

export async function getDevices(): Promise<Device[]> {
  return apiClient<Device[]>('/devices')
}

export async function removeDevice(id: string): Promise<void> {
  await apiClient<void>(`/devices/${id}`, { method: 'DELETE' })
}
