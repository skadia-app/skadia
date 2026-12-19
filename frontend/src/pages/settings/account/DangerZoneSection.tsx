import { useState } from 'react'
import { useMutation } from '@tanstack/react-query'
import { useNavigate } from 'react-router-dom'
import { useTranslation } from 'react-i18next'
import { deleteAccount } from '@/api/auth'
import { ModalShell } from '@/components/ui/ModalShell'
import { SettingsSection as Section } from '@/components/ui/SettingsSection'
import { clearToken } from '@/lib/auth'
import { useToast } from '@/lib/toast'
import { AUTH_INPUT_CLASS } from '@/pages/auth/styles'
import { useUser } from '@/providers/UserProvider'
import { getAccountErrorMessage } from './accountErrorMessage'
import DataExportControls from './DataExportControls'

const accountDeletionConfirmation = 'ACCOUNT LÖSCHEN'

export default function DangerZoneSection() {
  const { t } = useTranslation()
  const { hasPassword } = useUser()
  const navigate = useNavigate()
  const { addToast } = useToast()
  const [deleteDialogOpen, setDeleteDialogOpen] = useState(false)
  const [deletePw, setDeletePw] = useState('')
  const [deleteConfirmation, setDeleteConfirmation] = useState('')

  const deleteMut = useMutation({
    mutationFn: deleteAccount,
    onSuccess: () => {
      clearToken()
      navigate('/login?message=deletion_scheduled', { replace: true })
    },
    onError: err => {
      addToast({ type: 'error', title: getAccountErrorMessage(err), duration: 0 })
    },
  })

  function handleDeleteSubmit(e: React.FormEvent) {
    e.preventDefault()
    if (hasPassword) {
      deleteMut.mutate({ password: deletePw })
    } else {
      deleteMut.mutate({ confirmation: accountDeletionConfirmation })
    }
  }

  const deleteConfirmationPhrase = t('account.delete.confirmationPhrase')

  return (
    <Section title={t('account.danger.title')} danger>
      <div className="space-y-4">
        <DataExportControls />

        <div className="border-t border-red-200 dark:border-red-800/60" />

        {/* Delete Account */}
        <div className="flex items-center justify-between">
          <div>
            <p className="text-sm font-medium text-red-700 dark:text-red-400">{t('account.delete.title')}</p>
            <p className="text-xs text-neutral-500 dark:text-neutral-400">{t('account.delete.description')}</p>
          </div>
          <button
            onClick={() => setDeleteDialogOpen(true)}
            className="px-3 py-1.5 rounded-lg border border-red-300 dark:border-red-800 text-sm text-red-600 dark:text-red-400 hover:bg-red-50 dark:hover:bg-red-950/30 transition-colors cursor-pointer"
          >
            {t('account.delete.title')}
          </button>
        </div>
      </div>

      {deleteDialogOpen && (
        <ModalShell onClose={() => setDeleteDialogOpen(false)}>
          <h3 className="text-lg font-semibold text-red-700 dark:text-red-400 mb-2">{t('account.delete.title')}</h3>
          <div className="p-3 rounded-lg bg-red-50 dark:bg-red-950/30 border border-red-200 dark:border-red-800 mb-4">
            <p className="text-sm text-red-700 dark:text-red-400">{t('account.delete.warning')}</p>
          </div>
          <form onSubmit={handleDeleteSubmit} className="space-y-4">
            {hasPassword ? (
              <div className="space-y-1">
                <label className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
                  {t('account.password.confirm')}
                </label>
                <input
                  type="password"
                  value={deletePw}
                  onChange={e => setDeletePw(e.target.value)}
                  className={AUTH_INPUT_CLASS}
                  required
                  autoComplete="current-password"
                  autoFocus
                />
              </div>
            ) : (
              <div className="space-y-1">
                <label className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
                  {t('account.delete.typeConfirmationPrefix')}{' '}
                  <span className="font-mono font-bold">{deleteConfirmationPhrase}</span>{' '}
                  {t('account.delete.typeConfirmationSuffix')}
                </label>
                <input
                  type="text"
                  value={deleteConfirmation}
                  onChange={e => setDeleteConfirmation(e.target.value)}
                  className={AUTH_INPUT_CLASS}
                  required
                  autoFocus
                  placeholder={t('account.delete.confirmationPlaceholder')}
                />
              </div>
            )}
            <div className="flex gap-3 justify-end">
              <button
                type="button"
                onClick={() => setDeleteDialogOpen(false)}
                className="px-4 py-2 rounded-lg text-sm text-neutral-600 dark:text-neutral-400 hover:bg-neutral-100 dark:hover:bg-neutral-800 transition-colors cursor-pointer"
              >
                {t('account.actions.cancel')}
              </button>
              <button
                type="submit"
                disabled={deleteMut.isPending || (!hasPassword && deleteConfirmation !== deleteConfirmationPhrase)}
                className="px-4 py-2 rounded-lg bg-red-600 text-white text-sm font-medium hover:bg-red-700 transition-colors cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed"
              >
                {deleteMut.isPending ? t('account.delete.deleting') : t('account.delete.confirmDelete')}
              </button>
            </div>
          </form>
        </ModalShell>
      )}
    </Section>
  )
}
