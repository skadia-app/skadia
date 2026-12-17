import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { Loader2 } from 'lucide-react'
import { getAuthErrorMessage } from '@/pages/auth/errorMessages'
import { AUTH_INPUT_CLASS } from '@/pages/auth/styles'
import { useToast } from '@/lib/toast'
import { ModalShell } from '@/components/ui/ModalShell'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { adminResetPassword, type AdminUser } from '@/api/auth'

export function ResetPasswordDialog({ user, onClose }: { user: AdminUser; onClose: () => void }) {
  const { t } = useTranslation()
  const [mode, setMode] = useState<'set' | 'email'>('set')
  const [newPassword, setNewPassword] = useState('')
  const { addToast } = useToast()
  const queryClient = useQueryClient()

  const mutation = useMutation({
    mutationFn: () =>
      adminResetPassword(user.id, {
        password: mode === 'set' ? newPassword : undefined,
        send_email: mode === 'email',
      }),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['admin-users'] })
      if (mode === 'email') {
        addToast({ type: 'success', title: t('adminUsers.resetPassword.toasts.emailSent') })
      } else {
        addToast({ type: 'success', title: t('adminUsers.resetPassword.toasts.passwordSet') })
      }
      onClose()
    },
    onError: (err: Error) => {
      addToast({ type: 'error', title: getAuthErrorMessage(err.message), duration: 0 })
    },
  })

  return (
    <ModalShell onClose={onClose} maxWidth="max-w-sm">
      <form
        onSubmit={e => {
          e.preventDefault()
          mutation.mutate()
        }}
        className="space-y-4"
      >
        <h2 className="text-lg font-semibold">{t('adminUsers.resetPassword.title')}</h2>
        <p className="text-sm text-neutral-600 dark:text-neutral-400">
          {t('adminUsers.resetPassword.description', { username: user.username })}
        </p>

        <div className="space-y-2">
          <label className="flex items-center gap-2 cursor-pointer">
            <input type="radio" checked={mode === 'set'} onChange={() => setMode('set')} className="h-4 w-4" />
            <span className="text-sm">{t('adminUsers.resetPassword.setPassword')}</span>
          </label>
          {mode === 'set' && (
            <input
              type="password"
              value={newPassword}
              onChange={e => setNewPassword(e.target.value)}
              placeholder={t('adminUsers.resetPassword.newPasswordPlaceholder')}
              className={`${AUTH_INPUT_CLASS} mt-2`}
              required
              minLength={10}
            />
          )}
          <label className="flex items-center gap-2 cursor-pointer">
            <input type="radio" checked={mode === 'email'} onChange={() => setMode('email')} className="h-4 w-4" />
            <span className="text-sm">{t('adminUsers.resetPassword.sendEmail')}</span>
          </label>
        </div>

        <div className="flex justify-end gap-2 pt-2">
          <button
            type="button"
            onClick={onClose}
            disabled={mutation.isPending}
            className="cursor-pointer rounded-lg border border-neutral-300 px-4 py-2 text-sm text-neutral-600 hover:bg-neutral-100 dark:border-neutral-600 dark:text-neutral-400 dark:hover:bg-neutral-800 disabled:cursor-not-allowed disabled:opacity-50"
          >
            {t('common.cancel')}
          </button>
          <button
            type="submit"
            disabled={mutation.isPending || (mode === 'set' && newPassword.length < 10)}
            className="flex cursor-pointer items-center gap-2 rounded-lg bg-amber-600 px-4 py-2 text-sm font-medium text-white hover:bg-amber-700 disabled:opacity-50 disabled:cursor-not-allowed"
          >
            {mutation.isPending && <Loader2 className="h-4 w-4 animate-spin" />}
            {t('adminUsers.resetPassword.submit')}
          </button>
        </div>
      </form>
    </ModalShell>
  )
}
