import { useTranslation } from 'react-i18next'
import {
  MoreHorizontal,
  Shield,
  ShieldOff,
  ShieldCheck,
  ShieldX,
  KeyRound,
  Monitor,
  Ban,
  FolderOpen,
  FolderX,
  FolderEdit,
  Trash2,
} from 'lucide-react'
import type { AdminUser } from '@/api/auth'
import {
  DropdownMenu,
  DropdownMenuTrigger,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
} from '@/components/ui/dropdown-menu'

export type AdminUserAction =
  | 'activate'
  | 'deactivate'
  | 'reset-password'
  | 'sessions'
  | 'revoke-sessions'
  | 'api-keys'
  | 'revoke-api-keys'
  | 'set-admin'
  | 'delete'
  | 'toggle-hotfolder'
  | 'library-dir'

export function UserActionsMenu({
  user,
  currentUserId,
  hotfolderGlobalMode,
  onAction,
}: {
  user: AdminUser
  currentUserId: string
  hotfolderGlobalMode: string
  onAction: (action: AdminUserAction) => void
}) {
  const { t } = useTranslation()
  const isDeleted = user.deleted_at != null
  const isSelf = user.id === currentUserId
  const hotfolderAvailable = hotfolderGlobalMode !== 'disabled'

  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <button
          className="cursor-pointer rounded p-1.5 text-neutral-500 hover:bg-neutral-100 hover:text-neutral-700 dark:hover:bg-neutral-800 dark:hover:text-neutral-300"
          title={t('adminUsers.table.actions')}
        >
          <MoreHorizontal className="h-4 w-4" />
        </button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="w-56">
        {!isDeleted && (
          <>
            {user.is_active ? (
              <DropdownMenuItem onClick={() => onAction('deactivate')} className="gap-2">
                <ShieldOff className="h-4 w-4 text-amber-500" />
                {t('adminUsers.actions.deactivate')}
              </DropdownMenuItem>
            ) : (
              <DropdownMenuItem onClick={() => onAction('activate')} className="gap-2">
                <Shield className="h-4 w-4 text-green-500" />
                {t('adminUsers.actions.activate')}
              </DropdownMenuItem>
            )}

            {/* Promote / Demote admin */}
            {user.is_admin ? (
              <DropdownMenuItem
                onClick={() => !isSelf && onAction('set-admin')}
                disabled={isSelf}
                className="gap-2"
                title={isSelf ? t('adminUsers.errors.cannot_demote_self') : undefined}
              >
                <ShieldX className="h-4 w-4 text-violet-500" />
                <span className={isSelf ? 'opacity-50' : ''}>{t('adminUsers.actions.demoteFromAdmin')}</span>
              </DropdownMenuItem>
            ) : (
              <DropdownMenuItem onClick={() => onAction('set-admin')} className="gap-2">
                <ShieldCheck className="h-4 w-4 text-violet-500" />
                {t('adminUsers.actions.promoteToAdmin')}
              </DropdownMenuItem>
            )}

            {/* Hotfolder toggle — only if global hotfolder mode is not disabled */}
            {hotfolderAvailable && (
              <DropdownMenuItem onClick={() => onAction('toggle-hotfolder')} className="gap-2">
                {user.hotfolder_enabled ? (
                  <>
                    <FolderX className="h-4 w-4 text-orange-500" />
                    {t('adminUsers.actions.disableHotfolder')}
                  </>
                ) : (
                  <>
                    <FolderOpen className="h-4 w-4 text-orange-500" />
                    {t('adminUsers.actions.enableHotfolder')}
                  </>
                )}
              </DropdownMenuItem>
            )}

            <DropdownMenuItem onClick={() => onAction('reset-password')} className="gap-2">
              <KeyRound className="h-4 w-4 text-amber-500" />
              {t('adminUsers.actions.resetPassword')}
            </DropdownMenuItem>

            <DropdownMenuItem onClick={() => onAction('library-dir')} className="gap-2">
              <FolderEdit className="h-4 w-4 text-blue-500" />
              {t('libraryLabels.labels.editLibraryDirMenuItem')}
            </DropdownMenuItem>
          </>
        )}

        <DropdownMenuItem onClick={() => onAction('sessions')} className="gap-2">
          <Monitor className="h-4 w-4 text-blue-500" />
          {t('adminUsers.actions.showSessions')}
        </DropdownMenuItem>

        {!isDeleted && (
          <DropdownMenuItem
            onClick={() => onAction('revoke-sessions')}
            className="gap-2 text-red-600 focus:text-red-600 dark:text-red-400 dark:focus:text-red-400"
          >
            <Ban className="h-4 w-4" />
            {t('adminUsers.actions.revokeSessions')}
          </DropdownMenuItem>
        )}

        <DropdownMenuItem onClick={() => onAction('api-keys')} className="gap-2">
          <KeyRound className="h-4 w-4 text-blue-500" />
          {t('admin.users.apiKeys.menuShow')}
        </DropdownMenuItem>

        {!isDeleted && (
          <DropdownMenuItem
            onClick={() => onAction('revoke-api-keys')}
            className="gap-2 text-red-600 focus:text-red-600 dark:text-red-400 dark:focus:text-red-400"
          >
            <Ban className="h-4 w-4" />
            {t('admin.users.apiKeys.menuRevokeAll')}
          </DropdownMenuItem>
        )}

        {!isDeleted && !isSelf && (
          <>
            <DropdownMenuSeparator />
            <DropdownMenuItem
              onClick={() => onAction('delete')}
              className="gap-2 text-red-600 focus:text-red-600 dark:text-red-400 dark:focus:text-red-400"
            >
              <Trash2 className="h-4 w-4" />
              {t('adminUsers.actions.delete')}
            </DropdownMenuItem>
          </>
        )}
      </DropdownMenuContent>
    </DropdownMenu>
  )
}
