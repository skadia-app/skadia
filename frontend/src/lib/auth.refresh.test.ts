import { afterEach, describe, expect, it, vi } from 'vitest'

import { clearToken, getToken, refreshToken, setToken, tryRestoreSession } from './auth'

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
