import { isPublicPath } from './publicPaths'
import { afterEach, describe, expect, it, vi } from 'vitest'

import {
  clearToken,
  getToken,
  initAuthSync,
  initVisibilityRefresh,
  redirectToLogin,
  refreshToken,
  sessionTemporarilyUnavailable,
  setToken,
  tryRestoreSession,
} from './auth'

afterEach(() => {
  clearToken()
  vi.useRealTimers()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

const oldToken = `header.${btoa(JSON.stringify({ sub: 'test', iat: 1 }))}.signature`
const newToken = `header.${btoa(JSON.stringify({ sub: 'test', iat: 2 }))}.signature`

function throttled() {
  return new Response(null, { status: 429, headers: { 'Retry-After': '12' } })
}

describe('session refresh', () => {
  it('ignores stale token broadcasts during a rotation and a server cooldown', async () => {
    vi.useFakeTimers()
    const postMessage = vi.fn()
    let receive!: (data: unknown) => void
    vi.stubGlobal(
      'BroadcastChannel',
      class {
        postMessage = postMessage
        set onmessage(handler: (event: { data: unknown }) => void) {
          receive = data => handler({ data })
        }
      },
    )
    setToken(newToken)
    initAuthSync()
    const request = vi
      .spyOn(globalThis, 'fetch')
      .mockResolvedValueOnce(throttled())
      .mockResolvedValueOnce(new Response(null, { status: 429, headers: { 'Retry-After': '60' } }))
    const pending = refreshToken()
    await vi.advanceTimersByTimeAsync(1)
    receive({ type: 'token-update', token: newToken })
    receive({ type: 'token-update', token: oldToken })
    await vi.advanceTimersByTimeAsync(12000)
    expect(await pending).toBe(false)
    receive({ type: 'token-request' })
    expect(postMessage).not.toHaveBeenCalled()
    receive({ type: 'token-update', token: newToken, reply: true })
    receive({ type: 'token-update', token: oldToken })
    expect(await refreshToken()).toBe(false)
    expect(getToken()).toBe(newToken)
    expect(request).toHaveBeenCalledTimes(2)
  })

  it.each([839, 840, 900, -900])('schedules by issued lifetime with %i seconds of clock skew', async skew => {
    vi.useFakeTimers()
    const issued = 1700000000
    vi.setSystemTime((issued + skew) * 1000)
    const token = (iat: number) => `h.${btoa(JSON.stringify({ sub: 'test', iat, exp: iat + 900 }))}.s`
    const request = vi
      .spyOn(globalThis, 'fetch')
      .mockResolvedValueOnce(Response.json({ token: token(issued + 840) }))
      .mockResolvedValue(new Response(null, { status: 401 }))
    setToken(token(issued))
    await vi.advanceTimersByTimeAsync(839_999)
    expect(request).not.toHaveBeenCalled()
    await vi.advanceTimersByTimeAsync(1001)
    expect(request).toHaveBeenCalledOnce()
    expect(getToken()).toBe(token(issued + 840))
  })

  it('bounds temporary failures without broadcasting logout and retries later', async () => {
    vi.useFakeTimers()
    setToken(oldToken)
    const request = vi
      .spyOn(globalThis, 'fetch')
      .mockRejectedValueOnce(new Error('offline'))
      .mockResolvedValueOnce(new Response(null, { status: 503 }))
      .mockResolvedValueOnce(throttled())
      .mockResolvedValueOnce(Response.json({ token: newToken }))
    const refreshing = refreshToken()
    await vi.advanceTimersByTimeAsync(10_001)
    expect(await refreshing).toBe(false)
    expect(request).toHaveBeenCalledTimes(3)
    expect(getToken()).toBe(oldToken)
    expect(sessionTemporarilyUnavailable()).toBe(true)
    await vi.advanceTimersByTimeAsync(60_000)
    expect(getToken()).toBe(newToken)
    expect(sessionTemporarilyUnavailable()).toBe(false)
  })

  it('returns control during a long rate limit and respects Retry-After on another attempt', async () => {
    vi.useFakeTimers()
    const request = vi
      .spyOn(globalThis, 'fetch')
      .mockResolvedValueOnce(new Response(null, { status: 429, headers: { 'Retry-After': '60' } }))
      .mockResolvedValueOnce(Response.json({ token: newToken }))
    expect(await tryRestoreSession()).toBe(false)
    expect(sessionTemporarilyUnavailable()).toBe(true)
    await vi.advanceTimersByTimeAsync(59_999)
    expect(await tryRestoreSession()).toBe(false)
    expect(request).toHaveBeenCalledOnce()
    await vi.advanceTimersByTimeAsync(1)
    expect(await tryRestoreSession()).toBe(true)
    expect(request).toHaveBeenCalledTimes(2)
  })

  it('shares retries and keeps the token until refresh succeeds', async () => {
    vi.useFakeTimers()
    setToken(oldToken)
    const request = vi
      .spyOn(globalThis, 'fetch')
      .mockResolvedValueOnce(throttled())
      .mockResolvedValueOnce(throttled())
      .mockResolvedValueOnce(Response.json({ token: newToken }))
    const first = refreshToken()
    const second = refreshToken()
    await vi.advanceTimersByTimeAsync(11999)
    expect(request).toHaveBeenCalledTimes(1)
    expect(getToken()).toBe(oldToken)
    await vi.advanceTimersByTimeAsync(12000)
    expect(request).toHaveBeenCalledTimes(2)
    expect(getToken()).toBe(oldToken)
    await vi.advanceTimersByTimeAsync(1)
    await expect(Promise.all([first, second])).resolves.toEqual([true, true])
    expect(getToken()).toBe(newToken)
  })

  it('cancels the pending retry on logout', async () => {
    vi.useFakeTimers()
    const request = vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(throttled())
    const restore = tryRestoreSession()
    await vi.advanceTimersByTimeAsync(1)
    clearToken()
    await vi.advanceTimersByTimeAsync(12000)
    expect(await restore).toBe(false)
    expect(request).toHaveBeenCalledTimes(1)
    expect(getToken()).toBeNull()
  })

  it('uses the token supplied by another tab while waiting for the rotation lock', async () => {
    const request = vi.spyOn(globalThis, 'fetch').mockResolvedValue(new Response(null, { status: 401 }))
    const lock = vi.fn(async (_: string, run: () => Promise<unknown>) => {
      setToken('other-tab')
      return run()
    })
    vi.stubGlobal('navigator', { locks: { request: lock } })
    expect(await tryRestoreSession()).toBe(true)
    expect(lock).toHaveBeenCalledOnce()
    expect(request).not.toHaveBeenCalled()
  })
})

describe('public licenses page', () => {
  it('matches only the exact path with an optional trailing slash', () => {
    expect(isPublicPath('/licenses')).toBe(true)
    expect(isPublicPath('/licenses/')).toBe(true)
    for (const path of ['/licenses//', '/licenses/account', '/licenses-old', '/licensesXYZ', '/LICENSES']) {
      expect(isPublicPath(path)).toBe(false)
    }
    expect(isPublicPath('/callback/provider')).toBe(true)
  })

  it('stays public across a failed session, visibility changes and cross-tab logout', () => {
    const location = { pathname: '/licenses/', href: '/licenses/?lang=en', search: '?lang=en' }
    vi.stubGlobal('window', { location })
    const fetch = vi.spyOn(globalThis, 'fetch')
    const doc = new EventTarget()
    vi.stubGlobal('document', Object.assign(doc, { visibilityState: 'visible' }))
    let logout!: () => void
    vi.stubGlobal(
      'BroadcastChannel',
      class {
        postMessage = vi.fn()
        set onmessage(handler: (event: { data: unknown }) => void) {
          logout = () => handler({ data: { type: 'logout' } })
        }
      },
    )
    initAuthSync()
    initVisibilityRefresh()
    redirectToLogin()
    doc.dispatchEvent(new Event('visibilitychange'))
    setToken(oldToken)
    logout()
    expect(getToken()).toBeNull()
    expect(fetch).not.toHaveBeenCalled()
    expect(location.href).toBe('/licenses/?lang=en')
    location.pathname = '/licenses-private'
    redirectToLogin()
    expect(location.href).toBe('/login?returnTo=%2Flicenses-private%3Flang%3Den')
  })
})
