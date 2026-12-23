import { useSyncExternalStore } from 'react'
import { clearQueryClientCache } from './queryClient'

// A request keeps the session it started in. Token rotation for the same
// subject retains the session, logout invalidates it even on immediate re-login.
export let authSession = { revision: 0, etags: new Map<string, string>(), streams: new AbortController() }
const subscribers = new Set<() => void>()

function subscribe(callback: () => void): () => void {
  subscribers.add(callback)
  return () => subscribers.delete(callback)
}

function getRevision(): number {
  return authSession.revision
}

export function useAuthSessionRevision(): number {
  return useSyncExternalStore(subscribe, getRevision)
}

export function resetAuthSession(): void {
  authSession.etags.clear()
  authSession.streams.abort()
  authSession = { revision: authSession.revision + 1, etags: new Map(), streams: new AbortController() }
  clearQueryClientCache()
  for (const callback of subscribers) callback()
}
