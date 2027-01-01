import type { QueryClient } from '@tanstack/react-query'

/** Query key of the admin settings, shared by the settings pages and the dialogs that read or change a setting. */
export const ADMIN_SETTINGS_KEY = ['admin-settings'] as const
export const ADMIN_STORAGE_DASHBOARD_KEY = ['admin-storage-dashboard'] as const

/** Query key of the keys that the stored passwords and API keys need. */
export const ADMIN_ENCRYPTION_KEY = ['admin-encryption'] as const

/** The connection of the account to its Garmin account. */
export const GARMIN_CONNECTION_KEY = ['garmin-connection'] as const

export const SPORT_COLORS_KEY = ['sport-colors'] as const
export const SPORT_TYPE_STATS_KEY = ['sport-type-stats'] as const

/** An account import can change both the palette and the sports available to edit. */
export function invalidateImportedSportSettings(client: QueryClient) {
  void client.invalidateQueries({ queryKey: SPORT_COLORS_KEY })
  void client.invalidateQueries({ queryKey: SPORT_TYPE_STATS_KEY })
}

/** Equipment reads outside the workshop that show usage, costs, state or assignments. */
export const GEAR_READ_KEYS = [
  'gear',
  'gear-list',
  'gear-detail',
  'gear-costs',
  'chain-rotation',
  'maintenance-alerts',
] as const

/** Reads equipment again after its activities changed, in the workshop and outside it. */
export function invalidateGearReads(client: QueryClient) {
  for (const key of [...GEAR_READ_KEYS, 'workshop']) void client.invalidateQueries({ queryKey: [key] })
}
