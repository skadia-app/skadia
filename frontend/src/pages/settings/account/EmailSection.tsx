import { useState } from 'react'
import { useMutation } from '@tanstack/react-query'
import { changeEmail } from '@/api/auth'
import { ModalShell } from '@/components/ui/ModalShell'
import { useTranslation } from 'react-i18next'
import { SettingsSection as Section } from '@/components/ui/SettingsSection'
import { useToast } from '@/lib/toast'
import { AUTH_INPUT_CLASS } from '@/pages/auth/styles'
import { useUser } from '@/providers/UserProvider'
import { getAccountErrorMessage } from './accountErrorMessage'

export default function EmailSection() {
  const { t } = useTranslation()
  const { user, hasPassword } = useUser()
  const { addToast } = useToast()
  const [dialogOpen, setDialogOpen] = useState(false)
  const [newEmail, setNewEmail] = useState('')
  const [password, setPassword] = useState('')

  const mutation = useMutation({
    mutationFn: changeEmail,
    onSuccess: data => {
      setDialogOpen(false)
      setNewEmail('')
      setPassword('')
      if (data.status === 'verification_email_sent') {
        addToast({
          type: 'success',
          title: t('account.email.verificationSentTitle'),
          message: t('account.email.verificationSentMessage'),
        })
      } else {
        addToast({ type: 'success', title: t('account.email.changed') })
      }
    },
    onError: err => {
      addToast({ type: 'error', title: getAccountErrorMessage(err), duration: 0 })
    },
  })

  function handleSubmit(e: React.FormEvent) {
    e.preventDefault()
    const data: { new_email: string; password?: string } = { new_email: newEmail }
    if (hasPassword) data.password = password
    mutation.mutate(data)
  }

  return (
    <Section title={t('account.email.title')} description={t('account.email.description')}>
      <div className="flex items-center gap-3">
        <span className="text-sm text-neutral-700 dark:text-neutral-300 font-mono">{user?.email ?? '-'}</span>
        <button
          onClick={() => setDialogOpen(true)}
          className="px-3 py-1.5 rounded-lg border border-neutral-200 dark:border-neutral-700 text-sm text-neutral-700 dark:text-neutral-300 hover:bg-neutral-50 dark:hover:bg-neutral-800 transition-colors cursor-pointer"
        >
          {t('account.email.change')}
        </button>
      </div>

      {dialogOpen && (
        <ModalShell onClose={() => setDialogOpen(false)}>
          <h3 className="text-lg font-semibold text-neutral-900 dark:text-neutral-100 mb-4">
            {t('account.email.change')}
          </h3>
          <form onSubmit={handleSubmit} className="space-y-4">
            <div className="space-y-1">
              <label className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
                {t('account.email.newEmail')}
              </label>
              <input
                type="email"
                value={newEmail}
                onChange={e => setNewEmail(e.target.value)}
                className={AUTH_INPUT_CLASS}
                required
                autoFocus
              />
            </div>
            {hasPassword && (
              <div className="space-y-1">
                <label className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
                  {t('account.password.confirm')}
                </label>
                <input
                  type="password"
                  value={password}
                  onChange={e => setPassword(e.target.value)}
                  className={AUTH_INPUT_CLASS}
                  required
                  autoComplete="current-password"
                />
              </div>
            )}
            <div className="flex gap-3 justify-end">
              <button
                type="button"
                onClick={() => setDialogOpen(false)}
                className="px-4 py-2 rounded-lg text-sm text-neutral-600 dark:text-neutral-400 hover:bg-neutral-100 dark:hover:bg-neutral-800 transition-colors cursor-pointer"
              >
                {t('account.actions.cancel')}
              </button>
              <button
                type="submit"
                disabled={mutation.isPending}
                className="px-4 py-2 rounded-lg bg-accent-DEFAULT text-white text-sm font-medium hover:bg-accent-600 transition-colors cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed"
              >
                {mutation.isPending ? t('account.actions.sending') : t('account.actions.change')}
              </button>
            </div>
          </form>
        </ModalShell>
      )}
    </Section>
  )
}
