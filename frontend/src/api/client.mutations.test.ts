import { afterEach, describe, expect, it, vi } from 'vitest'

import {
  ApiError,
  apiClient,
  apiDownload,
  apiResponse,
  apiUpload,
  getCachedETag,
  storeETagForPath,
  throwOnApiResponse,
} from '@/api/client'
import { apiFetch, clearToken, getToken, setToken } from '@/lib/auth'
import { queryClient } from '@/lib/queryClient'

function sessionToken(sub: string, iat: number) {
  return `header.${btoa(JSON.stringify({ sub, iat }))}.signature`
}
const oldToken = sessionToken('test', 1)
const newToken = sessionToken('test', 2)

function jsonResponse(body: unknown, init: ResponseInit = {}): Response {
  const headers = new Headers(init.headers)
  if (!headers.has('Content-Type')) headers.set('Content-Type', 'application/json')
  return new Response(JSON.stringify(body), { ...init, headers })
}

async function captureApiError(promise: Promise<unknown>): Promise<ApiError> {
  try {
    await promise
  } catch (err) {
    expect(err).toBeInstanceOf(ApiError)
    return err as ApiError
  }
  throw new Error('expected ApiError')
}

afterEach(() => {
  clearToken()
  vi.restoreAllMocks()
})

describe('apiDownload', () => {
  it('retries an authenticated image GET with the refreshed token', async () => {
    setToken(oldToken)
    const fetch = vi
      .spyOn(globalThis, 'fetch')
      .mockResolvedValueOnce(new Response(null, { status: 401 }))
      .mockResolvedValueOnce(jsonResponse({ token: newToken }))
      .mockResolvedValueOnce(new Response('image data', { headers: { 'Content-Type': 'image/jpeg' } }))

    const path = '/api/v1/custom-maps/map-1/markers/marker-1/image?v=file-1'
    const result = await apiDownload(path)
    expect(await result.blob.text()).toBe('image data')
    expect(fetch).toHaveBeenNthCalledWith(
      1,
      path,
      expect.objectContaining({
        headers: { Authorization: `Bearer ${oldToken}` },
      }),
    )
    expect(fetch).toHaveBeenNthCalledWith(
      3,
      path,
      expect.objectContaining({
        headers: { Authorization: `Bearer ${newToken}` },
      }),
    )
  })
})

describe('throwOnApiResponse', () => {
  it('throws ApiError with parsed json for non-ok apiFetch responses', async () => {
    const error = await captureApiError(
      throwOnApiResponse(
        jsonResponse(
          { error_code: 'storage_quota_exceeded', code: 'quota_exceeded', message: 'Zu groß' },
          { status: 409 },
        ),
      ),
    )

    expect(error.status).toBe(409)
    expect(error.json?.error_code).toBe('storage_quota_exceeded')
    expect(error.json?.code).toBe('quota_exceeded')
  })

  it('throws ApiError with raw body for text and empty non-ok responses', async () => {
    const textError = await captureApiError(
      throwOnApiResponse(
        new Response('plain failure', {
          status: 500,
          headers: { 'Content-Type': 'text/plain' },
        }),
      ),
    )
    expect(textError.status).toBe(500)
    expect(textError.body).toBe('plain failure')
    expect(textError.json).toBeUndefined()

    const emptyError = await captureApiError(throwOnApiResponse(new Response(null, { status: 503 })))
    expect(emptyError.status).toBe(503)
    expect(emptyError.body).toBe('')
    expect(emptyError.json).toBeUndefined()
  })

  it('returns null for empty successes and parses json success bodies', async () => {
    await expect(throwOnApiResponse(new Response(null, { status: 204 }))).resolves.toBeNull()
    await expect(throwOnApiResponse(new Response(null, { status: 202 }))).resolves.toBeNull()
    await expect(
      throwOnApiResponse(
        new Response('accepted', {
          status: 202,
          headers: { 'Content-Type': 'text/plain' },
        }),
      ),
    ).resolves.toBeNull()

    await expect(throwOnApiResponse<{ ok: boolean }>(jsonResponse({ ok: true }, { status: 200 }))).resolves.toEqual({
      ok: true,
    })
  })

  it('does not retry non-idempotent POST after a 401 apiFetch response', async () => {
    setToken(oldToken)
    const calls: Array<{ url: string; init?: RequestInit }> = []
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = typeof input === 'string' ? input : input instanceof URL ? input.href : input.url
      calls.push({ url, init })
      if (url.endsWith('/auth/refresh')) {
        return jsonResponse({ token: newToken }, { status: 200 })
      }
      return jsonResponse({ error_code: 'token_expired' }, { status: 401 })
    })

    await expect(
      throwOnApiResponse(apiFetch('/api/v1/activities/act-1/lifts/recalculate-all', { method: 'POST' })),
    ).rejects.toMatchObject({ status: 401 })

    const postCalls = calls.filter(call => call.url === '/api/v1/activities/act-1/lifts/recalculate-all')
    expect(postCalls).toHaveLength(1)
    expect(calls.some(call => call.url.endsWith('/auth/refresh'))).toBe(true)
  })

  it('does not retry non-idempotent POST after a 401 apiClient response', async () => {
    setToken(oldToken)
    const calls: Array<{ url: string; init?: RequestInit }> = []
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = typeof input === 'string' ? input : input instanceof URL ? input.href : input.url
      calls.push({ url, init })
      if (url.endsWith('/auth/refresh')) {
        return jsonResponse({ token: newToken }, { status: 200 })
      }
      return jsonResponse({ error_code: 'token_expired' }, { status: 401 })
    })

    await expect(apiClient('/admin/storage/reconcile', { method: 'POST' })).rejects.toMatchObject({ status: 401 })

    const postCalls = calls.filter(call => call.url.endsWith('/admin/storage/reconcile'))
    expect(postCalls).toHaveLength(1)
    expect(calls.some(call => call.url.endsWith('/auth/refresh'))).toBe(true)
  })

  it('does not retry upload POST after a 401 response', async () => {
    setToken(oldToken)
    const calls: Array<{ url: string; init?: RequestInit }> = []
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = typeof input === 'string' ? input : input instanceof URL ? input.href : input.url
      calls.push({ url, init })
      if (url.endsWith('/auth/refresh')) {
        return jsonResponse({ token: newToken }, { status: 200 })
      }
      return jsonResponse({ error_code: 'token_expired' }, { status: 401 })
    })

    const fd = new FormData()
    fd.append('files', new Blob(['payload']), 'payload.fit')
    await expect(apiUpload('/activities/upload', fd)).rejects.toMatchObject({ status: 401 })

    const uploadCalls = calls.filter(call => call.url.endsWith('/activities/upload'))
    expect(uploadCalls).toHaveLength(1)
    expect(calls.some(call => call.url.endsWith('/auth/refresh'))).toBe(true)
  })

  it('retries an upload once after a token refresh when it carries an idempotency key', async () => {
    setToken(oldToken)
    const uploadCalls: Array<{ headers: Record<string, string> }> = []
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = typeof input === 'string' ? input : input instanceof URL ? input.href : input.url
      if (url.endsWith('/auth/refresh')) {
        return jsonResponse({ token: newToken }, { status: 200 })
      }
      uploadCalls.push({ headers: init?.headers as Record<string, string> })
      if (uploadCalls.length === 1) return jsonResponse({ error_code: 'token_expired' }, { status: 401 })
      return jsonResponse({ activity: { id: 'act-1' } }, { status: 201 })
    })

    const fd = new FormData()
    fd.append('file', new Blob(['payload']), 'payload.fit')
    await expect(apiUpload('/activities/upload', fd, { idempotencyKey: 'key-1' })).resolves.toEqual({
      activity: { id: 'act-1' },
    })

    expect(uploadCalls).toHaveLength(2)
    expect(uploadCalls[0].headers['Idempotency-Key']).toBe('key-1')
    expect(uploadCalls[1].headers['Idempotency-Key']).toBe('key-1')
    expect(uploadCalls[0].headers.Authorization).toBe(`Bearer ${oldToken}`)
    expect(uploadCalls[1].headers.Authorization).toBe(`Bearer ${newToken}`)
  })

  it('gives up after a second 401 on a retried upload', async () => {
    setToken(oldToken)
    let uploadCalls = 0
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input: RequestInfo | URL) => {
      const url = typeof input === 'string' ? input : input instanceof URL ? input.href : input.url
      if (url.endsWith('/auth/refresh')) {
        return jsonResponse({ token: newToken }, { status: 200 })
      }
      uploadCalls += 1
      return jsonResponse({ error_code: 'token_expired' }, { status: 401 })
    })

    const fd = new FormData()
    fd.append('file', new Blob(['payload']), 'payload.fit')
    await expect(apiUpload('/activities/upload', fd, { idempotencyKey: 'key-1' })).rejects.toMatchObject({
      status: 401,
    })
    expect(uploadCalls).toBe(2)
  })

  it('handles empty 204 responses after an idempotent retry', async () => {
    setToken(oldToken)
    const calls: Array<{ url: string; init?: RequestInit }> = []
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = typeof input === 'string' ? input : input instanceof URL ? input.href : input.url
      calls.push({ url, init })
      if (url.endsWith('/auth/refresh')) {
        return jsonResponse({ token: newToken }, { status: 200 })
      }
      if (calls.filter(call => call.url.endsWith('/import-queue/q1')).length === 1) {
        return jsonResponse({ error_code: 'token_expired' }, { status: 401 })
      }
      return new Response(null, { status: 204 })
    })

    await expect(apiClient<void>('/import-queue/q1', { method: 'DELETE' })).resolves.toBeNull()

    const deleteCalls = calls.filter(call => call.url.endsWith('/import-queue/q1'))
    expect(deleteCalls).toHaveLength(2)
  })

  it('rejects cross-origin and protocol-relative URLs before sending credentials', async () => {
    setToken('secret-token')
    const fetchSpy = vi.spyOn(globalThis, 'fetch')

    await expect(apiClient('https://evil.example/api/v1/me')).rejects.toMatchObject({ status: 400 })
    await expect(apiClient('//evil.example/api/v1/me')).rejects.toMatchObject({ status: 400 })
    expect(fetchSpy).not.toHaveBeenCalled()
  })
})

describe('account switches during requests', () => {
  const accountA = sessionToken('account-a', 1)
  const accountB = sessionToken('account-b', 1)
  const path = '/settings/hotfolder'

  afterEach(() => {
    vi.useRealTimers()
  })

  it('discards a response if the account switches before caching the ETag', async () => {
    setToken(accountA)
    const response = jsonResponse({}, { headers: { ETag: '"account-a"' } })
    vi.spyOn(response, 'ok', 'get').mockImplementation(() => {
      queueMicrotask(() => setToken(accountB))
      return true
    })
    vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(response)

    await expect(apiResponse(path)).rejects.toMatchObject({ status: 401 })
    expect(getToken()).toBe(accountB)
    expect(getCachedETag(path)).toBeUndefined()
  })

  it('discards a download if the account switches while reading the body', async () => {
    setToken(accountA)
    const response = new Response('image data')
    vi.spyOn(response, 'blob').mockImplementation(async () => {
      setToken(accountB)
      return new Blob(['image data'])
    })
    vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(response)

    await expect(apiDownload('/api/v1/custom-maps/map-1/markers/marker-1/image')).rejects.toMatchObject({ status: 401 })
    expect(getToken()).toBe(accountB)
  })

  it('does not retry mutations or an upload as the account that signs in during a 429', async () => {
    vi.useFakeTimers()
    setToken(accountA)
    queryClient.setQueryData(['account-data'], 'old data')
    storeETagForPath(path, '"old"')
    const request = vi
      .spyOn(globalThis, 'fetch')
      .mockImplementation(async input =>
        String(input).endsWith('/auth/refresh')
          ? new Response(null, { status: 429, headers: { 'Retry-After': '4' } })
          : new Response(null, { status: 401 }),
      )
    const operations = Promise.allSettled([
      apiClient(path, { method: 'PUT', body: { hotfolder_enabled: true } }),
      apiClient('/replayable', { method: 'POST', retryAfterRefresh: true }),
      apiUpload('/upload', new FormData(), { idempotencyKey: 'test' }),
      throwOnApiResponse(apiFetch('/api/v1/item', { method: 'DELETE' })),
    ])
    await vi.advanceTimersByTimeAsync(1)
    expect(request).toHaveBeenCalledTimes(5)
    setToken(accountB)
    await vi.advanceTimersByTimeAsync(5000)
    expect((await operations).every(r => r.status === 'rejected')).toBe(true)
    expect(request).toHaveBeenCalledTimes(5)
    expect(getToken()).toBe(accountB)
    expect(queryClient.getQueryData(['account-data'])).toBeUndefined()
    expect(getCachedETag(path)).toBeUndefined()
  })

  it('does not replay a request when refresh itself returns a different account', async () => {
    setToken(accountA)
    const request = vi
      .spyOn(globalThis, 'fetch')
      .mockResolvedValueOnce(new Response(null, { status: 401 }))
      .mockResolvedValueOnce(Response.json({ token: accountB }))
      .mockResolvedValueOnce(new Response(null, { status: 204 }))
    await expect(apiClient(path, { method: 'DELETE' })).rejects.toMatchObject({ status: 401 })
    expect(request).toHaveBeenCalledTimes(2)
    expect(getToken()).toBe(accountB)
  })

  it('ignores a late 401 after another account has signed in', async () => {
    setToken(accountA)
    const request = vi.spyOn(globalThis, 'fetch').mockResolvedValue(new Response(null, { status: 401 }))
    const pending = apiClient(path, { method: 'PUT' })
    setToken(accountB)
    await expect(pending).rejects.toMatchObject({ status: 401 })
    expect(request).toHaveBeenCalledTimes(1)
    expect(getToken()).toBe(accountB)
  })

  it('does not resurrect a pending mutation after logout and login to the same account', async () => {
    setToken(accountA)
    const request = vi.spyOn(globalThis, 'fetch').mockResolvedValue(new Response(null, { status: 401 }))
    const pending = apiClient(path, { method: 'PUT' })
    clearToken()
    setToken(accountA)
    await expect(pending).rejects.toMatchObject({ status: 401 })
    expect(request).toHaveBeenCalledTimes(1)
    expect(getToken()).toBe(accountA)
  })
})
