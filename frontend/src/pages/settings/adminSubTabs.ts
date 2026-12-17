export const ADMIN_SUB_TABS = [
  { id: 'users' as const, labelKey: 'settings.adminTabs.users' },
  { id: 'status' as const, labelKey: 'settings.adminTabs.status' },
  { id: 'storage' as const, labelKey: 'settings.adminTabs.storage' },
  { id: 'system' as const, labelKey: 'settings.adminTabs.system' },
  { id: 'library' as const, labelKey: 'admin.library.title' },
  { id: 'data' as const, labelKey: 'settings.adminTabs.data' },
  { id: 'tasks' as const, labelKey: 'settings.adminTabs.tasks' },
  { id: 'layers' as const, labelKey: 'settings.adminTabs.layers' },
] as const

export type AdminSubTab = (typeof ADMIN_SUB_TABS)[number]['id']

const VALID_SUBS = new Set<AdminSubTab>(['users', 'status', 'storage', 'system', 'library', 'data', 'tasks', 'layers'])

/** Former section ids that now live in another sub-tab. */
export const ADMIN_SUB_TAB_REDIRECTS: Record<string, AdminSubTab> = { maps: 'data' }

export function resolveAdminSubTab(rawSection: string | null): AdminSubTab {
  const section = (rawSection ? ADMIN_SUB_TAB_REDIRECTS[rawSection] : undefined) ?? rawSection
  return VALID_SUBS.has(section as AdminSubTab) ? (section as AdminSubTab) : 'users'
}
