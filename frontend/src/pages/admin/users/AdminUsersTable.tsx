import { useTranslation } from 'react-i18next'
import { Loader2 } from 'lucide-react'
import type { AdminUser } from '@/api/auth'
import { fmtTs } from './adminUserPresentation'
import { UserActionsMenu, type AdminUserAction } from './UserActionsMenu'

const REGISTRATION_SOURCE_KEYS = new Set(['admin', 'registration', 'invite', 'oauth_google', 'oauth_github'])

function StatusBadge({ user }: { user: AdminUser }) {
  const { t } = useTranslation()
  if (user.deleted_at) {
    return (
      <span className="inline-flex items-center rounded px-2 py-0.5 text-xs font-medium bg-red-500/10 text-red-600 dark:text-red-400">
        {t('adminUsers.status.deleted')}
      </span>
    )
  }
  if (!user.is_active && user.pending_approval) {
    return (
      <span className="inline-flex items-center rounded px-2 py-0.5 text-xs font-medium bg-blue-500/10 text-blue-600 dark:text-blue-400">
        {t('adminUsers.status.pending')}
      </span>
    )
  }
  if (!user.is_active) {
    return (
      <span className="inline-flex items-center rounded px-2 py-0.5 text-xs font-medium bg-amber-500/10 text-amber-600 dark:text-amber-400">
        {t('adminUsers.status.inactive')}
      </span>
    )
  }
  return (
    <span className="inline-flex items-center rounded px-2 py-0.5 text-xs font-medium bg-green-500/10 text-green-600 dark:text-green-400">
      {t('adminUsers.status.active')}
    </span>
  )
}

function SourceBadge({ source }: { source: string }) {
  const { t } = useTranslation()
  const label = REGISTRATION_SOURCE_KEYS.has(source)
    ? t(`adminUsers.registrationSources.${source}`)
    : t('adminUsers.registrationSources.unknown')
  return (
    <span className="inline-flex items-center rounded px-2 py-0.5 text-xs font-medium bg-blue-500/10 text-blue-600 dark:text-blue-400">
      {label}
    </span>
  )
}

export function AdminUsersTable({
  users,
  isLoading,
  isError,
  currentUserId,
  hotfolderGlobalMode,
  onAction,
}: {
  users: AdminUser[]
  isLoading: boolean
  isError: boolean
  currentUserId: string
  hotfolderGlobalMode: string
  onAction: (user: AdminUser, action: AdminUserAction) => void
}) {
  const { t } = useTranslation()
  return (
    <div className="overflow-x-auto rounded-lg border border-neutral-200 dark:border-neutral-700">
      <table className="w-full text-sm">
        <thead className="bg-neutral-50 dark:bg-neutral-900">
          <tr>
            <th className="px-4 py-3 text-left font-medium text-neutral-500">{t('adminUsers.table.user')}</th>
            <th className="px-4 py-3 text-left font-medium text-neutral-500">{t('adminUsers.table.email')}</th>
            <th className="px-4 py-3 text-left font-medium text-neutral-500">{t('adminUsers.table.status')}</th>
            <th className="px-4 py-3 text-left font-medium text-neutral-500">{t('adminUsers.table.source')}</th>
            <th className="px-4 py-3 text-left font-medium text-neutral-500">{t('adminUsers.table.lastLogin')}</th>
            <th className="px-4 py-3 text-left font-medium text-neutral-500">{t('adminUsers.table.created')}</th>
            <th className="px-4 py-3 text-right font-medium text-neutral-500">{t('adminUsers.table.actions')}</th>
          </tr>
        </thead>
        <tbody className="divide-y divide-neutral-100 dark:divide-neutral-800">
          {isLoading && (
            <tr>
              <td colSpan={7} className="px-4 py-8 text-center text-neutral-500">
                <div className="flex items-center justify-center gap-2">
                  <Loader2 className="h-4 w-4 animate-spin" />
                  {t('adminUsers.table.loading')}
                </div>
              </td>
            </tr>
          )}
          {isError && (
            <tr>
              <td colSpan={7} className="px-4 py-8 text-center text-red-500">
                {t('adminUsers.table.loadError')}
              </td>
            </tr>
          )}
          {!isLoading && !isError && users.length === 0 && (
            <tr>
              <td colSpan={7} className="px-4 py-8 text-center text-neutral-500">
                {t('adminUsers.table.empty')}
              </td>
            </tr>
          )}
          {users.map(user => {
            const isDeleted = user.deleted_at != null
            return (
              <tr
                key={user.id}
                className={`hover:bg-neutral-50 dark:hover:bg-neutral-800/50 ${isDeleted ? 'opacity-60' : ''}`}
              >
                {/* Username + Admin badge */}
                <td className="px-4 py-3">
                  <div className="flex items-center gap-2">
                    <span
                      className={`font-medium text-neutral-800 dark:text-neutral-200 ${isDeleted ? 'line-through' : ''}`}
                    >
                      {user.username}
                    </span>
                    {user.is_admin && (
                      <span className="inline-flex items-center rounded px-1.5 py-0.5 text-[10px] font-bold uppercase tracking-wide bg-violet-500/10 text-violet-600 dark:text-violet-400">
                        {t('adminUsers.badges.admin')}
                      </span>
                    )}
                    {!user.email_verified && !isDeleted && (
                      <span
                        className="inline-flex items-center rounded px-1.5 py-0.5 text-[10px] font-medium bg-amber-500/10 text-amber-600 dark:text-amber-400"
                        title={t('adminUsers.badges.emailUnverified')}
                      >
                        {t('adminUsers.badges.unverified')}
                      </span>
                    )}
                    {user.hotfolder_enabled && !isDeleted && (
                      <span
                        className="inline-flex items-center rounded px-1.5 py-0.5 text-[10px] font-medium bg-orange-500/10 text-orange-600 dark:text-orange-400"
                        title={t('adminUsers.badges.hotfolderActive')}
                      >
                        {t('adminUsers.badges.hotfolder')}
                      </span>
                    )}
                  </div>
                  {user.display_name && user.display_name !== user.username && (
                    <div className={`text-xs text-neutral-500 ${isDeleted ? 'line-through' : ''}`}>
                      {user.display_name}
                    </div>
                  )}
                </td>

                {/* Email */}
                <td className={`px-4 py-3 text-neutral-600 dark:text-neutral-400 ${isDeleted ? 'line-through' : ''}`}>
                  {user.email}
                </td>

                {/* Status */}
                <td className="px-4 py-3">
                  <StatusBadge user={user} />
                </td>

                {/* Registration source */}
                <td className="px-4 py-3">
                  <SourceBadge source={user.registration_source} />
                </td>

                {/* Last login */}
                <td className="whitespace-nowrap px-4 py-3 text-xs text-neutral-600 dark:text-neutral-400">
                  {fmtTs(user.last_login_at)}
                </td>

                {/* Created + deleted info */}
                <td className="whitespace-nowrap px-4 py-3 text-xs text-neutral-600 dark:text-neutral-400">
                  {fmtTs(user.created_at)}
                  {isDeleted && (
                    <div className="text-red-500 mt-0.5">
                      {t('adminUsers.table.deletedAt', { date: fmtTs(user.deleted_at) })}
                    </div>
                  )}
                </td>

                {/* Actions */}
                <td className="px-4 py-3 text-right">
                  <UserActionsMenu
                    user={user}
                    currentUserId={currentUserId}
                    hotfolderGlobalMode={hotfolderGlobalMode}
                    onAction={action => onAction(user, action)}
                  />
                </td>
              </tr>
            )
          })}
        </tbody>
      </table>
    </div>
  )
}
