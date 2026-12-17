import { useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { updateMe } from '@/api/auth'
import { SettingsSection as Section } from '@/components/ui/SettingsSection'
import { useToast } from '@/lib/toast'
import { AUTH_INPUT_CLASS } from '@/pages/auth/styles'
import { useUser } from '@/providers/UserProvider'
import { getAccountErrorMessage } from './accountErrorMessage'

export default function ProfileSection() {
  const { t } = useTranslation()
  const { user } = useUser()
  const queryClient = useQueryClient()
  const { addToast } = useToast()
  const [username, setUsername] = useState(user?.username ?? '')
  const [displayName, setDisplayName] = useState(user?.display_name ?? '')

  const mutation = useMutation({
    mutationFn: updateMe,
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['me'] })
      addToast({ type: 'success', title: t('account.profile.updated') })
    },
    onError: err => {
      addToast({ type: 'error', title: getAccountErrorMessage(err), duration: 0 })
    },
  })

  function handleSave(e: React.FormEvent) {
    e.preventDefault()
    const patch: { username?: string; display_name?: string } = {}
    if (username !== user?.username) patch.username = username
    if (displayName !== (user?.display_name ?? '')) patch.display_name = displayName
    if (Object.keys(patch).length === 0) return
    mutation.mutate(patch)
  }

  return (
    <Section title={t('account.profile.title')} description={t('account.profile.description')}>
      <form onSubmit={handleSave} className="space-y-4">
        <div className="space-y-1">
          <label className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
            {t('account.profile.username')}
          </label>
          <input
            type="text"
            value={username}
            onChange={e => setUsername(e.target.value)}
            className={AUTH_INPUT_CLASS}
            minLength={3}
            maxLength={30}
            required
          />
        </div>
        <div className="space-y-1">
          <label className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
            {t('account.profile.displayName')}
          </label>
          <input
            type="text"
            value={displayName}
            onChange={e => setDisplayName(e.target.value)}
            className={AUTH_INPUT_CLASS}
            maxLength={100}
          />
        </div>
        <button
          type="submit"
          disabled={mutation.isPending}
          className="px-4 py-2 rounded-lg bg-accent-DEFAULT text-white text-sm font-medium hover:bg-accent-600 transition-colors cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed"
        >
          {mutation.isPending ? t('account.actions.saving') : t('account.actions.save')}
        </button>
      </form>
    </Section>
  )
}
