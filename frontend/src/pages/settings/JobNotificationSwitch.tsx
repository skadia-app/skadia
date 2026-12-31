import { useId, useState } from 'react'
import { useTranslation } from 'react-i18next'
import Toggle from '@/components/Toggle'
import {
  jobNotificationsOn,
  notificationSupport,
  setJobNotifications,
  showBrowserNotification,
} from '@/lib/browserNotifications'
import { useUser } from '@/providers/UserProvider'

export function JobNotificationSwitch() {
  const { t } = useTranslation()
  const noticeId = useId()
  const userId = useUser().user?.user_id
  const [support] = useState(notificationSupport)
  // What was switched in this visit; before that, the stored choice.
  const [switched, setOn] = useState<boolean | null>(null)
  const on = switched ?? jobNotificationsOn(userId)
  const [problem, setProblem] = useState<'blocked' | 'unavailable' | 'unsupported' | null>(() => {
    if (support === 'insecure') return 'unavailable'
    if (support === 'unsupported') return 'unsupported'
    // A permission that was refused or taken back shows without a click.
    return Notification.permission === 'denied' ? 'blocked' : null
  })
  const label = t('settings.notifications.jobs.label')

  async function change(next: boolean) {
    if (!userId) return
    setProblem(null)
    if (!next) {
      setJobNotifications(userId, false)
      setOn(false)
      return
    }
    // Browsers only show their permission prompt in answer to a click.
    const permission = await Notification.requestPermission()
    if (permission === 'denied') setProblem('blocked')
    if (permission !== 'granted') return
    // The confirmation also shows whether this browser can show notifications at all.
    if (!showBrowserNotification(t('settings.notifications.jobs.enabled'))) {
      setProblem('unsupported')
      return
    }
    setJobNotifications(userId, true)
    setOn(true)
  }

  return (
    <div className="space-y-2">
      <div className="flex items-center justify-between gap-4 py-1">
        <div className="min-w-0 flex-1">
          <span className="text-sm font-medium text-neutral-900 dark:text-neutral-100">{label}</span>
          <span className="text-xs text-neutral-500 dark:text-neutral-400 ml-2">
            — {t('settings.notifications.jobs.description')}
          </span>
        </div>
        <Toggle
          checked={on}
          onChange={change}
          disabled={support !== 'supported' || !userId}
          aria-label={t('settings.notifications.toggleAria', { label })}
          aria-describedby={problem ? noticeId : undefined}
        />
      </div>
      {problem && (
        <p
          id={noticeId}
          role="status"
          className="rounded-lg border px-3 py-2 text-sm bg-amber-50 dark:bg-amber-950/30 border-amber-200 dark:border-amber-800 text-amber-800 dark:text-amber-200"
        >
          {t(`settings.notifications.jobs.${problem}`)}
        </p>
      )}
    </div>
  )
}
