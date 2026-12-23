import { QueryClientProvider } from '@tanstack/react-query'
import { act, renderHook, waitFor } from '@testing-library/react'
import type { PropsWithChildren } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { clearToken, setToken } from './auth'
import { gearSchemaQueryKey, getActiveSchema, useGearSchema, type EffectiveGearSchema } from './gearSchema'
import { queryClient } from './queryClient'

function token(subject: string) {
  return `header.${btoa(JSON.stringify({ sub: subject }))}.signature`
}

function schemaFor(key: string): EffectiveGearSchema {
  return {
    ...getActiveSchema(),
    componentTypes: [{ key, labelDe: key }],
  }
}

function response(schema: EffectiveGearSchema, etag: string) {
  return Response.json(schema, { headers: { ETag: etag } })
}

function wrapper({ children }: PropsWithChildren) {
  return <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
}

function personalComponentKey(schema: EffectiveGearSchema) {
  return schema.componentTypes?.find(type => type.key.startsWith('personal.'))?.key
}

afterEach(() => {
  clearToken()
  vi.unstubAllGlobals()
})

describe('effective gear schema', () => {
  it('reuses the matching response on 304 and reacts to a changed catalog', async () => {
    setToken(token('account-a'))
    const fetchCatalog = vi
      .fn<typeof fetch>()
      .mockResolvedValueOnce(response(schemaFor('personal.first'), '"one"'))
      .mockResolvedValueOnce(new Response(null, { status: 304 }))
      .mockResolvedValueOnce(response(schemaFor('personal.second'), '"two"'))
    vi.stubGlobal('fetch', fetchCatalog)

    const { result } = renderHook(useGearSchema, { wrapper })
    await waitFor(() => expect(personalComponentKey(result.current)).toBe('personal.first'))
    expect(fetchCatalog.mock.calls[0][0]).toBe('/api/v1/gear/schema')

    await act(() => queryClient.invalidateQueries({ queryKey: gearSchemaQueryKey }))
    expect(new Headers(fetchCatalog.mock.calls[1][1]?.headers).get('If-None-Match')).toBe('"one"')
    expect(personalComponentKey(result.current)).toBe('personal.first')

    await act(() => queryClient.invalidateQueries({ queryKey: gearSchemaQueryKey }))
    await waitFor(() => expect(personalComponentKey(result.current)).toBe('personal.second'))
  })

  it('drops the previous catalog, ignores late responses and sends no validator for the next account', async () => {
    setToken(token('account-a'))
    let finishOldResponse: (value: Response) => void = () => {}
    let finishNewResponse: (value: Response) => void = () => {}
    const fetchCatalog = vi
      .fn<typeof fetch>()
      .mockResolvedValueOnce(response(schemaFor('personal.first'), '"one"'))
      .mockImplementationOnce(() => new Promise(resolve => (finishOldResponse = resolve)))
      .mockImplementationOnce(() => new Promise(resolve => (finishNewResponse = resolve)))
    vi.stubGlobal('fetch', fetchCatalog)

    const { result } = renderHook(useGearSchema, { wrapper })
    await waitFor(() => expect(personalComponentKey(result.current)).toBe('personal.first'))
    void queryClient.invalidateQueries({ queryKey: gearSchemaQueryKey })
    await waitFor(() => expect(fetchCatalog).toHaveBeenCalledTimes(2))

    act(() => setToken(token('account-b')))
    expect(result.current).toBe(getActiveSchema())
    await waitFor(() => expect(fetchCatalog).toHaveBeenCalledTimes(3))
    expect(fetchCatalog.mock.calls[1][1]?.signal?.aborted).toBe(true)
    expect(new Headers(fetchCatalog.mock.calls[2][1]?.headers).get('If-None-Match')).toBeNull()
    expect(new Headers(fetchCatalog.mock.calls[2][1]?.headers).get('Authorization')).toBe(
      `Bearer ${token('account-b')}`,
    )

    await act(async () => finishNewResponse(response(schemaFor('personal.second'), '"two"')))
    await waitFor(() => expect(personalComponentKey(result.current)).toBe('personal.second'))
    await act(async () => finishOldResponse(response(schemaFor('personal.stale'), '"stale"')))
    expect(personalComponentKey(result.current)).toBe('personal.second')

    act(clearToken)
    expect(result.current).toBe(getActiveSchema())
    expect(fetchCatalog).toHaveBeenCalledTimes(3)
  })
})
