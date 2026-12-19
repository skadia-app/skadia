import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { useToast } from '@/lib/toast'
import { ModalShell } from '@/components/ui/ModalShell'
import { AUTH_INPUT_CLASS } from '@/pages/auth/styles'
import { useMutation } from '@tanstack/react-query'
import { Loader2, Trash2 } from 'lucide-react'
import { adminDeleteUser, type AdminUser } from '@/api/auth'
import { getAdminErrorMessage } from './adminUserPresentation'

export function DeleteUserDialog({
  user,
  onClose,
  onDeleted,
}: {
  user: AdminUser
  onClose: () => void
  onDeleted: () => void
}) {
  const { t } = useTranslation()
  const [step, setStep] = useState<1 | 2>(1)
  const [confirmInput, setConfirmInput] = useState('')
  const { addToast } = useToast()

  const mutation = useMutation({
    mutationFn: () => adminDeleteUser(user.id, user.username),
    onSuccess: () => {
      addToast({ type: 'success', title: t('adminUsers.delete.toasts.deleted', { username: user.username }) })
      onDeleted()
      onClose()
    },
    onError: (err: Error) => {
      addToast({ type: 'error', title: getAdminErrorMessage(err.message, t), duration: 0 })
    },
  })

  const canConfirm = confirmInput.trim().toLowerCase() === user.username.toLowerCase() && !mutation.isPending

  return (
    <ModalShell onClose={onClose} maxWidth="max-w-sm">
      <div className="space-y-4">
        <div className="flex items-center gap-3">
          <div className="flex h-10 w-10 shrink-0 items-center justify-center rounded-full bg-red-100 dark:bg-red-900/30">
            <Trash2 className="h-5 w-5 text-red-600 dark:text-red-400" />
          </div>
          <h2 className="text-lg font-semibold">{t('adminUsers.delete.title')}</h2>
        </div>

        {step === 1 && (
          <>
            <div className="rounded-lg border border-red-200 bg-red-50 p-3 dark:border-red-800/40 dark:bg-red-900/10">
              <p className="text-sm font-medium text-red-700 dark:text-red-400">
                {t('adminUsers.delete.warningTitle')}
              </p>
              <ul className="mt-2 space-y-1 text-sm text-red-600 dark:text-red-300">
                <li>{t('adminUsers.delete.warningUser', { username: user.username })}</li>
                <li>{t('adminUsers.delete.warningSessions')}</li>
                <li>{t('adminUsers.delete.warningData')}</li>
              </ul>
            </div>
            <div className="flex justify-end gap-2 pt-1">
              <button
                onClick={onClose}
                className="cursor-pointer rounded-lg border border-neutral-300 px-4 py-2 text-sm text-neutral-600 hover:bg-neutral-100 dark:border-neutral-600 dark:text-neutral-400 dark:hover:bg-neutral-800"
              >
                {t('common.cancel')}
              </button>
              <button
                onClick={() => setStep(2)}
                className="cursor-pointer rounded-lg bg-red-600 px-4 py-2 text-sm font-medium text-white hover:bg-red-700"
              >
                {t('common.next')}
              </button>
            </div>
          </>
        )}

        {step === 2 && (
          <>
            <p className="text-sm text-neutral-600 dark:text-neutral-400">
              {t('adminUsers.delete.confirmPrompt', { username: user.username })}
            </p>
            <input
              type="text"
              value={confirmInput}
              onChange={e => setConfirmInput(e.target.value)}
              className={AUTH_INPUT_CLASS}
              placeholder={user.username}
              autoFocus
              onKeyDown={e => {
                if (e.key === 'Enter') {
                  e.preventDefault()
                }
              }}
            />
            <div className="flex justify-end gap-2 pt-1">
              <button
                onClick={() => {
                  setStep(1)
                  setConfirmInput('')
                }}
                disabled={mutation.isPending}
                className="cursor-pointer rounded-lg border border-neutral-300 px-4 py-2 text-sm text-neutral-600 hover:bg-neutral-100 dark:border-neutral-600 dark:text-neutral-400 dark:hover:bg-neutral-800 disabled:cursor-not-allowed disabled:opacity-50"
              >
                {t('common.back')}
              </button>
              <button
                onClick={() => mutation.mutate()}
                disabled={!canConfirm}
                className="flex cursor-pointer items-center gap-2 rounded-lg bg-red-600 px-4 py-2 text-sm font-medium text-white hover:bg-red-700 disabled:opacity-50 disabled:cursor-not-allowed"
              >
                {mutation.isPending && <Loader2 className="h-4 w-4 animate-spin" />}
                {t('adminUsers.delete.confirm')}
              </button>
            </div>
          </>
        )}
      </div>
    </ModalShell>
  )
}
