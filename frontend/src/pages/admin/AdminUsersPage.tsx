import { useState, useCallback } from 'react'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import {
  getAdminUsers,
  adminActivateUser,
  adminDeactivateUser,
  adminRevokeUserSessions,
  adminRevokeAllUserAPIKeys,
  adminSetUserAdmin,
  adminSetUserHotfolder,
  getMe,
  type AdminUser,
} from '@/api/auth'
import { getAdminSettings } from '@/api/adminSettings'
import { useDebounce } from '@/lib/useDebounce'
import { ADMIN_SETTINGS_KEY } from '@/lib/queryKeys'
import { useToast } from '@/lib/toast'
import ConfirmModal from '@/components/ConfirmModal'
import { Search, Plus } from 'lucide-react'

import { CreateUserDialog } from './users/CreateUserDialog'
import { ResetPasswordDialog } from './users/ResetPasswordDialog'

import { getAdminErrorMessage } from './users/adminUserPresentation'
import { SessionsDialog } from './users/SessionsDialog'
import { UserApiKeysDialog } from './users/UserApiKeysDialog'

import { DeleteUserDialog } from './users/DeleteUserDialog'
import { UserLibraryDirDialog } from './users/UserLibraryDirDialog'

import { AdminUsersTable } from './users/AdminUsersTable'
import type { AdminUserAction } from './users/UserActionsMenu'

const PAGE_SIZE = 50

// ── Main Page ───────────────────────────────────────────────────────────────

// Mutation behind a confirm dialog in the user list: toast, refresh the list
// and close the dialog either way.
function useConfirmMutation(fn: (id: string) => Promise<unknown>, successTitle: string, onSettled: () => void) {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: fn,
    onSuccess: () => {
      addToast({ type: 'success', title: successTitle })
      queryClient.invalidateQueries({ queryKey: ['admin-users'] })
      onSettled()
    },
    onError: (err: Error) => {
      addToast({ type: 'error', title: getAdminErrorMessage(err.message, t), duration: 0 })
      onSettled()
    },
  })
}

export default function AdminUsersPage() {
  const { t } = useTranslation()
  const [searchInput, setSearchInput] = useState('')
  const debouncedSearch = useDebounce(searchInput, 300)
  const [statusFilter, setStatusFilter] = useState('active')
  const [offset, setOffset] = useState(0)

  // Dialogs
  const [showCreateDialog, setShowCreateDialog] = useState(false)
  const [resetPasswordUser, setResetPasswordUser] = useState<AdminUser | null>(null)
  const [sessionsUser, setSessionsUser] = useState<AdminUser | null>(null)
  const [apiKeysUser, setApiKeysUser] = useState<AdminUser | null>(null)
  const [deleteUser, setDeleteUser] = useState<AdminUser | null>(null)
  const [libraryDirUser, setLibraryDirUser] = useState<AdminUser | null>(null)
  const [confirmAction, setConfirmAction] = useState<{
    type: 'activate' | 'deactivate' | 'revoke-sessions' | 'revoke-api-keys' | 'set-admin' | 'toggle-hotfolder'
    user: AdminUser
  } | null>(null)

  const queryClient = useQueryClient()
  const { addToast } = useToast()

  const { data, isLoading, isError } = useQuery({
    queryKey: ['admin-users', debouncedSearch, statusFilter, offset],
    queryFn: () =>
      getAdminUsers({
        search: debouncedSearch || undefined,
        status: statusFilter,
        limit: PAGE_SIZE,
        offset,
      }),
  })

  // Current user (to detect self)
  const { data: me } = useQuery({
    queryKey: ['me'],
    queryFn: getMe,
    staleTime: 60_000,
  })
  const currentUserId = me?.user_id ?? ''

  // Global hotfolder mode (to conditionally show hotfolder toggle)
  const { data: adminSettings } = useQuery({
    queryKey: ADMIN_SETTINGS_KEY,
    queryFn: getAdminSettings,
    staleTime: 60_000,
  })
  const hotfolderGlobalMode =
    (adminSettings?.hotfolder as Record<string, { value: string }> | undefined)?.mode?.value ?? 'disabled'

  const users: AdminUser[] = data?.users ?? []
  const total: number = data?.total ?? 0
  const currentPage = Math.floor(offset / PAGE_SIZE) + 1
  const totalPages = Math.max(1, Math.ceil(total / PAGE_SIZE))

  // Reset offset when filters change
  const handleSearchChange = useCallback((value: string) => {
    setSearchInput(value)
    setOffset(0)
  }, [])

  const handleStatusChange = useCallback((value: string) => {
    setStatusFilter(value)
    setOffset(0)
  }, [])

  // ── Mutations ──

  const closeConfirm = () => setConfirmAction(null)
  const activateMutation = useConfirmMutation(adminActivateUser, t('adminUsers.toasts.activated'), closeConfirm)
  const deactivateMutation = useConfirmMutation(adminDeactivateUser, t('adminUsers.toasts.deactivated'), closeConfirm)
  const revokeSessionsMutation = useConfirmMutation(
    adminRevokeUserSessions,
    t('adminUsers.sessions.toasts.revoked'),
    closeConfirm,
  )
  const revokeApiKeysMutation = useMutation({
    mutationFn: (id: string) => adminRevokeAllUserAPIKeys(id),
    onSuccess: res => {
      addToast({
        type: 'success',
        title: t('admin.users.apiKeys.toasts.revokedAll', { count: res.revoked_count }),
      })
      queryClient.invalidateQueries({ queryKey: ['admin-user-api-keys'] })
      setConfirmAction(null)
    },
    onError: (err: Error) => {
      addToast({ type: 'error', title: getAdminErrorMessage(err.message, t), duration: 0 })
      setConfirmAction(null)
    },
  })

  const setAdminMutation = useMutation({
    mutationFn: ({ id, isAdmin }: { id: string; isAdmin: boolean }) => adminSetUserAdmin(id, isAdmin),
    onSuccess: (_data, vars) => {
      addToast({
        type: 'success',
        title: vars.isAdmin ? t('adminUsers.toasts.adminGranted') : t('adminUsers.toasts.adminRevoked'),
      })
      queryClient.invalidateQueries({ queryKey: ['admin-users'] })
      setConfirmAction(null)
    },
    onError: (err: Error) => {
      addToast({ type: 'error', title: getAdminErrorMessage(err.message, t), duration: 0 })
      setConfirmAction(null)
    },
  })

  const hotfolderMutation = useMutation({
    mutationFn: ({ id, enabled }: { id: string; enabled: boolean }) => adminSetUserHotfolder(id, enabled),
    onSuccess: (_data, vars) => {
      addToast({
        type: 'success',
        title: vars.enabled ? t('adminUsers.toasts.hotfolderEnabled') : t('adminUsers.toasts.hotfolderDisabled'),
      })
      queryClient.invalidateQueries({ queryKey: ['admin-users'] })
      setConfirmAction(null)
    },
    onError: (err: Error) => {
      addToast({ type: 'error', title: getAdminErrorMessage(err.message, t), duration: 0 })
      setConfirmAction(null)
    },
  })

  function handleUserAction(user: AdminUser, action: AdminUserAction) {
    switch (action) {
      case 'activate':
        setConfirmAction({ type: 'activate', user })
        break
      case 'deactivate':
        setConfirmAction({ type: 'deactivate', user })
        break
      case 'reset-password':
        setResetPasswordUser(user)
        break
      case 'sessions':
        setSessionsUser(user)
        break
      case 'revoke-sessions':
        setConfirmAction({ type: 'revoke-sessions', user })
        break
      case 'api-keys':
        setApiKeysUser(user)
        break
      case 'revoke-api-keys':
        setConfirmAction({ type: 'revoke-api-keys', user })
        break
      case 'set-admin':
        setConfirmAction({ type: 'set-admin', user })
        break
      case 'toggle-hotfolder':
        setConfirmAction({ type: 'toggle-hotfolder', user })
        break
      case 'delete':
        setDeleteUser(user)
        break
      case 'library-dir':
        setLibraryDirUser(user)
        break
    }
  }

  function handleConfirm() {
    if (!confirmAction) return
    const { type, user } = confirmAction
    switch (type) {
      case 'activate':
        activateMutation.mutate(user.id)
        break
      case 'deactivate':
        deactivateMutation.mutate(user.id)
        break
      case 'revoke-sessions':
        revokeSessionsMutation.mutate(user.id)
        break
      case 'revoke-api-keys':
        revokeApiKeysMutation.mutate(user.id)
        break
      case 'set-admin':
        setAdminMutation.mutate({ id: user.id, isAdmin: !user.is_admin })
        break
      case 'toggle-hotfolder':
        hotfolderMutation.mutate({ id: user.id, enabled: !user.hotfolder_enabled })
        break
    }
  }

  const confirmPending =
    activateMutation.isPending ||
    deactivateMutation.isPending ||
    revokeSessionsMutation.isPending ||
    revokeApiKeysMutation.isPending ||
    setAdminMutation.isPending ||
    hotfolderMutation.isPending

  const CONFIRM_CONFIG: Record<string, { title: string; message: string; label: string; cls?: string }> = {
    activate: {
      title: t('adminUsers.confirm.activate.title'),
      message: t('adminUsers.confirm.activate.message', { username: confirmAction?.user.username }),
      label: t('adminUsers.actions.activate'),
      cls: 'bg-green-600 hover:bg-green-700',
    },
    deactivate: {
      title: t('adminUsers.confirm.deactivate.title'),
      message: t('adminUsers.confirm.deactivate.message', { username: confirmAction?.user.username }),
      label: t('adminUsers.actions.deactivate'),
    },
    'revoke-sessions': {
      title: t('adminUsers.confirm.revokeSessions.title'),
      message: t('adminUsers.confirm.revokeSessions.message', { username: confirmAction?.user.username }),
      label: t('adminUsers.confirm.revokeSessions.label'),
    },
    'revoke-api-keys': {
      title: t('admin.users.apiKeys.confirmRevokeAll.title'),
      message: t('admin.users.apiKeys.confirmRevokeAll.message', { username: confirmAction?.user.username }),
      label: t('admin.users.apiKeys.revokeAll'),
    },
    'set-admin': {
      title: confirmAction?.user.is_admin
        ? t('adminUsers.actions.demoteFromAdmin')
        : t('adminUsers.actions.promoteToAdmin'),
      message: confirmAction?.user.is_admin
        ? t('adminUsers.confirm.setAdmin.demoteMessage', { username: confirmAction?.user.username })
        : t('adminUsers.confirm.setAdmin.promoteMessage', { username: confirmAction?.user.username }),
      label: confirmAction?.user.is_admin
        ? t('adminUsers.confirm.setAdmin.demoteLabel')
        : t('adminUsers.actions.promoteToAdmin'),
      cls: confirmAction?.user.is_admin ? undefined : 'bg-violet-600 hover:bg-violet-700',
    },
    'toggle-hotfolder': {
      title: confirmAction?.user.hotfolder_enabled
        ? t('adminUsers.actions.disableHotfolder')
        : t('adminUsers.actions.enableHotfolder'),
      message: confirmAction?.user.hotfolder_enabled
        ? t('adminUsers.confirm.hotfolder.disableMessage', { username: confirmAction?.user.username })
        : t('adminUsers.confirm.hotfolder.enableMessage', { username: confirmAction?.user.username }),
      label: confirmAction?.user.hotfolder_enabled
        ? t('adminUsers.actions.deactivate')
        : t('adminUsers.actions.activate'),
      cls: confirmAction?.user.hotfolder_enabled ? undefined : 'bg-orange-600 hover:bg-orange-700',
    },
  }

  return (
    <div className="space-y-4">
      {/* Filter bar */}
      <div className="flex flex-wrap items-end gap-3 rounded-lg border border-neutral-200 bg-neutral-50 p-4 dark:border-neutral-700 dark:bg-neutral-900">
        {/* Create button */}
        <div className="flex flex-col gap-1">
          <label className="text-xs font-medium text-neutral-500">&nbsp;</label>
          <button
            onClick={() => setShowCreateDialog(true)}
            className="flex cursor-pointer items-center gap-2 h-9 rounded-lg bg-accent-DEFAULT px-4 text-sm font-medium text-white hover:bg-accent-600 transition-colors"
          >
            <Plus className="h-4 w-4" />
            {t('adminUsers.create.submit')}
          </button>
        </div>
        {/* Search */}
        <div className="flex flex-col gap-1 flex-1 min-w-[200px]">
          <label className="text-xs font-medium text-neutral-500">{t('adminUsers.filters.search')}</label>
          <div className="relative">
            <Search className="absolute left-2.5 top-1/2 h-4 w-4 -translate-y-1/2 text-neutral-400" />
            <input
              type="text"
              value={searchInput}
              onChange={e => handleSearchChange(e.target.value)}
              placeholder={t('adminUsers.filters.searchPlaceholder')}
              className="h-9 w-full rounded border border-neutral-300 bg-white pl-9 pr-3 text-sm dark:border-neutral-600 dark:bg-neutral-800"
            />
          </div>
        </div>

        {/* Status filter */}
        <div className="flex flex-col gap-1">
          <label className="text-xs font-medium text-neutral-500">{t('adminUsers.table.status')}</label>
          <select
            value={statusFilter}
            onChange={e => handleStatusChange(e.target.value)}
            className="h-9 rounded border border-neutral-300 bg-white px-2 text-sm dark:border-neutral-600 dark:bg-neutral-800"
          >
            <option value="active">{t('adminUsers.status.active')}</option>
            <option value="inactive">{t('adminUsers.status.inactive')}</option>
            <option value="pending">{t('adminUsers.status.pending')}</option>
            <option value="deleted">{t('adminUsers.status.deleted')}</option>
            <option value="all">{t('adminUsers.status.all')}</option>
          </select>
        </div>
      </div>

      <AdminUsersTable
        users={users}
        isLoading={isLoading}
        isError={isError}
        currentUserId={currentUserId}
        hotfolderGlobalMode={hotfolderGlobalMode}
        onAction={handleUserAction}
      />

      {/* Pagination */}
      <div className="flex items-center justify-between text-sm text-neutral-600 dark:text-neutral-400">
        <span>
          {total > 0
            ? t('adminUsers.pagination.range', { start: offset + 1, end: Math.min(offset + PAGE_SIZE, total), total })
            : t('adminUsers.pagination.none')}
        </span>
        <div className="flex items-center gap-2">
          <button
            onClick={() => setOffset(Math.max(0, offset - PAGE_SIZE))}
            disabled={offset === 0}
            className="cursor-pointer rounded-lg border border-neutral-300 px-3 py-1 hover:bg-neutral-100 disabled:cursor-not-allowed disabled:opacity-40 dark:border-neutral-600 dark:hover:bg-neutral-800"
          >
            {t('common.back')}
          </button>
          <span>{t('adminUsers.pagination.page', { current: currentPage, total: totalPages })}</span>
          <button
            onClick={() => setOffset(offset + PAGE_SIZE)}
            disabled={offset + PAGE_SIZE >= total}
            className="cursor-pointer rounded-lg border border-neutral-300 px-3 py-1 hover:bg-neutral-100 disabled:cursor-not-allowed disabled:opacity-40 dark:border-neutral-600 dark:hover:bg-neutral-800"
          >
            {t('common.next')}
          </button>
        </div>
      </div>

      {/* ── Dialogs ── */}

      {showCreateDialog && (
        <CreateUserDialog
          onClose={() => setShowCreateDialog(false)}
          onCreated={() => queryClient.invalidateQueries({ queryKey: ['admin-users'] })}
        />
      )}

      {resetPasswordUser && <ResetPasswordDialog user={resetPasswordUser} onClose={() => setResetPasswordUser(null)} />}

      {sessionsUser && <SessionsDialog user={sessionsUser} onClose={() => setSessionsUser(null)} />}

      {apiKeysUser && <UserApiKeysDialog user={apiKeysUser} onClose={() => setApiKeysUser(null)} />}

      {deleteUser && (
        <DeleteUserDialog
          user={deleteUser}
          onClose={() => setDeleteUser(null)}
          onDeleted={() => queryClient.invalidateQueries({ queryKey: ['admin-users'] })}
        />
      )}

      {libraryDirUser && <UserLibraryDirDialog user={libraryDirUser} onClose={() => setLibraryDirUser(null)} />}

      {confirmAction && CONFIRM_CONFIG[confirmAction.type] && (
        <ConfirmModal
          title={CONFIRM_CONFIG[confirmAction.type].title}
          message={CONFIRM_CONFIG[confirmAction.type].message}
          confirmLabel={CONFIRM_CONFIG[confirmAction.type].label}
          confirmClass={CONFIRM_CONFIG[confirmAction.type].cls}
          isPending={confirmPending}
          onConfirm={handleConfirm}
          onClose={() => setConfirmAction(null)}
        />
      )}
    </div>
  )
}
