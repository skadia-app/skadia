import { useTranslation } from 'react-i18next'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { Ban, Loader2 } from 'lucide-react'
import { ModalShell } from '@/components/ui/ModalShell'
import { useToast } from '@/lib/toast'
import { adminRevokeUserSessions, getAdminUserSessions, type AdminUser, type AdminUserSession } from '@/api/auth'
import { parseUserAgent } from '@/lib/format'
import { getAuthErrorMessage } from '@/pages/auth/errorMessages'
import { fmtTs } from './adminUserPresentation'

export function SessionsDialog({ user, onClose }: { user: AdminUser; onClose: () => void }) {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const queryClient = useQueryClient()

  const { data, isLoading, isError } = useQuery({
    queryKey: ['admin-user-sessions', user.id],
    queryFn: () => getAdminUserSessions(user.id),
  })

  const revokeMutation = useMutation({
    mutationFn: () => adminRevokeUserSessions(user.id),
    onSuccess: () => {
      addToast({ type: 'success', title: t('adminUsers.sessions.toasts.revoked') })
      queryClient.invalidateQueries({ queryKey: ['admin-user-sessions', user.id] })
      queryClient.invalidateQueries({ queryKey: ['admin-users'] })
    },
    onError: (err: Error) => {
      addToast({ type: 'error', title: getAuthErrorMessage(err.message), duration: 0 })
    },
  })

  const sessions: AdminUserSession[] = data?.sessions ?? []
  const activeSessions = sessions.filter(s => !s.revoked && new Date(s.expires_at) > new Date())

  return (
    <ModalShell onClose={onClose} maxWidth="max-w-xl">
      <div className="space-y-4">
        <div className="flex items-center justify-between">
          <h2 className="text-lg font-semibold">{t('adminUsers.sessions.title', { username: user.username })}</h2>
          {activeSessions.length > 0 && (
            <button
              onClick={() => revokeMutation.mutate()}
              disabled={revokeMutation.isPending}
              className="flex cursor-pointer items-center gap-1.5 rounded bg-red-600 px-3 py-1.5 text-xs font-medium text-white hover:bg-red-700 disabled:opacity-50 disabled:cursor-not-allowed"
            >
              {revokeMutation.isPending ? (
                <Loader2 className="h-3.5 w-3.5 animate-spin" />
              ) : (
                <Ban className="h-3.5 w-3.5" />
              )}
              {t('adminUsers.sessions.revokeAll')}
            </button>
          )}
        </div>

        {isLoading && (
          <div className="flex justify-center py-8">
            <Loader2 className="h-6 w-6 animate-spin text-neutral-400" />
          </div>
        )}

        {isError && <p className="py-4 text-center text-sm text-red-500">{t('adminUsers.sessions.loadError')}</p>}

        {!isLoading && !isError && sessions.length === 0 && (
          <p className="py-4 text-center text-sm text-neutral-500">{t('adminUsers.sessions.empty')}</p>
        )}

        {!isLoading && !isError && sessions.length > 0 && (
          <div className="overflow-x-auto rounded-lg border border-neutral-200 dark:border-neutral-700">
            <table className="w-full text-sm">
              <thead className="bg-neutral-50 dark:bg-neutral-900">
                <tr>
                  <th className="px-3 py-2 text-left font-medium text-neutral-500">
                    {t('adminUsers.sessions.browser')}
                  </th>
                  <th className="px-3 py-2 text-left font-medium text-neutral-500">IP</th>
                  <th className="px-3 py-2 text-left font-medium text-neutral-500">{t('adminUsers.table.created')}</th>
                  <th className="px-3 py-2 text-left font-medium text-neutral-500">
                    {t('adminUsers.sessions.expires')}
                  </th>
                  <th className="px-3 py-2 text-left font-medium text-neutral-500">{t('adminUsers.table.status')}</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-neutral-100 dark:divide-neutral-800">
                {sessions.map(session => {
                  const expired = new Date(session.expires_at) < new Date()
                  return (
                    <tr key={session.family_id} className="hover:bg-neutral-50 dark:hover:bg-neutral-800/50">
                      <td className="px-3 py-2 text-neutral-800 dark:text-neutral-200" title={session.user_agent}>
                        {parseUserAgent(session.user_agent)}
                      </td>
                      <td className="whitespace-nowrap px-3 py-2 font-mono text-xs text-neutral-600 dark:text-neutral-400">
                        {session.ip_address || '—'}
                      </td>
                      <td className="whitespace-nowrap px-3 py-2 text-xs text-neutral-600 dark:text-neutral-400">
                        {fmtTs(session.created_at)}
                      </td>
                      <td className="whitespace-nowrap px-3 py-2 text-xs text-neutral-600 dark:text-neutral-400">
                        {fmtTs(session.expires_at)}
                      </td>
                      <td className="px-3 py-2">
                        {session.revoked ? (
                          <span className="inline-flex items-center rounded px-2 py-0.5 text-xs font-medium bg-red-500/10 text-red-600 dark:text-red-400">
                            {t('adminUsers.sessions.revoked')}
                          </span>
                        ) : expired ? (
                          <span className="inline-flex items-center rounded px-2 py-0.5 text-xs font-medium bg-neutral-500/10 text-neutral-600 dark:text-neutral-400">
                            {t('adminUsers.sessions.expired')}
                          </span>
                        ) : (
                          <span className="inline-flex items-center rounded px-2 py-0.5 text-xs font-medium bg-green-500/10 text-green-600 dark:text-green-400">
                            {t('common.active')}
                          </span>
                        )}
                      </td>
                    </tr>
                  )
                })}
              </tbody>
            </table>
          </div>
        )}

        <div className="flex justify-end">
          <button
            onClick={onClose}
            className="cursor-pointer rounded-lg border border-neutral-300 px-4 py-2 text-sm text-neutral-600 hover:bg-neutral-100 dark:border-neutral-600 dark:text-neutral-400 dark:hover:bg-neutral-800"
          >
            {t('common.close')}
          </button>
        </div>
      </div>
    </ModalShell>
  )
}
