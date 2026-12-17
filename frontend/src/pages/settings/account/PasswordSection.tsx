import { useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useNavigate } from 'react-router-dom'
import { changePassword } from '@/api/auth'
import { clearToken } from '@/lib/auth'
import { useTranslation } from 'react-i18next'
import { SettingsSection as Section } from '@/components/ui/SettingsSection'
import { useToast } from '@/lib/toast'
import { AUTH_INPUT_CLASS } from '@/pages/auth/styles'
import { useUser } from '@/providers/UserProvider'
import { getAccountErrorMessage } from './accountErrorMessage'

export default function PasswordSection() {
  const { t } = useTranslation()
  const { hasPassword, mustChangePassword } = useUser()
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const { addToast } = useToast()
  const [currentPw, setCurrentPw] = useState('')
  const [newPw, setNewPw] = useState('')
  const [confirmPw, setConfirmPw] = useState('')

  const mutation = useMutation({
    mutationFn: () => changePassword(hasPassword ? currentPw : '', newPw),
    onSuccess: () => {
      queryClient.removeQueries({ queryKey: ['me'] })
      clearToken()
      navigate('/login?message=password_changed', { replace: true })
    },
    onError: err => {
      addToast({ type: 'error', title: getAccountErrorMessage(err), duration: 0 })
    },
  })

  function handleSubmit(e: React.FormEvent) {
    e.preventDefault()
    if (newPw !== confirmPw) {
      addToast({ type: 'error', title: t('account.password.mismatch'), duration: 0 })
      return
    }
    mutation.mutate()
  }

  // OAuth-only user without must_change_password — no password form needed
  if (!hasPassword && !mustChangePassword) {
    return (
      <Section title={t('account.password.title')}>
        <p className="text-sm text-neutral-500 dark:text-neutral-400">{t('account.password.oauthOnly')}</p>
      </Section>
    )
  }

  const showCurrentPw = hasPassword
  const isForceChange = mustChangePassword

  return (
    <Section
      title={t('account.password.title')}
      description={
        isForceChange && hasPassword
          ? undefined
          : isForceChange && !hasPassword
            ? t('account.password.setDescription')
            : t('account.password.description')
      }
    >
      {isForceChange && hasPassword && (
        <div className="p-3 rounded-lg bg-amber-50 dark:bg-amber-950/30 border border-amber-200 dark:border-amber-800">
          <p className="text-sm text-amber-700 dark:text-amber-400">{t('account.password.mustChange')}</p>
        </div>
      )}

      <form onSubmit={handleSubmit} className="space-y-4">
        {showCurrentPw && (
          <div className="space-y-1">
            <label className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
              {t('account.password.current')}
            </label>
            <input
              type="password"
              value={currentPw}
              onChange={e => setCurrentPw(e.target.value)}
              className={AUTH_INPUT_CLASS}
              required
              autoComplete="current-password"
            />
          </div>
        )}
        <div className="space-y-1">
          <label className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
            {t('account.password.new')}
          </label>
          <input
            type="password"
            value={newPw}
            onChange={e => setNewPw(e.target.value)}
            className={AUTH_INPUT_CLASS}
            required
            minLength={10}
            autoComplete="new-password"
          />
        </div>
        <div className="space-y-1">
          <label className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
            {t('account.password.confirm')}
          </label>
          <input
            type="password"
            value={confirmPw}
            onChange={e => setConfirmPw(e.target.value)}
            className={AUTH_INPUT_CLASS}
            required
            minLength={10}
            autoComplete="new-password"
          />
        </div>
        <button
          type="submit"
          disabled={mutation.isPending}
          className="px-4 py-2 rounded-lg bg-accent-DEFAULT text-white text-sm font-medium hover:bg-accent-600 transition-colors cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed"
        >
          {mutation.isPending ? t('account.actions.changing') : t('account.password.change')}
        </button>
      </form>
    </Section>
  )
}
