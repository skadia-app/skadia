import { useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import {
  adminActivateUser,
  adminDeactivateUser,
  adminRevokeUserSessions,
  adminRevokeAllUserAPIKeys,
  adminSetUserAdmin,
  adminSetUserHotfolder,
  type AdminUser,
} from '@/api/auth'
import { useToast } from '@/lib/toast'
import { getAdminErrorMessage } from './adminUserPresentation'
import type { AdminUserAction } from './UserActionsMenu'

type ConfirmActionType =
  | 'activate'
  | 'deactivate'
  | 'revoke-sessions'
  | 'revoke-api-keys'
  | 'set-admin'
  | 'toggle-hotfolder'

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

export function useAdminUserActions() {
  const { t } = useTranslation()
  const [resetPasswordUser, setResetPasswordUser] = useState<AdminUser | null>(null)
  const [sessionsUser, setSessionsUser] = useState<AdminUser | null>(null)
  const [apiKeysUser, setApiKeysUser] = useState<AdminUser | null>(null)
  const [deleteUser, setDeleteUser] = useState<AdminUser | null>(null)
  const [libraryDirUser, setLibraryDirUser] = useState<AdminUser | null>(null)
  const [confirmAction, setConfirmAction] = useState<{ type: ConfirmActionType; user: AdminUser } | null>(null)

  const queryClient = useQueryClient()
  const { addToast } = useToast()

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
      case 'deactivate':
      case 'revoke-sessions':
      case 'revoke-api-keys':
      case 'set-admin':
      case 'toggle-hotfolder':
        setConfirmAction({ type: action, user })
        break
      case 'reset-password':
        setResetPasswordUser(user)
        break
      case 'sessions':
        setSessionsUser(user)
        break
      case 'api-keys':
        setApiKeysUser(user)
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

  const confirmConfig: Record<ConfirmActionType, { title: string; message: string; label: string; cls?: string }> = {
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

  return {
    handleUserAction,
    refreshUsers: () => queryClient.invalidateQueries({ queryKey: ['admin-users'] }),
    resetPassword: resetPasswordUser ? { user: resetPasswordUser, onClose: () => setResetPasswordUser(null) } : null,
    sessions: sessionsUser ? { user: sessionsUser, onClose: () => setSessionsUser(null) } : null,
    apiKeys: apiKeysUser ? { user: apiKeysUser, onClose: () => setApiKeysUser(null) } : null,
    deleteUser: deleteUser ? { user: deleteUser, onClose: () => setDeleteUser(null) } : null,
    libraryDir: libraryDirUser ? { user: libraryDirUser, onClose: () => setLibraryDirUser(null) } : null,
    confirmation: confirmAction
      ? {
          ...confirmConfig[confirmAction.type],
          pending: confirmPending,
          onConfirm: handleConfirm,
          onClose: closeConfirm,
        }
      : null,
  }
}
