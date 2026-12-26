import { act, renderHook, waitFor } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { useAuthImage } from '@/hooks/useAuthImage'
import { API_BASE } from '@/api/client'

afterEach(() => {
  vi.restoreAllMocks()
})

describe('useAuthImage', () => {
  it('asks the server before it reuses a stored copy, and aborts the request on unmount', async () => {
    const calls: { url: string; init?: RequestInit }[] = []
    vi.spyOn(globalThis, 'fetch').mockImplementation((input: RequestInfo | URL, init?: RequestInit) => {
      calls.push({ url: String(input), init })
      return Promise.resolve(new Response('image-bytes', { status: 200 }))
    })
    const createObjectURL = vi.spyOn(URL, 'createObjectURL').mockReturnValue('blob:cover')
    vi.spyOn(URL, 'revokeObjectURL').mockImplementation(() => {})

    const { result, unmount } = renderHook(() => useAuthImage('/tags/tag-1/cover'))

    await waitFor(() => expect(result.current).toBe('blob:cover'))
    expect(createObjectURL).toHaveBeenCalledTimes(1)
    expect(calls).toHaveLength(1)
    expect(calls[0].url).toBe(`${API_BASE}/tags/tag-1/cover`)
    expect(calls[0].init?.cache).toBe('no-cache')

    const signal = calls[0].init?.signal
    expect(signal?.aborted).toBe(false)
    unmount()
    expect(signal?.aborted).toBe(true)
  })

  it('shows nothing when the request fails', async () => {
    const fetchSpy = vi
      .spyOn(globalThis, 'fetch')
      .mockResolvedValue(new Response('{"error":"not found"}', { status: 404 }))
    const createObjectURL = vi.spyOn(URL, 'createObjectURL').mockReturnValue('blob:cover')

    const { result } = renderHook(() => useAuthImage('/tags/tag-1/cover'))

    await waitFor(() => expect(fetchSpy).toHaveBeenCalled())
    // Let the refused request end before the result is read.
    await act(async () => {
      await new Promise(resolve => setTimeout(resolve, 0))
    })
    expect(createObjectURL).not.toHaveBeenCalled()
    expect(result.current).toBeNull()
  })
})
