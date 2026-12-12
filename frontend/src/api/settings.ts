import { apiClient } from './client'
import type { UserProfile, WeatherPrefs } from './types'

export interface HotfolderSettings {
  can_edit: boolean
  hotfolder_active: boolean
  hotfolder_path: string
  hotfolder_enabled: boolean
}

export interface HotfolderImport {
  id: string
  filename: string
  status: string
  created_at: string
}

export interface RenamePreviewItem {
  old_path: string
  new_path: string
}

export interface RenameResult {
  succeeded: number
  failed: number
}

export async function getHotfolderSettings(): Promise<HotfolderSettings> {
  return apiClient<HotfolderSettings>('/settings/hotfolder')
}

export async function updateHotfolderSettings(enabled: boolean): Promise<HotfolderSettings> {
  return apiClient<HotfolderSettings>('/settings/hotfolder', { method: 'PUT', body: { hotfolder_enabled: enabled } })
}

export async function previewRename(schema: string): Promise<RenamePreviewItem[]> {
  return apiClient<RenamePreviewItem[]>('/shadow-fs/preview-rename', {
    method: 'POST',
    body: { new_schema: schema },
  })
}

export async function executeRename(items: RenamePreviewItem[]): Promise<RenameResult> {
  return apiClient<RenameResult>('/shadow-fs/execute-rename', {
    method: 'POST',
    body: items,
  })
}

export async function getHotfolderImports(): Promise<HotfolderImport[]> {
  return apiClient<HotfolderImport[]>('/hotfolder/imports?limit=5')
}

export interface HeatmapSettings {
  sampling_interval_m: number
  teleport_threshold_m: number
  teleport_filter_map: boolean
  teleport_filter_activity: boolean
}

export async function getHeatmapSettings(): Promise<HeatmapSettings> {
  return apiClient<HeatmapSettings>('/settings/heatmap')
}

export async function updateHeatmapSettings(settings: HeatmapSettings): Promise<HeatmapSettings> {
  return apiClient<HeatmapSettings>('/settings/heatmap', { method: 'PUT', body: settings })
}

export async function getUserProfile(): Promise<UserProfile> {
  return apiClient<UserProfile>('/settings/profile')
}

export async function updateUserProfile(data: Partial<UserProfile>): Promise<UserProfile> {
  return apiClient<UserProfile>('/settings/profile', { method: 'PATCH', body: data })
}

export async function getWeatherSettings(): Promise<WeatherPrefs> {
  return apiClient<WeatherPrefs>('/settings/weather')
}

export async function updateWeatherSettings(prefs: WeatherPrefs): Promise<WeatherPrefs> {
  return apiClient<WeatherPrefs>('/settings/weather', { method: 'PATCH', body: prefs })
}

// SettingsLimits holds user-facing system-wide limits exposed via the public
// /api/v1/settings/limits endpoint (jwtAuth, not admin).
export interface SettingsLimits {
  user_map_layer_limit: number
  user_map_layer_rate_limit_per_10min: number
}

export async function getSettingsLimits(): Promise<SettingsLimits> {
  return apiClient<SettingsLimits>('/settings/limits')
}
