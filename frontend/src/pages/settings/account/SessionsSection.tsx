import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { getSessions, revokeSession, type UserSession } from '@/api/auth'
import { ModalShell } from '@/components/ui/ModalShell'
import { SettingsSection as Section } from '@/components/ui/SettingsSection'
import { fmtDateTime, parseUserAgent } from '@/lib/format'
import { useToast } from '@/lib/toast'
import { getAccountErrorMessage } from './accountErrorMessage'

export default function SessionsSection() {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const queryClient = useQueryClient()
  const [revokeTarget, setRevokeTarget] = useState<string | null>(null) // family_id or 'all_others'
  const [revokingAll, setRevokingAll] = useState(false)

  const { data, isLoading } = useQuery({
    queryKey: ['my-sessions'],
    queryFn: getSessions,
  })

  const revokeMut = useMutation({
    mutationFn: (familyId: string) => revokeSession(familyId),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['my-sessions'] })
      addToast({ type: 'success', title: t('account.sessions.ended') })
      setRevokeTarget(null)
    },
    onError: err => {
      addToast({ type: 'error', title: getAccountErrorMessage(err), duration: 0 })
      setRevokeTarget(null)
    },
  })

  async function handleRevokeAllOthers() {
    setRevokingAll(true)
    try {
      const sessions = data?.sessions ?? []
      const others = sessions.filter(s => !s.is_current)
      const results = await Promise.allSettled(others.map(s => revokeSession(s.family_id)))
      const failed = results.filter(r => r.status === 'rejected').length
      queryClient.invalidateQueries({ queryKey: ['my-sessions'] })
      if (failed > 0) {
        const succeeded = others.length - failed
        addToast({
          type: 'warning',
          title: t('account.sessions.partialEnded', { succeeded, total: others.length, count: others.length }),
          duration: 0,
        })
      } else {
        addToast({ type: 'success', title: t('account.sessions.endedCount', { count: others.length }) })
      }
      setRevokeTarget(null)
    } finally {
      setRevokingAll(false)
    }
  }

  const sessions: UserSession[] = data?.sessions ?? []
  const otherSessions = sessions.filter(s => !s.is_current)

  return (
    <Section title={t('account.sessions.title')} description={t('account.sessions.description')}>
      {isLoading ? (
        <p className="text-sm text-neutral-400">{t('account.sessions.loading')}</p>
      ) : sessions.length === 0 ? (
        <p className="text-sm text-neutral-400">{t('account.sessions.empty')}</p>
      ) : (
        <>
          <div className="overflow-x-auto">
            <table className="w-full text-sm">
              <thead>
                <tr className="border-b border-neutral-200 dark:border-neutral-700 text-left text-neutral-500 dark:text-neutral-400">
                  <th className="py-2 pr-4 font-medium">{t('account.sessions.browser')}</th>
                  <th className="py-2 pr-4 font-medium">IP</th>
                  <th className="py-2 pr-4 font-medium">{t('account.sessions.created')}</th>
                  <th className="py-2 pr-4 font-medium">{t('account.sessions.expires')}</th>
                  <th className="py-2 font-medium"></th>
                </tr>
              </thead>
              <tbody>
                {sessions.map(s => (
                  <tr key={s.family_id} className="border-b border-neutral-100 dark:border-neutral-800/60">
                    <td className="py-2 pr-4 text-neutral-700 dark:text-neutral-300">
                      {parseUserAgent(s.user_agent)}
                      {s.is_current && (
                        <span className="ml-2 inline-flex items-center px-1.5 py-0.5 rounded text-xs font-medium bg-green-100 dark:bg-green-900/40 text-green-700 dark:text-green-300">
                          {t('account.sessions.current')}
                        </span>
                      )}
                    </td>
                    <td className="py-2 pr-4 text-neutral-500 dark:text-neutral-400 font-mono text-xs">
                      {s.ip_address}
                    </td>
                    <td className="py-2 pr-4 text-neutral-500 dark:text-neutral-400">{fmtDateTime(s.created_at)}</td>
                    <td className="py-2 pr-4 text-neutral-500 dark:text-neutral-400">{fmtDateTime(s.expires_at)}</td>
                    <td className="py-2">
                      {!s.is_current && (
                        <button
                          onClick={() => setRevokeTarget(s.family_id)}
                          className="text-xs text-red-600 dark:text-red-400 hover:underline cursor-pointer"
                        >
                          {t('account.sessions.revoke')}
                        </button>
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>

          {otherSessions.length > 1 && (
            <button
              onClick={() => setRevokeTarget('all_others')}
              className="px-3 py-1.5 rounded-lg border border-red-200 dark:border-red-800 text-sm text-red-600 dark:text-red-400 hover:bg-red-50 dark:hover:bg-red-950/30 transition-colors cursor-pointer"
            >
              {t('account.sessions.revokeOthers')}
            </button>
          )}
        </>
      )}

      {/* Confirmation dialog for single session revocation */}
      {revokeTarget && revokeTarget !== 'all_others' && (
        <ModalShell onClose={() => setRevokeTarget(null)}>
          <h3 className="text-lg font-semibold text-neutral-900 dark:text-neutral-100 mb-2">
            {t('account.sessions.revokeTitle')}
          </h3>
          <p className="text-sm text-neutral-600 dark:text-neutral-400 mb-4">{t('account.sessions.revokeMessage')}</p>
          <div className="flex gap-3 justify-end">
            <button
              onClick={() => setRevokeTarget(null)}
              className="px-4 py-2 rounded-lg text-sm text-neutral-600 dark:text-neutral-400 hover:bg-neutral-100 dark:hover:bg-neutral-800 transition-colors cursor-pointer"
            >
              {t('account.actions.cancel')}
            </button>
            <button
              onClick={() => revokeMut.mutate(revokeTarget)}
              disabled={revokeMut.isPending}
              className="px-4 py-2 rounded-lg bg-red-600 text-white text-sm font-medium hover:bg-red-700 transition-colors cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed"
            >
              {revokeMut.isPending ? t('account.sessions.revoking') : t('account.sessions.revokeConfirm')}
            </button>
          </div>
        </ModalShell>
      )}

      {/* Confirmation dialog for revoking all other sessions */}
      {revokeTarget === 'all_others' && (
        <ModalShell onClose={() => setRevokeTarget(null)}>
          <h3 className="text-lg font-semibold text-neutral-900 dark:text-neutral-100 mb-2">
            {t('account.sessions.revokeOthersTitle')}
          </h3>
          <p className="text-sm text-neutral-600 dark:text-neutral-400 mb-4">
            {t('account.sessions.revokeOthersMessage', { count: otherSessions.length })}
          </p>
          <div className="flex gap-3 justify-end">
            <button
              onClick={() => setRevokeTarget(null)}
              className="px-4 py-2 rounded-lg text-sm text-neutral-600 dark:text-neutral-400 hover:bg-neutral-100 dark:hover:bg-neutral-800 transition-colors cursor-pointer"
            >
              {t('account.actions.cancel')}
            </button>
            <button
              onClick={handleRevokeAllOthers}
              disabled={revokingAll}
              className="px-4 py-2 rounded-lg bg-red-600 text-white text-sm font-medium hover:bg-red-700 transition-colors cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed"
            >
              {revokingAll ? t('account.sessions.revoking') : t('account.sessions.revokeAllConfirm')}
            </button>
          </div>
        </ModalShell>
      )}
    </Section>
  )
}
