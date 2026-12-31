import { useCallback, useEffect } from 'react'
import { Link, useSearchParams } from 'react-router-dom'
import { useTranslation } from 'react-i18next'
import AdminStorageDashboard from '@/components/AdminStorageDashboard'
import { AdminLibrarySettingsTab } from '@/components/AdminLibrarySettingsTab'
import AdminUsersPage from '@/pages/admin/AdminUsersPage'
import AdminSystemTab from '@/pages/settings/AdminSystemTab'
import AdminSystemStatusTab from '@/pages/settings/AdminSystemStatusTab'
import AdminDataSubTab from '@/pages/settings/AdminDataSubTab'
import AdminMapLayersSubTab from '@/pages/settings/AdminMapLayersSubTab'
import AdminTasksSubTab from '@/pages/settings/AdminTasksSubTab'
import {
  ADMIN_SUB_TAB_REDIRECTS,
  ADMIN_SUB_TABS,
  type AdminSubTab,
  resolveAdminSubTab,
} from '@/pages/settings/adminSubTabs'

export default function AdminSettingsTab({ hideSubTabBar = false }: { hideSubTabBar?: boolean }) {
  const { t } = useTranslation()
  const [searchParams, setSearchParams] = useSearchParams()
  const rawSection = searchParams.get('section')
  const redirect = rawSection ? ADMIN_SUB_TAB_REDIRECTS[rawSection] : undefined
  const activeSubTab: AdminSubTab = resolveAdminSubTab(rawSection)

  // Old links (e.g. `section=maps`) are rewritten to their new sub-tab.
  useEffect(() => {
    if (!redirect) return
    setSearchParams(
      prev => {
        const next = new URLSearchParams(prev)
        next.set('section', redirect)
        return next
      },
      { replace: true },
    )
  }, [redirect, setSearchParams])

  const setSubTab = useCallback(
    (sub: AdminSubTab) => {
      setSearchParams(
        prev => {
          const next = new URLSearchParams(prev)
          if (sub === 'users') next.delete('section')
          else next.set('section', sub)
          return next
        },
        { replace: true },
      )
    },
    [setSearchParams],
  )

  return (
    <div className="space-y-6">
      {!hideSubTabBar && (
        <div className="flex gap-1 p-1 bg-neutral-100 dark:bg-neutral-800/50 rounded-lg w-fit">
          {ADMIN_SUB_TABS.map(tab => (
            <button
              key={tab.id}
              onClick={() => setSubTab(tab.id)}
              className={`px-3 py-1 rounded-md text-sm font-medium cursor-pointer transition-colors ${
                activeSubTab === tab.id
                  ? 'bg-white dark:bg-neutral-700 text-neutral-900 dark:text-neutral-100 shadow-sm'
                  : 'text-neutral-500 dark:text-neutral-400 hover:text-neutral-700 dark:hover:text-neutral-200'
              }`}
            >
              {t(tab.labelKey)}
            </button>
          ))}
        </div>
      )}

      {activeSubTab === 'users' && (
        <div className="space-y-4">
          <div className="flex justify-end">
            <Link to="/admin/audit-log" className="text-sm text-accent-DEFAULT hover:underline">
              {t('adminAuditLog.title')}
            </Link>
          </div>
          <AdminUsersPage />
        </div>
      )}
      {activeSubTab === 'status' && <AdminSystemStatusTab />}
      {activeSubTab === 'storage' && <AdminStorageDashboard />}
      {activeSubTab === 'system' && <AdminSystemTab />}
      {activeSubTab === 'library' && <AdminLibrarySettingsTab />}
      {activeSubTab === 'data' && <AdminDataSubTab />}
      {activeSubTab === 'tasks' && <AdminTasksSubTab />}
      {activeSubTab === 'layers' && <AdminMapLayersSubTab />}
    </div>
  )
}
