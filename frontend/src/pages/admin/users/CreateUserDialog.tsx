import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { Loader2 } from 'lucide-react'
import { getAuthErrorMessage } from '@/pages/auth/errorMessages'
import { AUTH_INPUT_CLASS } from '@/pages/auth/styles'
import { useToast } from '@/lib/toast'
import { ModalShell } from '@/components/ui/ModalShell'
import { useMutation, useQuery } from '@tanstack/react-query'
import { adminCreateUser, getAuthConfig } from '@/api/auth'

export function CreateUserDialog({ onClose, onCreated }: { onClose: () => void; onCreated: () => void }) {
  const { t } = useTranslation()
  const [email, setEmail] = useState('')
  const [username, setUsername] = useState('')
  const [password, setPassword] = useState('')
  const { addToast } = useToast()
  const { data: authConfig } = useQuery({ queryKey: ['authConfig'], queryFn: getAuthConfig })
  const smtpConfigured = authConfig?.smtp_configured ?? true

  const mutation = useMutation({
    mutationFn: () =>
      adminCreateUser({
        email,
        username,
        password: password || undefined,
      }),
    onSuccess: data => {
      if (data.status === 'email_exists') {
        addToast({ type: 'error', title: getAuthErrorMessage('email_exists'), duration: 0 })
        return
      }
      if (password) {
        addToast({ type: 'success', title: t('adminUsers.create.toasts.created') })
      } else if (data.invite_sent) {
        addToast({ type: 'success', title: t('adminUsers.create.toasts.inviteSent') })
      } else {
        addToast({ type: 'success', title: t('adminUsers.create.toasts.created') })
      }
      onCreated()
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
        <h2 className="text-lg font-semibold">{t('adminUsers.create.title')}</h2>

        <div className="space-y-3">
          <div className="flex flex-col gap-1">
            <label className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
              {t('adminUsers.create.email')} *
            </label>
            <input
              type="email"
              required
              value={email}
              onChange={e => setEmail(e.target.value)}
              className={AUTH_INPUT_CLASS}
              placeholder={t('adminUsers.create.emailPlaceholder')}
            />
          </div>

          <div className="flex flex-col gap-1">
            <label className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
              {t('adminUsers.create.username')} *
            </label>
            <input
              type="text"
              required
              value={username}
              onChange={e => setUsername(e.target.value)}
              className={AUTH_INPUT_CLASS}
              placeholder={t('adminUsers.create.usernamePlaceholder')}
            />
          </div>

          <div className="flex flex-col gap-1">
            <label className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
              {smtpConfigured ? t('adminUsers.create.passwordOptional') : t('adminUsers.create.passwordRequired')}
            </label>
            <input
              type="password"
              value={password}
              onChange={e => setPassword(e.target.value)}
              className={AUTH_INPUT_CLASS}
              placeholder={
                smtpConfigured
                  ? t('adminUsers.create.passwordInvitePlaceholder')
                  : t('adminUsers.create.passwordRequiredPlaceholder')
              }
              required={!smtpConfigured}
              minLength={password ? 10 : undefined}
            />
            {password && password.length > 0 && password.length < 10 && (
              <p className="text-xs text-rose-600 dark:text-rose-400">{t('adminUsers.passwordMinLength')}</p>
            )}
          </div>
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
            disabled={mutation.isPending || !email || !username || (password.length > 0 && password.length < 10)}
            className="flex cursor-pointer items-center gap-2 rounded-lg bg-accent-DEFAULT px-4 py-2 text-sm font-medium text-white hover:bg-accent-600 disabled:opacity-50 disabled:cursor-not-allowed"
          >
            {mutation.isPending && <Loader2 className="h-4 w-4 animate-spin" />}
            {t('adminUsers.create.submit')}
          </button>
        </div>
      </form>
    </ModalShell>
  )
}
