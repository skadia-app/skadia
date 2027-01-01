import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, renderHook, waitFor } from '@testing-library/react'
import { beforeEach, expect, it, vi } from 'vitest'
import type { SegmentLeaderboardQuery } from '@/api/segments'
import { FASTEST_FIRST, type SegmentSort } from '@/lib/segmentSort'
import { MAX_ROWS, useSegmentLeaderboard } from './useSegmentLeaderboard'

const { leaderboard } = vi.hoisted(() => ({ leaderboard: vi.fn() }))
vi.mock('@/api/segments', async original => ({
  ...(await original<object>()),
  fetchSegmentLeaderboard: leaderboard,
}))

const everybody = Array.from({ length: 1200 }, (_, i) => ({
  user_id: `user-${i + 1}`,
  rank_overall: i + 1,
  participant_count: 1200,
  best_time_s: 60,
}))
const query: SegmentLeaderboardQuery = { sport_type: 'cycling', is_reverse: false }

function start(initial: { query: SegmentLeaderboardQuery; sort: SegmentSort } = { query, sort: FASTEST_FIRST }) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return renderHook(props => useSegmentLeaderboard({ segmentId: 'seg', enabled: true, ...props }), {
    initialProps: initial,
    wrapper: ({ children }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>,
  })
}

beforeEach(() => {
  leaderboard.mockReset().mockImplementation(async (_id: string, { order, limit = 100 }: SegmentLeaderboardQuery) => {
    const sorted = order === 'desc' ? [...everybody].reverse() : everybody
    return sorted.slice(0, limit)
  })
})

it('ends at a thousand rows, and the reversed order reaches the rest', async () => {
  const { result, rerender } = start()
  await waitFor(() => expect(result.current.rows).toHaveLength(100))
  expect(leaderboard).toHaveBeenLastCalledWith('seg', query, expect.any(AbortSignal))
  for (let length = 200; length <= MAX_ROWS; length += 100) {
    expect(result.current.remaining).toBe(100)
    act(() => result.current.showMore())
    expect(result.current.rows).toHaveLength(length - 100)
    expect(result.current.isOutdated).toBe(false)
    await waitFor(() => expect(result.current.rows).toHaveLength(length))
  }
  expect(result.current).toMatchObject({ remaining: 0, listed: MAX_ROWS, people: 1200 })

  rerender({ query, sort: { by: 'time', order: 'desc' } })
  expect(result.current).toMatchObject({ isOutdated: true, people: 1200 })
  await waitFor(() => expect(result.current.rows?.[0].rank_overall).toBe(1200))
  expect(result.current.rows).toHaveLength(MAX_ROWS)
})

it('starts another selection with the first rows and drops those before if it fails', async () => {
  const { result, rerender } = start()
  await waitFor(() => expect(result.current.rows).toHaveLength(100))
  act(() => result.current.showMore())
  await waitFor(() => expect(result.current.rows).toHaveLength(200))

  leaderboard.mockRejectedValueOnce(new Error('offline'))
  const running = { query: { ...query, sport_type: 'running' }, sort: FASTEST_FIRST }
  rerender(running)
  expect(result.current).toMatchObject({ isOutdated: true, people: undefined })
  await waitFor(() => expect(result.current.isError).toBe(true))
  expect(result.current.rows).toBeUndefined()
  act(() => result.current.retry())
  await waitFor(() => expect(result.current.rows).toHaveLength(100))
  expect(leaderboard).toHaveBeenLastCalledWith('seg', running.query, expect.any(AbortSignal))
})
