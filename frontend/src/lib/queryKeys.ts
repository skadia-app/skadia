import type { QueryClient } from '@tanstack/react-query'

/** Query key of the admin settings, shared by the settings pages and the dialogs that read or change a setting. */
export const ADMIN_SETTINGS_KEY = ['admin-settings'] as const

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
