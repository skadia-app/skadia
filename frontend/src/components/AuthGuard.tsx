import { useEffect, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { Navigate, Outlet, useLocation } from 'react-router-dom'
import { isAuthenticated, sessionTemporarilyUnavailable, tryRestoreSession } from '@/lib/auth'
import { useAuthSessionRevision } from '@/lib/authSession'

export default function AuthGuard() {
  const { t } = useTranslation()
  const [checking, setChecking] = useState(true)
  const [unavailable, setUnavailable] = useState(false)
  const location = useLocation()
  const sessionRevision = useAuthSessionRevision()
  const authed = isAuthenticated()

  useEffect(() => {
    if (!checking) return
    if (isAuthenticated()) {
      setChecking(false)
      return
    }

    tryRestoreSession().then(ok => {
      setUnavailable(!ok && sessionTemporarilyUnavailable())
      setChecking(false)
    })
  }, [checking])

  if (checking) {
    return (
      <div className="min-h-screen flex items-center justify-center bg-white dark:bg-neutral-950">
        <span className="text-sm text-neutral-400">{t('common.sessionChecking')}</span>
      </div>
    )
  }

  if (!authed && unavailable) {
    return (
      <div className="min-h-screen flex flex-col gap-3 items-center justify-center">
        <p role="status">{t('common.sessionUnavailable')}</p>
        <button type="button" className="text-accent-DEFAULT underline" onClick={() => setChecking(true)}>
          {t('common.retry')}
        </button>
      </div>
    )
  }

  if (!authed) {
    const returnTo = encodeURIComponent(location.pathname + location.search)
    return <Navigate to={`/login?returnTo=${returnTo}`} replace />
  }

  return <Outlet key={sessionRevision} />
}
