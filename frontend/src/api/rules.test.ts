import { afterEach, expect, it, vi } from 'vitest'
import { clearETagCache, storeETagForPath } from './client'
import { updateRule } from './rules'

afterEach(() => {
  clearETagCache()
  vi.restoreAllMocks()
})

it('uses the pinned rule revision in both preconditions even with a newer cached ETag', async () => {
  storeETagForPath('/automation-rules/rule', '"7"')
  const fetch = vi.spyOn(globalThis, 'fetch').mockResolvedValue(new Response('{}'))
  await updateRule('rule', { version: 3, name: 'Draft' })
  const [, request] = fetch.mock.calls[0]
  expect(new Headers(request?.headers).get('If-Match')).toBe('"3"')
  expect(JSON.parse(request?.body as string)).toEqual({ version: 3, name: 'Draft' })
})
