import { useTranslation } from 'react-i18next'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { Ban, Loader2 } from 'lucide-react'
import { ModalShell } from '@/components/ui/ModalShell'
import { useToast } from '@/lib/toast'
import { useState } from 'react'
import {
  adminRevokeAllUserAPIKeys,
  adminRevokeUserAPIKey,
  getAdminUserAPIKeys,
  type AdminUser,
  type APIKeyEntry,
} from '@/api/auth'
import ConfirmModal from '@/components/ConfirmModal'
import { fmtTs, getAdminErrorMessage } from './adminUserPresentation'

export function UserApiKeysDialog({ user, onClose }: { user: AdminUser; onClose: () => void }) {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const queryClient = useQueryClient()
  const KEYS_PAGE_SIZE = 50
  const [offset, setOffset] = useState(0)
  const [confirmSingleKey, setConfirmSingleKey] = useState<APIKeyEntry | null>(null)
  const [confirmRevokeAll, setConfirmRevokeAll] = useState(false)

  const { data, isLoading, isError } = useQuery({
    queryKey: ['admin-user-api-keys', user.id, offset],
    queryFn: () => getAdminUserAPIKeys(user.id, { limit: KEYS_PAGE_SIZE, offset }),
  })

  const keys: APIKeyEntry[] = data?.api_keys ?? []
  const total = data?.total ?? 0
  const activeCount = data?.active_count ?? keys.filter(k => k.status === 'active').length
  const totalPages = Math.max(1, Math.ceil(total / KEYS_PAGE_SIZE))
  const currentPage = Math.floor(offset / KEYS_PAGE_SIZE) + 1

  const revokeSingleMutation = useMutation({
    mutationFn: (keyId: string) => adminRevokeUserAPIKey(user.id, keyId),
    onSuccess: () => {
      setConfirmSingleKey(null)
      addToast({ type: 'success', title: t('admin.users.apiKeys.toasts.revokedOne') })
      queryClient.invalidateQueries({ queryKey: ['admin-user-api-keys', user.id] })
    },
    onError: (err: Error) => {
      addToast({ type: 'error', title: getAdminErrorMessage(err.message, t), duration: 0 })
    },
  })

  const revokeAllMutation = useMutation({
    mutationFn: () => adminRevokeAllUserAPIKeys(user.id),
    onSuccess: res => {
      setConfirmRevokeAll(false)
      addToast({
        type: 'success',
        title: t('admin.users.apiKeys.toasts.revokedAll', { count: res.revoked_count }),
      })
      queryClient.invalidateQueries({ queryKey: ['admin-user-api-keys', user.id] })
    },
    onError: (err: Error) => {
      addToast({ type: 'error', title: getAdminErrorMessage(err.message, t), duration: 0 })
    },
  })

  return (
    <ModalShell onClose={onClose} maxWidth="max-w-3xl">
      <div className="space-y-4">
        <div className="flex items-center justify-between gap-2">
          <h2 className="text-lg font-semibold">{t('admin.users.apiKeys.dialogTitle', { username: user.username })}</h2>
          {activeCount > 0 && (
            <button
              type="button"
              onClick={() => setConfirmRevokeAll(true)}
              disabled={revokeAllMutation.isPending}
              className="flex cursor-pointer items-center gap-1.5 rounded bg-red-600 px-3 py-1.5 text-xs font-medium text-white hover:bg-red-700 disabled:opacity-50 disabled:cursor-not-allowed"
            >
              {revokeAllMutation.isPending ? (
                <Loader2 className="h-3.5 w-3.5 animate-spin" />
              ) : (
                <Ban className="h-3.5 w-3.5" />
              )}
              {t('admin.users.apiKeys.revokeAll')}
            </button>
          )}
        </div>

        {isLoading && (
          <div className="flex justify-center py-8">
            <Loader2 className="h-6 w-6 animate-spin text-neutral-400" />
          </div>
        )}

        {isError && <p className="py-4 text-center text-sm text-red-500">{t('admin.users.apiKeys.loadError')}</p>}

        {!isLoading && !isError && keys.length === 0 && (
          <p className="py-4 text-center text-sm text-neutral-500">{t('admin.users.apiKeys.empty')}</p>
        )}

        {!isLoading && !isError && keys.length > 0 && (
          <div className="overflow-x-auto rounded-lg border border-neutral-200 dark:border-neutral-700">
            <table className="w-full text-sm">
              <thead className="bg-neutral-50 dark:bg-neutral-900">
                <tr>
                  <th className="px-3 py-2 text-left font-medium text-neutral-500">
                    {t('account.apiKeys.table.name')}
                  </th>
                  <th className="px-3 py-2 text-left font-medium text-neutral-500">
                    {t('account.apiKeys.table.prefix')}
                  </th>
                  <th className="px-3 py-2 text-left font-medium text-neutral-500">
                    {t('account.apiKeys.table.scopes')}
                  </th>
                  <th className="px-3 py-2 text-left font-medium text-neutral-500">
                    {t('account.apiKeys.table.lastUsed')}
                  </th>
                  <th className="px-3 py-2 text-left font-medium text-neutral-500">
                    {t('account.apiKeys.table.expires')}
                  </th>
                  <th className="px-3 py-2 text-left font-medium text-neutral-500">
                    {t('account.apiKeys.table.status')}
                  </th>
                  <th className="px-3 py-2 text-right font-medium text-neutral-500">
                    {t('account.apiKeys.table.actions')}
                  </th>
                </tr>
              </thead>
              <tbody className="divide-y divide-neutral-100 dark:divide-neutral-800">
                {keys.map(entry => (
                  <tr key={entry.id} className="hover:bg-neutral-50 dark:hover:bg-neutral-800/50">
                    <td className="px-3 py-2 font-medium text-neutral-800 dark:text-neutral-200">{entry.name}</td>
                    <td className="whitespace-nowrap px-3 py-2 font-mono text-xs text-neutral-600 dark:text-neutral-400">
                      {`${entry.key_prefix}…`}
                    </td>
                    <td className="px-3 py-2">
                      <div className="flex flex-wrap gap-1">
                        {entry.scopes.map(scope => (
                          <span
                            key={scope}
                            className="inline-flex items-center rounded bg-neutral-100 px-1.5 py-0.5 font-mono text-[11px] text-neutral-700 dark:bg-neutral-800 dark:text-neutral-300"
                          >
                            {scope}
                          </span>
                        ))}
                      </div>
                    </td>
                    <td className="whitespace-nowrap px-3 py-2 text-xs text-neutral-600 dark:text-neutral-400">
                      {entry.last_used_at ? (
                        <div>
                          <div>{fmtTs(entry.last_used_at)}</div>
                          {entry.last_used_ip && (
                            <div className="font-mono text-[11px] text-neutral-400">{entry.last_used_ip}</div>
                          )}
                        </div>
                      ) : (
                        t('account.apiKeys.never')
                      )}
                    </td>
                    <td className="whitespace-nowrap px-3 py-2 text-xs text-neutral-600 dark:text-neutral-400">
                      {entry.expires_at ? fmtTs(entry.expires_at) : t('account.apiKeys.neverExpires')}
                    </td>
                    <td className="px-3 py-2">
                      <span
                        className={`inline-flex items-center rounded px-2 py-0.5 text-xs font-medium ${
                          entry.status === 'active'
                            ? 'bg-green-500/10 text-green-600 dark:text-green-400'
                            : entry.status === 'revoked'
                              ? 'bg-red-500/10 text-red-600 dark:text-red-400'
                              : 'bg-neutral-500/10 text-neutral-600 dark:text-neutral-400'
                        }`}
                      >
                        {t(`account.apiKeys.status.${entry.status}`)}
                      </span>
                    </td>
                    <td className="whitespace-nowrap px-3 py-2 text-right">
                      {entry.status !== 'revoked' && (
                        <button
                          type="button"
                          onClick={() => setConfirmSingleKey(entry)}
                          disabled={revokeSingleMutation.isPending}
                          className="cursor-pointer rounded px-2 py-1 text-xs font-medium text-red-600 hover:bg-red-50 dark:text-red-400 dark:hover:bg-red-950/40 disabled:opacity-50"
                        >
                          {t('account.apiKeys.actions.revoke')}
                        </button>
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}

        {!isLoading && !isError && total > KEYS_PAGE_SIZE && (
          <div className="flex items-center justify-between text-xs text-neutral-600 dark:text-neutral-400">
            <span>
              {t('adminUsers.pagination.range', {
                start: offset + 1,
                end: Math.min(offset + KEYS_PAGE_SIZE, total),
                total,
              })}
            </span>
            <div className="flex items-center gap-2">
              <button
                type="button"
                onClick={() => setOffset(Math.max(0, offset - KEYS_PAGE_SIZE))}
                disabled={offset === 0}
                className="cursor-pointer rounded-lg border border-neutral-300 px-2.5 py-1 hover:bg-neutral-100 disabled:cursor-not-allowed disabled:opacity-40 dark:border-neutral-600 dark:hover:bg-neutral-800"
              >
                {t('common.back')}
              </button>
              <span>{t('adminUsers.pagination.page', { current: currentPage, total: totalPages })}</span>
              <button
                type="button"
                onClick={() => setOffset(offset + KEYS_PAGE_SIZE)}
                disabled={offset + KEYS_PAGE_SIZE >= total}
                className="cursor-pointer rounded-lg border border-neutral-300 px-2.5 py-1 hover:bg-neutral-100 disabled:cursor-not-allowed disabled:opacity-40 dark:border-neutral-600 dark:hover:bg-neutral-800"
              >
                {t('common.next')}
              </button>
            </div>
          </div>
        )}

        <div className="flex justify-end">
          <button
            type="button"
            onClick={onClose}
            className="cursor-pointer rounded-lg border border-neutral-300 px-4 py-2 text-sm text-neutral-600 hover:bg-neutral-100 dark:border-neutral-600 dark:text-neutral-400 dark:hover:bg-neutral-800"
          >
            {t('common.close')}
          </button>
        </div>
      </div>

      {confirmSingleKey && (
        <ConfirmModal
          title={t('account.apiKeys.revokeConfirm.title')}
          message={t('account.apiKeys.revokeConfirm.message', {
            name: confirmSingleKey.name,
            prefix: confirmSingleKey.key_prefix,
          })}
          confirmLabel={t('account.apiKeys.actions.revoke')}
          isPending={revokeSingleMutation.isPending}
          onConfirm={() => revokeSingleMutation.mutate(confirmSingleKey.id)}
          onClose={() => setConfirmSingleKey(null)}
        />
      )}

      {confirmRevokeAll && (
        <ConfirmModal
          title={t('admin.users.apiKeys.confirmRevokeAll.title')}
          message={t('admin.users.apiKeys.confirmRevokeAll.message', { username: user.username })}
          confirmLabel={t('admin.users.apiKeys.revokeAll')}
          isPending={revokeAllMutation.isPending}
          onConfirm={() => revokeAllMutation.mutate()}
          onClose={() => setConfirmRevokeAll(false)}
        />
      )}
    </ModalShell>
  )
}
