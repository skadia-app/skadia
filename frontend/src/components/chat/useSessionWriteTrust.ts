import { type RefObject, useCallback, useEffect, useRef, useState } from 'react'
import {
  getChatWriteTrust,
  setSessionWriteTrust,
  writeTrustErrorCode,
  WRITE_TRUST_MODEL_CHANGED,
  type ChatWriteTrust,
} from '@/api/chat'

// A change of the session grant. A grant names the model that offered it: the
// model_identity_hash of the confirmation request.
export type SessionGrantChange = { enabled: true; identityHash: string } | { enabled: false }

// Write-trust state of one chat session (the session grant and the
// foreign-content mark). A failed read leaves the state empty; the notice that
// uses it is optional.
//
// skipReadFor names a session whose state the caller reads itself (a session
// the page just created); the read on switching to it is skipped. The caller
// must not clear it before this hook's effect has run.
export function useSessionWriteTrust(sessionId: string | null, skipReadFor?: RefObject<string | null>) {
  const [state, setState] = useState<ChatWriteTrust | null>(null)
  const currentSession = useRef<string | null>(sessionId)

  useEffect(() => {
    currentSession.current = sessionId
    setState(null)
    if (!sessionId || skipReadFor?.current === sessionId) return
    let cancelled = false
    getChatWriteTrust(sessionId)
      .then(next => {
        if (!cancelled) setState(next)
      })
      .catch(() => undefined)
    return () => {
      cancelled = true
    }
  }, [sessionId, skipReadFor])

  const refresh = useCallback(async (): Promise<ChatWriteTrust | null> => {
    const requested = currentSession.current
    if (!requested) return null
    try {
      const next = await getChatWriteTrust(requested)
      if (currentSession.current !== requested) return null
      setState(next)
      return next
    } catch {
      /* keep the previous state */
      return null
    }
  }, [])

  // Grants or revokes the session grant. A grant sends the hash of the model
  // that asked, so a model switch since then is rejected; a revoke names none
  // and always applies. Rejects with the API error; a rejected grant for a
  // changed model refreshes the state first.
  const setGrant = useCallback(
    async (change: SessionGrantChange) => {
      const requested = currentSession.current
      if (!requested) return
      try {
        const next = change.enabled
          ? await setSessionWriteTrust(requested, true, change.identityHash)
          : await setSessionWriteTrust(requested, false)
        if (currentSession.current === requested) setState(next)
      } catch (err) {
        // The shown state belongs to another model; show the current one.
        if (writeTrustErrorCode(err) === WRITE_TRUST_MODEL_CHANGED) await refresh()
        throw err
      }
    },
    [refresh],
  )

  return { state, refresh, setGrant }
}
