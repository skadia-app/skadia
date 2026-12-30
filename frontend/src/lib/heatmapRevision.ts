import { useSyncExternalStore } from 'react'
import type { QueryClient } from '@tanstack/react-query'
import type { MeData } from '@/api/auth'

// Tile responses can outlive the page. Keep the revision with the account
// across reloads and notify open maps here and in other tabs.
const key = (userId: string) => `skadia-heatmap-revision-${userId}`
const fallback = new Map<string, number>()
const subscribers = new Set<() => void>()
const pageOpenedAt = Date.now()
const tileCacheLifetimeMs = 60 * 60 * 1000

function readRevision(userId: string): number {
  if (!userId) return 0
  const local = fallback.get(userId) ?? 0
  try {
    const saved = Number(localStorage.getItem(key(userId)))
    const revision = Number.isSafeInteger(saved) ? Math.max(saved, local) : local
    // A previous page may have loaded these tiles before the job finished.
    // The first job snapshot does not replay completions. During the tile
    // cache lifetime each new page needs a fresh URL for that account.
    if (revision > 0 && revision < pageOpenedAt && pageOpenedAt - revision < tileCacheLifetimeMs) {
      return pageOpenedAt
    }
    return revision
  } catch {
    return local
  }
}

function subscribe(notify: () => void) {
  subscribers.add(notify)
  window.addEventListener('storage', notify)
  return () => {
    subscribers.delete(notify)
    window.removeEventListener('storage', notify)
  }
}

// A closed tool has no account revision to observe.
const inactive = () => () => {}

export function useHeatmapRevision(userId: string): number {
  return useSyncExternalStore(userId ? subscribe : inactive, () => readRevision(userId))
}

export function refreshHeatmapTiles(client: QueryClient) {
  const userId = client.getQueryData<MeData>(['me'])?.user_id
  if (!userId) return
  const next = Math.max(Date.now(), readRevision(userId) + 1)
  try {
    localStorage.setItem(key(userId), String(next))
    fallback.delete(userId)
  } catch {
    fallback.set(userId, next)
  }
  for (const notify of subscribers) notify()
}
