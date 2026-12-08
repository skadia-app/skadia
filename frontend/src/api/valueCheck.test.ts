import { afterEach, describe, expect, it, vi } from 'vitest'

import { ApiError, clearETagCache, storeETagForPath } from '@/api/client'
import { clearToken, setToken } from '@/lib/auth'
import {
  acknowledgeValueDecision,
  applyDeviceValueRules,
  bulkValueDecisions,
  deleteDeviceValueRule,
  deleteValueDecision,
  fetchValueCheck,
  fetchValueJob,
  isTerminalJobStatus,
  isValueJobStarted,
  listDeviceValueRules,
  putDeviceValueRule,
  putValueDecision,
  valueErrorCode,
} from '@/api/valueCheck'

function jsonResponse(body: unknown, init: ResponseInit = {}): Response {
  const headers = new Headers(init.headers)
  if (!headers.has('Content-Type')) headers.set('Content-Type', 'application/json')
  return new Response(JSON.stringify(body), { ...init, headers })
}

function mockFetch(response: () => Response) {
  return vi.spyOn(globalThis, 'fetch').mockImplementation(async () => response())
}

function lastRequest(spy: ReturnType<typeof mockFetch>) {
  const [url, init] = spy.mock.calls.at(-1) as [string, RequestInit]
  return { url, init, headers: init.headers as Record<string, string> }
}

afterEach(() => {
  clearToken()
  clearETagCache()
  vi.restoreAllMocks()
})

describe('value decision calls', () => {
  it('sends the explicit version as If-Match even when an ETag is cached', async () => {
    setToken('token')
    const path = '/activities/act-1/value-decisions/distance'
    storeETagForPath(path, '"99"')
    const spy = mockFetch(() => jsonResponse({ stale: false }))

    await putValueDecision('act-1', 'distance', { source: 'gps' }, 4)

    const req = lastRequest(spy)
    expect(req.url).toBe(`/api/v1${path}`)
    expect(req.init.method).toBe('PUT')
    expect(req.headers['If-Match']).toBe('4')
    expect(JSON.parse(req.init.body as string)).toEqual({ source: 'gps' })
  })

  it('sends If-Match on delete and acknowledge', async () => {
    setToken('token')
    const spy = mockFetch(() => jsonResponse({ stale: false }))

    await deleteValueDecision('act-1', 'elevation', 7)
    expect(lastRequest(spy).init.method).toBe('DELETE')
    expect(lastRequest(spy).headers['If-Match']).toBe('7')

    await acknowledgeValueDecision('act-1', 'moving_time', 0)
    expect(lastRequest(spy).url).toBe('/api/v1/activities/act-1/value-decisions/moving_time/acknowledge')
    expect(lastRequest(spy).init.method).toBe('POST')
    expect(lastRequest(spy).headers['If-Match']).toBe('0')
  })

  it('returns the job union on 202 and the value check on 200', async () => {
    setToken('token')
    mockFetch(() => jsonResponse({ job_id: 'job-1', status: 'started' }, { status: 202 }))
    const started = await putValueDecision('act-1', 'elevation', { source: 'dem' }, 1)
    expect(isValueJobStarted(started)).toBe(true)
    expect(isValueJobStarted(started) && started.job_id).toBe('job-1')

    vi.restoreAllMocks()
    mockFetch(() => jsonResponse({ stale: false, derived_fields: [] }))
    const done = await putValueDecision('act-1', 'elevation', { source: 'file' }, 1)
    expect(isValueJobStarted(done)).toBe(false)
  })
})

describe('value check reads and jobs', () => {
  it('unwraps the value_check member, null for a multisport parent', async () => {
    setToken('token')
    mockFetch(() => jsonResponse({ value_check: null }))
    await expect(fetchValueCheck('act-1')).resolves.toBeNull()
  })

  it('reads the job by id', async () => {
    setToken('token')
    const spy = mockFetch(() => jsonResponse({ id: 'j', job_type: 'value_bulk', status: 'running' }))
    await fetchValueJob('j')
    expect(lastRequest(spy).url).toBe('/api/v1/value-jobs/j')
  })

  it('posts bulk requests and device rule calls to the hardware routes', async () => {
    setToken('token')
    const spy = mockFetch(() => jsonResponse({ job_id: '', activities: 0 }, { status: 200 }))
    await bulkValueDecisions({ action: 'ignore', metrics: ['distance'] })
    expect(lastRequest(spy).url).toBe('/api/v1/activities/value-decisions/bulk')
    expect(JSON.parse(lastRequest(spy).init.body as string)).toEqual({ action: 'ignore', metrics: ['distance'] })

    await applyDeviceValueRules('dev-1', true)
    expect(lastRequest(spy).url).toBe('/api/v1/hardware/dev-1/value-rules/apply')
    expect(JSON.parse(lastRequest(spy).init.body as string)).toEqual({ dry_run: true })

    await putDeviceValueRule('dev-1', 'distance', 'strict')
    expect(lastRequest(spy).url).toBe('/api/v1/hardware/dev-1/value-rules/distance')
    expect(JSON.parse(lastRequest(spy).init.body as string)).toEqual({ policy: 'strict' })

    spy.mockImplementation(async () => new Response(null, { status: 204 }))
    await expect(deleteDeviceValueRule('dev-1', 'distance')).resolves.toBeUndefined()
  })

  it('lists device rules from the rules member', async () => {
    setToken('token')
    mockFetch(() => jsonResponse({ rules: [{ metric: 'distance', policy: 'trust' }] }))
    await expect(listDeviceValueRules('dev-1')).resolves.toEqual([{ metric: 'distance', policy: 'trust' }])
  })
})

describe('helpers', () => {
  it('reads the problem code from code or error_code', () => {
    expect(valueErrorCode(new ApiError(409, '', { code: 'split_in_progress' }))).toBe('split_in_progress')
    expect(valueErrorCode(new ApiError(409, '', { error_code: 'already_running' }))).toBe('already_running')
    expect(valueErrorCode(new ApiError(500, 'x'))).toBeNull()
    expect(valueErrorCode(new Error('x'))).toBeNull()
  })

  it('knows the terminal job statuses', () => {
    for (const s of ['completed', 'completed_with_errors', 'failed', 'cancelled']) {
      expect(isTerminalJobStatus(s)).toBe(true)
    }
    for (const s of ['pending', 'running', 'started']) expect(isTerminalJobStatus(s)).toBe(false)
  })
})
