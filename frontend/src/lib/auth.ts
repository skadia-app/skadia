// JWT auth state management
// Token is kept in memory only (not localStorage) for security.
// Cross-tab sync via BroadcastChannel ensures all tabs share the same token
// without persisting it to storage.

import { isPublicPath } from './publicPaths'
import { initMeasurementSync, updateMeasurementAccount } from './measurementSession'
import { withRefreshLock } from './refreshLock'
import { authSession, resetAuthSession } from './authSession'

let accessToken: string | null = null
let refreshAt: number | null = null
let unavailable = false
let retryNotBefore = 0

export function sessionTemporarilyUnavailable(): boolean {
  return unavailable
}

let refreshTimer: ReturnType<typeof setTimeout> | null = null
let refreshInFlight: Promise<boolean> | null = null
let refreshController: AbortController | null = null
let authChannel: BroadcastChannel | null = null
let suppressBroadcast = false

const API_BASE = import.meta.env.VITE_API_BASE_URL ?? '/api/v1'
const DEV_AUTH = import.meta.env.VITE_DEV_AUTH === 'true'

// Dev mock token (valid-looking JWT structure, not a real secret)
const DEV_TOKEN = 'eyJ0eXAiOiJKV1QiLCJhbGciOiJIUzI1NiJ9.eyJzdWIiOiJkZXYtdXNlciIsImV4cCI6OTk5OTk5OTk5OX0.dev'

if (DEV_AUTH && !import.meta.env.DEV) {
  console.error(
    '[auth] CRITICAL: VITE_DEV_AUTH is enabled in a non-dev build. ' +
      'This bypasses all authentication. Remove VITE_DEV_AUTH from your production environment.',
  )
}

export function getToken(): string | null {
  if (DEV_AUTH && accessToken === null) {
    accessToken = DEV_TOKEN
  }
  return accessToken
}

export function setToken(token: string): void {
  acceptToken(token)
}

function acceptToken(token: string, sharedDeadline?: number | null, source?: AbortController): void {
  const previous = accessToken
  const subject = parseJwtPayload(token)?.sub
  if (source !== refreshController) refreshController?.abort()
  unavailable = false
  retryNotBefore = 0
  accessToken = token
  const changed = previous !== token && (!previous || !subject || parseJwtPayload(previous)?.sub !== subject)
  // An interactive login can replace another account even in a fresh tab.
  // Restoring via cookie or another tab must retain the current generation.
  updateMeasurementAccount(subject ?? null, changed && !suppressBroadcast && (!source || previous !== null))
  if (changed) {
    resetAuthSession()
  }
  scheduleRefresh(token, sharedDeadline)
  if (!suppressBroadcast) {
    authChannel?.postMessage({ type: 'token-update', token, refreshAt })
  }
}

export function clearToken(): void {
  refreshController?.abort()
  refreshAt = null
  unavailable = false
  retryNotBefore = 0
  accessToken = null
  if (refreshTimer) {
    clearTimeout(refreshTimer)
    refreshTimer = null
  }
  updateMeasurementAccount(null, !suppressBroadcast)
  resetAuthSession()
  if (!suppressBroadcast) {
    authChannel?.postMessage({ type: 'logout' })
  }
}

export function isAuthenticated(): boolean {
  return getToken() !== null
}

export function isDevAuth(): boolean {
  return DEV_AUTH
}

/** Parse JWT payload without verification (for expiry check) */
function parseJwtPayload(token: string): { exp?: number; iat?: number; sub?: string } | null {
  try {
    const parts = token.split('.')
    if (parts.length !== 3) return null
    const payload = atob(parts[1].replace(/-/g, '+').replace(/_/g, '/'))
    return JSON.parse(payload) as { exp?: number; iat?: number; sub?: string }
  } catch {
    return null
  }
}

function renewSession(): void {
  void refreshToken().then(ok => {
    if (!ok && !accessToken && !unavailable) redirectToLogin()
  })
}

function scheduleRefresh(token: string, sharedDeadline?: number | null): void {
  if (refreshTimer) clearTimeout(refreshTimer)
  refreshAt = null
  if (DEV_AUTH) return

  const payload = parseJwtPayload(token)
  if (!payload?.exp) return

  // Freshly issued tokens carry server timestamps. Use their lifetime so a
  // fast client clock cannot immediately trigger another rotation. Other
  // tabs inherit the deadline instead of starting the lifetime over.
  const now = Date.now()
  const lifetime = payload.exp - (payload.iat ?? now / 1000)
  const deadline = now + Math.max(1000, (lifetime - 60) * 1000)
  refreshAt = typeof sharedDeadline === 'number' ? Math.min(sharedDeadline, deadline) : deadline
  refreshTimer = setTimeout(renewSession, Math.max(1000, refreshAt - now))
}

function retryDelay(header: string | null): number {
  const delay = header && /^\d+$/.test(header) ? Number(header) * 1000 : Date.parse(header ?? '') - Date.now()
  // Keep the delay in the range supported by setTimeout, even for malformed headers.
  return Number.isFinite(delay) ? Math.min(2147483647, Math.max(1000, delay)) : 5000
}

function waitForRetry(ms: number, signal: AbortSignal): Promise<void> {
  return new Promise(resolve => {
    const finish = () => {
      clearTimeout(timer)
      signal.removeEventListener('abort', finish)
      resolve()
    }
    const timer = setTimeout(finish, ms)
    signal.addEventListener('abort', finish, { once: true })
  })
}

/** Refresh via HttpOnly cookie. Concurrent callers share the first caller's quiet setting. */
export async function refreshToken(options?: { quiet?: boolean }): Promise<boolean> {
  if (DEV_AUTH) return true
  if (refreshInFlight && !refreshController?.signal.aborted) return refreshInFlight

  if (Date.now() < retryNotBefore) return false
  const session = authSession
  const restoring = accessToken === null
  const accepted = () => accessToken !== null && (restoring || session === authSession)

  const controller = new AbortController()
  refreshController = controller
  const { signal } = controller
  const rotate = async () => {
    if (signal.aborted) return null
    const ctrl = new AbortController()
    const timeoutId = setTimeout(() => ctrl.abort(), 10_000)
    try {
      const res = await fetch(`${API_BASE}/auth/refresh`, {
        method: 'POST',
        credentials: 'include',
        signal: ctrl.signal,
      })
      if (res.status === 429 || res.status >= 500) return { retryAfter: res.headers.get('Retry-After') }
      if (!res.ok) return null
      const { token } = (await res.json()) as { token?: string }
      return typeof token === 'string' && token ? { token } : null
    } catch {
      return { retryAfter: null }
    } finally {
      clearTimeout(timeoutId)
    }
  }

  refreshInFlight = (async () => {
    try {
      for (let attempt = 0; !signal.aborted; attempt++) {
        // Tabs share a single-use cookie. Release the lock before waiting on a 429.
        const result = await withRefreshLock(signal, rotate)
        if (signal.aborted) return accepted()
        if (!result) {
          unavailable = false
          if (!options?.quiet) clearToken()
          return false
        }
        if (result.token) {
          acceptToken(result.token, undefined, controller)
          return accepted()
        }
        const delay = retryDelay(result.retryAfter ?? null)
        // Do not block a protected page for an entire maintenance window.
        if (attempt >= 2 || delay > 15_000) {
          if (result.retryAfter) retryNotBefore = Date.now() + delay
          break
        }
        await waitForRetry(delay, signal)
      }
    } catch {
      // A browser coordination failure does not invalidate the session.
    }
    if (signal.aborted) return accepted()
    unavailable = true
    if (accessToken) {
      if (refreshTimer) clearTimeout(refreshTimer)
      const delay = Math.max(60_000, retryNotBefore - Date.now())
      refreshAt = Date.now() + delay
      refreshTimer = setTimeout(renewSession, delay)
    }
    return false
  })().finally(() => {
    if (refreshController === controller) {
      refreshController = null
      refreshInFlight = null
    }
  })
  return refreshInFlight
}

/** Try to restore session on app start (silent refresh) */
export async function tryRestoreSession(): Promise<boolean> {
  if (DEV_AUTH) {
    accessToken = DEV_TOKEN
    return true
  }

  // Token may already be available via cross-tab BroadcastChannel sync
  // (initAuthSync requested it from other tabs). Skip the network refresh.
  if (accessToken) return true

  return refreshToken()
}

/**
 * Like `tryRestoreSession`, but a missing session has no side effects (no
 * token clearing, no logout broadcast), so public pages can probe for one.
 */
export async function restoreSessionQuietly(): Promise<boolean> {
  if (DEV_AUTH || accessToken) return true
  return refreshToken({ quiet: true })
}

/** Authenticated fetch wrapper — adds Authorization header, retries once on 401 */
export async function apiFetch(
  input: string,
  init?: RequestInit,
  options?: { retryAfterRefresh?: boolean },
): Promise<Response> {
  const session = authSession
  const token = getToken()
  const headers = new Headers(init?.headers)
  if (token) {
    headers.set('Authorization', `Bearer ${token}`)
  }

  const res = await fetch(input, { ...init, headers, credentials: 'include' })

  if (session !== authSession) return new Response(null, { status: 401 })
  // Replay only idempotent methods or explicitly replayable requests.
  if (res.status === 401 && !DEV_AUTH) {
    const method = (init?.method ?? 'GET').toUpperCase()
    const isIdempotent = method === 'GET' || method === 'HEAD' || method === 'PUT' || method === 'DELETE'

    const refreshed = await refreshToken()
    if (refreshed && session === authSession && (isIdempotent || options?.retryAfterRefresh)) {
      const retryToken = getToken()
      const retryHeaders = new Headers(init?.headers)
      if (retryToken) {
        retryHeaders.set('Authorization', `Bearer ${retryToken}`)
      }
      const retry = await fetch(input, { ...init, headers: retryHeaders, credentials: 'include' })
      return session === authSession ? retry : new Response(null, { status: 401 })
    }
    if (!refreshed && !getToken()) redirectToLogin()
    // Non-idempotent: token refreshed for future calls, but return 401 to caller
  }

  return res
}

/** Redirect to login, preserving the current URL as returnTo parameter. */
export function redirectToLogin(): void {
  if (isPublicPath(window.location.pathname)) return
  const returnTo = window.location.pathname + window.location.search
  window.location.href = `/login?returnTo=${encodeURIComponent(returnTo)}`
}

/**
 * Registers a visibilitychange listener that proactively refreshes the access
 * token when the user returns to the tab after a long absence. Prevents the
 * "eternal spinner" scenario where the token expired while the tab was frozen.
 * Call once at app startup (main.tsx).
 */
export function initVisibilityRefresh(): void {
  if (DEV_AUTH) return

  document.addEventListener('visibilitychange', () => {
    if (document.visibilityState !== 'visible') return

    const token = accessToken
    if (!token) {
      // Token was cleared while the tab was backgrounded (e.g. scheduled refresh
      // failed). If we're on a protected page, attempt a silent restore — or
      // redirect to login so the user isn't stuck in a zombie state.
      if (!isPublicPath(window.location.pathname)) {
        void tryRestoreSession().then(ok => {
          if (!ok && !accessToken && !unavailable) redirectToLogin()
        })
      }
      return
    }

    if (refreshAt !== null && Date.now() >= refreshAt) renewSession()
  })
}

/**
 * Cross-tab auth token synchronization via BroadcastChannel.
 *
 * Ensures that when one tab logs in, refreshes, or logs out, all other tabs
 * immediately receive the updated auth state. Without this, tabs that make
 * few API calls (SSE followers with 120s safety-net polling) would not
 * discover token updates until their next request.
 *
 * Also handles the F5 (page reload) case: a reloaded tab requests the current
 * token from other open tabs before falling back to a network refresh.
 *
 * Call once at app startup (main.tsx), before tryRestoreSession().
 */
export function initAuthSync(): void {
  initMeasurementSync()
  if (DEV_AUTH) updateMeasurementAccount(parseJwtPayload(DEV_TOKEN)?.sub ?? null, false)
  if (DEV_AUTH || typeof BroadcastChannel === 'undefined') return

  authChannel = new BroadcastChannel('skadia-auth')

  authChannel.onmessage = (e: MessageEvent) => {
    const msg = e.data
    if (!msg || typeof msg !== 'object' || typeof msg.type !== 'string') return

    if (msg.type === 'token-update' && typeof msg.token === 'string') {
      // A reply to another tab's startup probe is also broadcast to us.
      // Replaying the same or an older token must not cancel an active
      // rotation, shorten Retry-After or restart an expired lifetime.
      if (msg.token === accessToken || (typeof msg.refreshAt === 'number' && msg.refreshAt <= Date.now())) return
      const next = parseJwtPayload(msg.token)
      const current = accessToken ? parseJwtPayload(accessToken) : null
      if (current?.iat && next?.iat && next.iat < current.iat) return
      if (msg.reply && (accessToken || unavailable || Date.now() < retryNotBefore)) return
      suppressBroadcast = true
      acceptToken(msg.token, msg.refreshAt)
      suppressBroadcast = false
    } else if (msg.type === 'logout') {
      // Another tab logged out — clear local state and redirect
      suppressBroadcast = true
      clearToken()
      suppressBroadcast = false
      if (!isPublicPath(window.location.pathname)) window.location.href = '/login'
    } else if (msg.type === 'token-request') {
      // Another tab (e.g., after F5 reload) is asking for the current token
      const token = getToken()
      if (token && !unavailable && !refreshInFlight && refreshAt !== null && refreshAt > Date.now()) {
        authChannel?.postMessage({ type: 'token-update', token, refreshAt, reply: true })
      }
    }
  }

  // If we don't have a token yet (page reload), ask other tabs
  if (!accessToken) {
    authChannel.postMessage({ type: 'token-request' })
  }
}
