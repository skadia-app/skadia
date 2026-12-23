import type { QueryClient } from '@tanstack/react-query'

/**
 * Minimum gap between two account-wide invalidations triggered by jobs that
 * can end many times in a row: refetching every list each time would flood the
 * API while the work is still going.
 */
export const ACCOUNT_WIDE_INVALIDATION_GAP_MS = 30_000

export interface InvalidationThrottle {
  /** Invalidates at once and drops a deferred invalidation, which this one covers. */
  now(qc: QueryClient): void
  /** Invalidates at once, or once at the end of the gap when the last one was too recent. */
  request(qc: QueryClient): void
  /** Test hook: forgets the last invalidation and drops a deferred one. */
  reset(): void
}

/** Limits `invalidate` to one run per gap; the last request of a burst is never lost. */
export function createInvalidationThrottle(
  invalidate: (qc: QueryClient) => void,
  gapMs = ACCOUNT_WIDE_INVALIDATION_GAP_MS,
): InvalidationThrottle {
  let last = Number.NEGATIVE_INFINITY
  let deferred: ReturnType<typeof setTimeout> | null = null
  let client: QueryClient | null = null

  function dropDeferred(): void {
    if (deferred !== null) clearTimeout(deferred)
    deferred = null
    client = null
  }

  function now(qc: QueryClient): void {
    last = Date.now()
    dropDeferred()
    invalidate(qc)
  }

  function request(qc: QueryClient): void {
    const wait = last + gapMs - Date.now()
    if (wait <= 0) {
      now(qc)
      return
    }
    client = qc
    deferred ??= setTimeout(() => {
      if (client) now(client)
    }, wait)
  }

  function reset(): void {
    last = Number.NEGATIVE_INFINITY
    dropDeferred()
  }

  return { now, request, reset }
}
