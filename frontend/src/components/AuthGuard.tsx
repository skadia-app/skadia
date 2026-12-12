import { useEffect, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { Navigate, Outlet, useLocation } from 'react-router-dom'
import { isAuthenticated, sessionTemporarilyUnavailable, tryRestoreSession } from '@/lib/auth'

export default function AuthGuard() {
  const { t } = useTranslation()
  const [checking, setChecking] = useState(true)
  const [authed, setAuthed] = useState(false)
  const [unavailable, setUnavailable] = useState(false)
  const location = useLocation()

  useEffect(() => {
    if (!checking) return
    if (isAuthenticated()) {
      setAuthed(true)
      setChecking(false)
      return
    }

    tryRestoreSession().then(ok => {
      setUnavailable(!ok && sessionTemporarilyUnavailable())
      setAuthed(ok)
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

  return <Outlet />
}
