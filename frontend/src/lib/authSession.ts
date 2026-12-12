import { clearQueryClientCache } from './queryClient'

// A request keeps the session it started in. Token rotation for the same
// subject retains the session, logout invalidates it even on immediate re-login.
export let authSession = { etags: new Map<string, string>(), streams: new AbortController() }

export function resetAuthSession(): void {
  authSession.etags.clear()
  authSession.streams.abort()
  authSession = { etags: new Map(), streams: new AbortController() }
  clearQueryClientCache()
}
