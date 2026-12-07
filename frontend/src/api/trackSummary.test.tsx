import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { renderHook, waitFor } from '@testing-library/react'
import type { ReactNode } from 'react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { useActivityTrackSummaries, useActivityTrackSummary } from './trackSummary'

const apiClient = vi.hoisted(() => vi.fn())
vi.mock('./client', () => ({ apiClient }))

function wrapper({ children }: { children: ReactNode }) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return <QueryClientProvider client={client}>{children}</QueryClientProvider>
}

function sharedWrapper() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  )
}

describe('useActivityTrackSummaries', () => {
  beforeEach(() => {
    apiClient.mockReset()
  })

  it('returns one summary per activity in input order and keeps the array stable', async () => {
    apiClient.mockImplementation(async (path: string) => ({ summits: [], path }))

    const { result, rerender } = renderHook(({ ids }) => useActivityTrackSummaries(ids), {
      wrapper,
      initialProps: { ids: ['child-1', 'child-2'] },
    })

    await waitFor(() => expect(result.current.every(Boolean)).toBe(true))
    expect(result.current.map(s => (s as unknown as { path: string }).path)).toEqual([
      '/activities/child-1/track-summary',
      '/activities/child-2/track-summary',
    ])

    const first = result.current
    rerender({ ids: ['child-1', 'child-2'] })
    expect(result.current).toBe(first)
  })

  it('fetches nothing while disabled', () => {
    const { result } = renderHook(() => useActivityTrackSummaries(['child-1'], false), { wrapper })

    expect(result.current).toEqual([undefined])
    expect(apiClient).not.toHaveBeenCalled()
  })

  it('shares the cache with the single-activity track summary', async () => {
    apiClient.mockImplementation(async () => ({ summits: [] }))

    const { result } = renderHook(
      () => ({ single: useActivityTrackSummary('child-1'), many: useActivityTrackSummaries(['child-1']) }),
      { wrapper: sharedWrapper() },
    )

    await waitFor(() => expect(result.current.many[0]).toBeDefined())
    expect(result.current.single.data).toBe(result.current.many[0])
    expect(apiClient).toHaveBeenCalledTimes(1)
  })

  it('leaves a failed summary undefined and keeps the others', async () => {
    apiClient.mockImplementation(async (path: string) => {
      if (path.includes('child-1')) throw new Error('boom')
      return { summits: [] }
    })

    const { result } = renderHook(() => useActivityTrackSummaries(['child-1', 'child-2']), { wrapper })

    await waitFor(() => expect(result.current[1]).toBeDefined())
    await waitFor(() => expect(apiClient).toHaveBeenCalledWith('/activities/child-1/track-summary'))
    expect(result.current[0]).toBeUndefined()
  })
})
