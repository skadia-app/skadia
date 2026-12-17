import { useState } from 'react'
import ConfirmModal from '@/components/ConfirmModal'
import { AdminUsersFilters, AdminUsersPagination } from './users/AdminUsersListControls'
import { AdminUsersTable } from './users/AdminUsersTable'
import { CreateUserDialog } from './users/CreateUserDialog'
import { DeleteUserDialog } from './users/DeleteUserDialog'
import { ResetPasswordDialog } from './users/ResetPasswordDialog'
import { SessionsDialog } from './users/SessionsDialog'
import { UserApiKeysDialog } from './users/UserApiKeysDialog'
import { UserLibraryDirDialog } from './users/UserLibraryDirDialog'
import { useAdminUserActions } from './users/useAdminUserActions'
import { useAdminUserList } from './users/useAdminUserList'

export default function AdminUsersPage() {
  const { users, isLoading, isError, currentUserId, hotfolderGlobalMode, filters, pagination } = useAdminUserList()
  const [showCreateDialog, setShowCreateDialog] = useState(false)
  const actions = useAdminUserActions()

  return (
    <div className="space-y-4">
      <AdminUsersFilters {...filters} onCreate={() => setShowCreateDialog(true)} />
      <AdminUsersTable
        users={users}
        isLoading={isLoading}
        isError={isError}
        currentUserId={currentUserId}
        hotfolderGlobalMode={hotfolderGlobalMode}
        onAction={actions.handleUserAction}
      />
      <AdminUsersPagination {...pagination} />

      {showCreateDialog && (
        <CreateUserDialog onClose={() => setShowCreateDialog(false)} onCreated={actions.refreshUsers} />
      )}
      {actions.resetPassword && <ResetPasswordDialog {...actions.resetPassword} />}
      {actions.sessions && <SessionsDialog {...actions.sessions} />}
      {actions.apiKeys && <UserApiKeysDialog {...actions.apiKeys} />}
      {actions.deleteUser && <DeleteUserDialog {...actions.deleteUser} onDeleted={actions.refreshUsers} />}
      {actions.libraryDir && <UserLibraryDirDialog {...actions.libraryDir} />}
      {actions.confirmation && (
        <ConfirmModal
          title={actions.confirmation.title}
          message={actions.confirmation.message}
          confirmLabel={actions.confirmation.label}
          confirmClass={actions.confirmation.cls}
          isPending={actions.confirmation.pending}
          onConfirm={actions.confirmation.onConfirm}
          onClose={actions.confirmation.onClose}
        />
      )}
    </div>
  )
}
