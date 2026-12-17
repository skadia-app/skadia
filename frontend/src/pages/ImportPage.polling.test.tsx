import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, cleanup, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { ImportSourcePanel, type ImportSource } from './ImportPage'

type Status = 'running' | 'completed' | 'failed'

function importJob(status: Status) {
  return {
    id: 'test-job',
    status,
    total_modules: 2,
    completed_modules: status === 'completed' ? 2 : 1,
    current_module: 'activities',
    phase: 'import',
    progress_current: status === 'completed' ? 2 : 1,
    progress_total: 2,
  }
}

function deferredJob() {
  let resolve!: (job: ReturnType<typeof importJob>) => void
  const promise = new Promise<ReturnType<typeof importJob>>(onResolve => {
    resolve = onResolve
  })
  return { promise, resolve }
}

const { readJob } = vi.hoisted(() => ({
  readJob: vi.fn<(path: string, signal?: AbortSignal) => Promise<ReturnType<typeof importJob>>>(),
}))

vi.mock('@/api/client', () => ({
  apiClient: (path: string, options?: { signal?: AbortSignal }) => {
    if (path === '/import/komoot/credentials') return Promise.resolve({ has_credentials: false, email: '' })
    return readJob(path, options?.signal)
  },
  apiUploadWithProgress: vi.fn(),
}))

vi.mock('@/api/routes', () => ({
  getCapabilities: async () => ({ import_path_enabled: false }),
}))

vi.mock('@/api/importWizard', () => ({
  getFusionQueue: async () => ({ items: [] }),
}))

function mountImportSource(source: ImportSource) {
  localStorage.setItem(`skadia-import-job-${source}`, JSON.stringify({ jobId: 'test-job' }))
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <ImportSourcePanel source={source} />
    </QueryClientProvider>,
  )
}

async function advance(ms: number) {
  await act(async () => vi.advanceTimersByTimeAsync(ms))
}

describe.each(['garmin', 'strava', 'komoot'] as const)('%s job polling', source => {
  const originalScroll = Element.prototype.scrollIntoView
  const originalAbortAny = Object.getOwnPropertyDescriptor(AbortSignal, 'any')

  beforeEach(() => {
    vi.useFakeTimers()
    readJob.mockReset()
    Element.prototype.scrollIntoView = vi.fn()
  })

  afterEach(() => {
    cleanup()
    vi.useRealTimers()
    Element.prototype.scrollIntoView = originalScroll
    if (originalAbortAny) Object.defineProperty(AbortSignal, 'any', originalAbortAny)
    localStorage.removeItem(`skadia-import-job-${source}`)
  })

  it('does not overlap slow polls and stops on completion', async () => {
    const slowPoll = deferredJob()
    readJob.mockResolvedValueOnce(importJob('running')).mockReturnValue(slowPoll.promise)
    mountImportSource(source)
    await advance(0)

    await advance(6000)
    expect(readJob).toHaveBeenCalledTimes(2)
    expect(readJob.mock.calls[1][0]).toBe(`/import/${source}/jobs/test-job`)

    await act(async () => slowPoll.resolve(importJob('completed')))
    expect(screen.getByText('Abgeschlossen')).toBeInTheDocument()
    expect(localStorage.getItem(`skadia-import-job-${source}`)).toBeNull()

    await advance(6000)
    expect(readJob).toHaveBeenCalledTimes(2)
  })

  it('does not begin polling after a pending reconnect unmounts', async () => {
    const reconnect = deferredJob()
    readJob.mockReturnValue(reconnect.promise)
    const panel = mountImportSource(source)
    expect(readJob).toHaveBeenCalledTimes(1)
    const signal = readJob.mock.calls[0][1]
    panel.unmount()
    expect(signal?.aborted).toBe(true)

    await act(async () => reconnect.resolve(importJob('running')))
    await advance(6000)
    expect(readJob).toHaveBeenCalledTimes(1)
    expect(localStorage.getItem(`skadia-import-job-${source}`)).not.toBeNull()
  })

  it('aborts a hung poll and ignores its eventual result without AbortSignal.any', async () => {
    if (originalAbortAny) Object.defineProperty(AbortSignal, 'any', { ...originalAbortAny, value: undefined })
    const hung = deferredJob()
    readJob
      .mockResolvedValueOnce(importJob('running'))
      .mockReturnValueOnce(hung.promise)
      .mockResolvedValue(importJob('completed'))
    mountImportSource(source)
    await advance(2000)
    expect(readJob).toHaveBeenCalledTimes(2)
    const hungSignal = readJob.mock.calls[1][1]
    expect(hungSignal?.aborted).toBe(false)

    await advance(15_000)
    expect(hungSignal?.aborted).toBe(true)
    await advance(2000)
    expect(readJob).toHaveBeenCalledTimes(3)
    expect(screen.getByText('Abgeschlossen')).toBeInTheDocument()

    await act(async () => hung.resolve(importJob('running')))
    expect(screen.getByText('Abgeschlossen')).toBeInTheDocument()
    await advance(6000)
    expect(readJob).toHaveBeenCalledTimes(3)
  })

  it('retries a transient poll failure and stops on a failed job', async () => {
    readJob
      .mockResolvedValueOnce(importJob('running'))
      .mockRejectedValueOnce(new Error('offline'))
      .mockResolvedValue(importJob('failed'))
    mountImportSource(source)

    await advance(2000)
    expect(readJob).toHaveBeenCalledTimes(2)

    await advance(2000)
    expect(readJob).toHaveBeenCalledTimes(3)
    expect(localStorage.getItem(`skadia-import-job-${source}`)).toBeNull()

    await advance(6000)
    expect(readJob).toHaveBeenCalledTimes(3)
  })
})
