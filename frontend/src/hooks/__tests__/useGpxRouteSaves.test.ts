import { act, renderHook, waitFor } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { clearETagCache, getCachedETag } from '@/api/client'
import type { CreateGpxRouteRequest } from '@/api/routes'
import { resetAuthSession } from '@/lib/authSession'
import { UUID_PATTERN } from '@/lib/uuid'
import { makeFakeRoute } from '@/test-utils/routeFixtures'
import { useGpxRouteSaves, type GpxSaveEntry } from '../useGpxRouteSaves'

function entry(id: number): GpxSaveEntry {
  return {
    id,
    route: {
      name: `Line ${id}`,
      sport_type: 'hiking',
      profile: 'hiking',
      geometry_geojson: '{}',
      segments: [],
      waypoints: [],
    },
  }
}

function setup() {
  const fetch = vi.spyOn(globalThis, 'fetch').mockRejectedValue(new Error('Lost response'))
  const hook = renderHook((scope: object | symbol | null) => useGpxRouteSaves(scope), {
    initialProps: Symbol('draft') as object | symbol | null,
    reactStrictMode: true,
  })
  const body = (n: number): CreateGpxRouteRequest => JSON.parse(fetch.mock.calls[n][1]!.body as string)
  return { ...hook, fetch, body }
}

const success = (status = 201, version = 1) =>
  Response.json(
    { ...makeFakeRoute({ id: 'stored', version }), tags: [{ id: 'current' }] },
    { status, headers: { ETag: `"${version}"` } },
  )

function pendingResponse() {
  let answer!: (response: Response) => void
  const pending = new Promise<Response>(resolve => {
    answer = resolve
  })
  return { pending, answer }
}

afterEach(() => {
  vi.restoreAllMocks()
  clearETagCache()
})

describe('GPX route operations', () => {
  it('snapshots the selection in order and blocks duplicate clicks until completion', async () => {
    const { result, fetch, body } = setup()
    const first = pendingResponse()
    fetch.mockReturnValueOnce(first.pending).mockResolvedValueOnce(success())
    const last = entry(0)
    await act(async () => {
      const batch = result.current.save([entry(9), last, entry(9)])
      last.route.name = 'Edited'
      expect((await result.current.save([entry(3)])).size).toBe(0)
      expect(fetch).toHaveBeenCalledTimes(1)
      first.answer(success())
      expect([...(await batch).keys()]).toEqual([9, 0])
    })
    expect(body(0).route.name).toBe('Line 9')
    expect(body(1).route.name).toBe('Line 0')
    expect(body(0)).not.toHaveProperty('id')
    expect(body(0)).not.toHaveProperty('tag_ids')
    expect(body(0).operation_id).toMatch(UUID_PATTERN)
    expect(body(1).operation_id).not.toEqual(body(0).operation_id)
    expect(result.current.pendingId).toBeNull()
    await act(async () => {
      await result.current.save([entry(9)])
    })
    expect(fetch).toHaveBeenCalledTimes(2)
  })

  it('skips duplicates, limits copy consent to that revision and replays exactly the lost copy with its tags', async () => {
    const { result, fetch, body } = setup()
    const row = { ...entry(2), tag_ids: ['original'] }
    fetch
      .mockResolvedValueOnce(Response.json({ code: 'duplicate' }, { status: 409 }))
      .mockResolvedValueOnce(success())
      .mockRejectedValueOnce(new TypeError())
      .mockResolvedValueOnce(success(200))
    await act(async () => {
      await result.current.save([row, entry(3)])
    })
    expect(result.current.results.get(2)?.kind).toBe('duplicate')
    expect(result.current.results.get(3)?.kind).toBe('saved')
    await act(async () => {
      await result.current.saveCopy({ ...row, tag_ids: ['different'] })
      await result.current.saveCopy(entry(3))
      await result.current.save([row])
    })
    expect(fetch).toHaveBeenCalledTimes(2)
    await act(async () => {
      await result.current.saveCopy(row)
    })
    expect(result.current.results.get(2)?.kind).toBe('uncertain')
    expect(body(2)).toEqual({ ...body(0), allow_copy: true, operation_id: expect.any(String) })
    expect(body(2).operation_id).not.toBe(body(0).operation_id)
    row.tag_ids.push('additional')
    row.route.name = 'Edited'
    await act(async () => {
      await result.current.save([row])
      await result.current.saveCopy(row)
      expect(fetch).toHaveBeenCalledTimes(3)
      await result.current.retry(2)
    })
    expect(fetch.mock.calls[3][1]!.body).toBe(fetch.mock.calls[2][1]!.body)
    expect(result.current.results.get(2)).toMatchObject({
      kind: 'saved',
      status: 200,
      route: { tags: [{ id: 'current' }] },
    })
    expect(getCachedETag('/routes/stored')).toBeUndefined()
    expect(fetch).toHaveBeenCalledTimes(4)
  })

  it('cancels the in-flight row, keeps confirmed successes and never starts the remaining requests', async () => {
    const { result, fetch, body } = setup()
    const second = pendingResponse()
    fetch.mockResolvedValueOnce(success()).mockReturnValueOnce(second.pending).mockResolvedValueOnce(success(200, 3))
    let batch!: ReturnType<typeof result.current.save>
    act(() => {
      batch = result.current.save([entry(1), entry(0), entry(2)])
    })
    await waitFor(() => expect(result.current.pendingId).toBe(0))
    await act(async () => {
      result.current.cancel()
      expect(fetch.mock.calls[1][1]?.signal?.aborted).toBe(true)
      second.answer(success())
      await batch
    })
    expect(result.current.results.get(1)?.kind).toBe('saved')
    expect(result.current.results.get(0)?.kind).toBe('uncertain')
    expect(result.current.results.has(2)).toBe(false)
    expect(fetch).toHaveBeenCalledTimes(2)
    await act(async () => {
      await result.current.retry(0)
    })
    expect(body(2)).toEqual(body(1))
    expect(result.current.results.get(0)).toMatchObject({ kind: 'changed', status: 200, route: { version: 3 } })
    expect(getCachedETag('/routes/stored')).toBeUndefined()
    await act(async () => {
      await result.current.saveCopy(entry(0))
      await result.current.save([entry(0)])
    })
    expect(fetch).toHaveBeenCalledTimes(3)
  })

  it('retains the unresolved operation when a replay is rate limited', async () => {
    const { result, fetch, body } = setup()
    fetch
      .mockRejectedValueOnce(new TypeError())
      .mockResolvedValueOnce(new Response(null, { status: 429 }))
      .mockResolvedValueOnce(success(200))
    await act(async () => {
      await result.current.save([entry(1)])
      await result.current.retry(1)
    })
    expect(result.current.results.get(1)?.kind).toBe('uncertain')
    await act(async () => {
      await result.current.save([{ ...entry(1), tag_ids: ['changed'] }])
      await result.current.retry(1)
    })
    expect(body(2)).toEqual(body(0))
    expect(result.current.results.get(1)?.kind).toBe('saved')
  })

  it('keeps failures local to each row and distinguishes a conflict from a duplicate and an ambiguous response', async () => {
    const { result, fetch } = setup()
    fetch
      .mockResolvedValueOnce(Response.json({ code: 'operation_conflict' }, { status: 409 }))
      .mockResolvedValueOnce(new Response(null, { status: 413 }))
      .mockResolvedValueOnce(new Response(null, { status: 502 }))
      .mockResolvedValueOnce(new Response('invalid', { status: 201 }))
      .mockResolvedValueOnce(success())
    await act(async () => {
      await result.current.save([1, 2, 3, 4, 5].map(entry))
    })
    expect(result.current.results.get(1)).toEqual({ kind: 'failed', status: 409, code: 'operation_conflict' })
    expect(result.current.results.get(2)).toMatchObject({ kind: 'failed', status: 413 })
    expect(result.current.results.get(3)?.kind).toBe('uncertain')
    expect(result.current.results.get(4)?.kind).toBe('uncertain')
    expect(result.current.results.get(5)?.kind).toBe('saved')
    await act(async () => {
      await result.current.saveCopy(entry(1))
    })
    expect(fetch).toHaveBeenCalledTimes(5)
  })

  it('allows the first save of an idle draft after a cached return', async () => {
    const { result, fetch } = setup()
    fetch.mockResolvedValueOnce(success())
    await act(async () => {
      window.dispatchEvent(new PageTransitionEvent('pagehide', { persisted: true }))
      await result.current.save([entry(0)])
      expect(fetch).not.toHaveBeenCalled()
      window.dispatchEvent(new PageTransitionEvent('pageshow', { persisted: true }))
      await result.current.save([entry(0)])
    })
    expect(result.current.results.get(0)?.kind).toBe('saved')
    expect(fetch).toHaveBeenCalledOnce()
  })

  it('resumes a cached draft without replaying on its own or losing a pending copy', async () => {
    const { result, fetch, body } = setup()
    const row = entry(0)
    const late = pendingResponse()
    fetch
      .mockResolvedValueOnce(Response.json({ code: 'duplicate' }, { status: 409 }))
      .mockReturnValueOnce(late.pending)
      .mockResolvedValueOnce(success(200))
    await act(async () => {
      await result.current.save([row])
    })
    let copy!: ReturnType<typeof result.current.saveCopy>
    act(() => {
      copy = result.current.saveCopy(row)
    })
    const transition = (name: string) =>
      act(() => {
        window.dispatchEvent(new PageTransitionEvent(name, { persisted: true }))
      })
    transition('pagehide')
    expect(fetch.mock.calls[1][1]?.signal?.aborted).toBe(true)
    transition('pageshow')
    await act(async () => {
      late.answer(success())
      expect((await copy).size).toBe(0)
    })
    expect(result.current.results.get(0)?.kind).toBe('uncertain')
    expect(fetch).toHaveBeenCalledTimes(2)
    await act(async () => {
      await result.current.retry(0)
    })
    expect(body(2)).toEqual(body(1))
    expect(body(2).allow_copy).toBe(true)
    expect(result.current.results.get(0)?.kind).toBe('saved')
    transition('pagehide')
    act(() => resetAuthSession())
    transition('pageshow')
    await act(async () => {
      await result.current.save([entry(1)])
    })
    expect(fetch).toHaveBeenCalledTimes(3)
  })

  it.each(['replace', 'logout', 'pagehide', 'unmount'] as const)(
    'discards late results and old retries on %s',
    async event => {
      const { result, fetch, body, rerender, unmount } = setup()
      const actions = result.current
      await act(async () => {
        await actions.save([entry(0)])
      })
      const response = pendingResponse()
      fetch.mockReturnValueOnce(response.pending).mockResolvedValueOnce(success())
      let batch!: ReturnType<typeof actions.save>
      act(() => {
        batch = actions.save([entry(1), entry(2)])
      })
      if (event === 'logout') act(() => resetAuthSession())
      if (event === 'pagehide')
        act(() => {
          window.dispatchEvent(new Event('pagehide'))
        })
      if (event === 'unmount') unmount()
      if (event === 'replace') rerender({})
      expect(fetch.mock.calls[1][1]?.signal?.aborted).toBe(true)
      await act(async () => {
        response.answer(success())
        expect((await batch).size).toBe(0)
        await actions.retry(0)
        await actions.save([entry(3)])
      })
      expect(fetch).toHaveBeenCalledTimes(2)
      if (event === 'unmount') return
      expect(result.current.results.size).toBe(0)
      if (event !== 'replace') rerender({})
      await act(async () => {
        await result.current.save([entry(0)])
      })
      expect(body(2).operation_id).not.toBe(body(0).operation_id)
      expect(result.current.results.get(0)?.kind).toBe('saved')
    },
  )
})
