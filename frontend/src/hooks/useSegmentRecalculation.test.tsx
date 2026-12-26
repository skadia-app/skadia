import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, renderHook, waitFor } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { useSegmentRecalculation } from './useSegmentRecalculation'

const { jobs, recompute, addToast } = vi.hoisted(() => ({ jobs: vi.fn(), recompute: vi.fn(), addToast: vi.fn() }))
vi.mock('@/api/jobs', async load => ({ ...(await load<typeof import('@/api/jobs')>()), fetchActiveJobs: jobs }))
vi.mock('@/api/segments', async load => ({
  ...(await load<typeof import('@/api/segments')>()),
  recomputeSegment: recompute,
}))
vi.mock('@/lib/toast', () => ({ useToast: () => ({ addToast }) }))

const run = { id: 'run', entity_id: 'a', user_id: 'me', job_type: 'segment_recalculation', status: 'completed' }

function setup() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const refresh = vi.spyOn(client, 'invalidateQueries')
  const { result } = renderHook(() => useSegmentRecalculation('me'), {
    wrapper: ({ children }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>,
  })
  const refreshed = () => refresh.mock.calls.some(([filters]) => filters?.queryKey?.[0] === 'segment-leaderboard')
  return { result, refreshed }
}

describe('useSegmentRecalculation', () => {
  beforeEach(() => {
    jobs.mockReset().mockResolvedValue({ jobs: [run] })
    recompute.mockReset().mockResolvedValue({ status: 'queued', run_id: 'run' })
    addToast.mockReset()
  })

  // The first job list is still loading when the run starts.
  async function startBeforeFirstList(job: Partial<typeof run>) {
    let load!: (list: object) => void
    jobs.mockReturnValueOnce(
      new Promise(resolve => {
        load = resolve
      }),
    )
    const hook = setup()
    act(() => hook.result.current.start('a'))
    await waitFor(() => expect(recompute).toHaveBeenCalled())
    await act(async () => load({ jobs: [{ ...run, ...job }] }))
    return hook
  }

  it('refreshes the results when the first job list already shows the run as finished', async () => {
    const { refreshed } = await startBeforeFirstList({ status: 'completed' })
    await waitFor(() => expect(refreshed()).toBe(true))
  })

  it('leaves the refresh to the job list while the run is still going', async () => {
    const { result, refreshed } = await startBeforeFirstList({ status: 'running' })
    await waitFor(() => expect(result.current.hasOwnRun('a')).toBe(true))
    expect(refreshed()).toBe(false)
  })

  it('does not mistake an earlier finished run for its own', async () => {
    const { result, refreshed } = await startBeforeFirstList({ id: 'earlier' })
    await waitFor(() => expect(result.current.isRecomputing('a')).toBe(false))
    expect(refreshed()).toBe(false)
  })

  it('reports a start that failed and leaves other starts alone', async () => {
    recompute.mockImplementation((id: string) =>
      id === 'a' ? Promise.reject(new Error('unavailable')) : new Promise(() => {}),
    )
    const { result } = setup()
    act(() => {
      result.current.start('b')
      result.current.start('a')
    })
    await waitFor(() => expect(addToast).toHaveBeenCalledTimes(1))
    expect(addToast).toHaveBeenCalledWith(expect.objectContaining({ type: 'error' }))
    expect(result.current.isRecomputing('a')).toBe(false)
    expect(result.current.isRecomputing('b')).toBe(true)
  })
})
