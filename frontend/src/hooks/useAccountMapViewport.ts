import { useEffect, useState, useSyncExternalStore } from 'react'
import { authSession, subscribeAuthSession, getAuthSessionGeneration } from '@/lib/authSession'
import { beginViewportSession } from '@/lib/mapViewport'

/** Only camera consumers wait for the account viewport; other routes stay independent. */
export function useAccountMapViewport(userId: string | undefined): boolean {
  useSyncExternalStore(subscribeAuthSession, getAuthSessionGeneration)
  const session = authSession
  const [loaded, setLoaded] = useState<{ userId: string; session: typeof authSession } | null>(null)
  useEffect(() => {
    if (!userId) return
    const viewport = beginViewportSession(userId)
    let mounted = true
    void viewport.ready.then(() => {
      if (mounted && !session.streams.signal.aborted) setLoaded({ userId, session })
    })
    return () => {
      mounted = false
      // Keep the account snapshot across routes; auth reset clears it synchronously.
    }
  }, [userId, session])
  return !userId || (loaded?.userId === userId && loaded.session === session)
}
