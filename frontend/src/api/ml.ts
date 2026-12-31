import { apiClient } from './client'

// ─── ML Status ───────────────────────────────────────────────────────────────

export interface MLStatus {
  available: boolean
}

export async function getMLStatus(): Promise<MLStatus> {
  return apiClient<MLStatus>('/ml/status')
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
