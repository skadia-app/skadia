import { act, cleanup, renderHook } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '@/api/client'
import { useImportJobReconnect } from './useImportJobLifecycle'

const storageKey = 'test-import-reconnect'
const saved = JSON.stringify({ jobId: 'old-job', selection: { importPlanned: true } })
const fetchJob = vi.fn<(id: string, signal: AbortSignal) => Promise<{ status: string }>>()
const onReconnect = vi.fn()
const onStoredSelection = vi.fn()

function mount(requestedJobId?: string) {
  const acknowledged = { current: false }
  return {
    acknowledged,
    ...renderHook(
      (requested?: string) =>
        useImportJobReconnect({
          storageKey,
          requestedJobId: requested,
          hasAcknowledgedJobRef: acknowledged,
          fetchJob,
          onReconnect,
          onStoredSelection,
        }),
      { initialProps: requestedJobId },
    ),
  }
}

async function advance(ms: number) {
  await act(async () => vi.advanceTimersByTimeAsync(ms))
}

describe('import reconnect', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    fetchJob.mockReset()
    onReconnect.mockReset()
    onStoredSelection.mockReset()
    localStorage.setItem(storageKey, saved)
  })
  afterEach(() => {
    cleanup()
    vi.restoreAllMocks()
    vi.useRealTimers()
    localStorage.removeItem(storageKey)
  })

  it.each([new Error('offline'), new ApiError(500, 'database error')])(
    'retries a transient read failure: %s',
    async error => {
      fetchJob.mockRejectedValueOnce(error).mockResolvedValue({ status: 'running' })
      mount()
      await advance(2000)
      expect(onReconnect).toHaveBeenCalledWith('old-job')
      expect(localStorage.getItem(storageKey)).toBe(saved)
    },
  )

  it.each([saved, null, 'not json'])('shows a requested job in place of the saved one: %s', async stored => {
    if (stored) localStorage.setItem(storageKey, stored)
    else localStorage.removeItem(storageKey)
    fetchJob.mockResolvedValue({ status: 'running' })
    mount('other-job')
    await advance(0)
    expect(fetchJob).toHaveBeenCalledExactlyOnceWith('other-job', expect.any(AbortSignal))
    expect(onReconnect).toHaveBeenCalledExactlyOnceWith('other-job')
    expect(onStoredSelection).not.toHaveBeenCalled()
  })

  it('shows a job requested after an import that was started here', async () => {
    fetchJob.mockResolvedValue({ status: 'running' })
    const panel = mount()
    panel.acknowledged.current = true
    await advance(0)
    expect(onReconnect).not.toHaveBeenCalled()
    panel.rerender('other-job')
    await advance(0)
    expect(onReconnect).toHaveBeenCalledExactlyOnceWith('other-job')
  })

  it('keeps an import that is started while a requested job loads', async () => {
    fetchJob.mockResolvedValue({ status: 'running' })
    const panel = mount('other-job')
    panel.acknowledged.current = true
    await advance(0)
    expect(onReconnect).not.toHaveBeenCalled()
  })

  it('abandons a hung initial read and ignores its late terminal response', async () => {
    let resolve!: (job: { status: string }) => void
    const pending = new Promise<{ status: string }>(done => {
      resolve = done
    })
    fetchJob.mockReturnValueOnce(pending).mockResolvedValue({ status: 'running' })
    mount()
    const signal = fetchJob.mock.calls[0][1]
    await advance(15_000)
    expect(signal.aborted).toBe(true)
    await advance(2000)
    expect(onReconnect).toHaveBeenCalledExactlyOnceWith('old-job')
    await act(async () => resolve({ status: 'completed' }))
    expect(onReconnect).toHaveBeenCalledTimes(1)
    expect(localStorage.getItem(storageKey)).toBe(saved)
  })

  it.each([401, 403, 404])(
    'stops retrying a definitive HTTP %i response without deleting shared storage',
    async status => {
      fetchJob.mockRejectedValue(new ApiError(status, 'unavailable'))
      mount()
      await advance(60_000)
      expect(fetchJob).toHaveBeenCalledTimes(1)
      expect(onReconnect).not.toHaveBeenCalled()
      expect(localStorage.getItem(storageKey)).toBe(saved)
    },
  )

  it('cancels retries when a new job is acknowledged', async () => {
    fetchJob.mockRejectedValue(new Error('offline'))
    const panel = mount()
    await advance(0)
    panel.acknowledged.current = true
    await advance(20_000)
    expect(fetchJob).toHaveBeenCalledTimes(1)
  })

  it('cancels retries on unmount', async () => {
    fetchJob.mockRejectedValue(new Error('offline'))
    const panel = mount()
    await advance(0)
    panel.unmount()
    await advance(20_000)
    expect(fetchJob).toHaveBeenCalledTimes(1)
  })

  it('does not restore selection from a terminal last-known job', async () => {
    fetchJob.mockResolvedValue({ status: 'completed' })
    mount()
    await advance(0)
    expect(onStoredSelection).not.toHaveBeenCalled()
    expect(onReconnect).not.toHaveBeenCalled()
  })

  it('allows the panel to mount if reconnect storage is blocked', () => {
    vi.spyOn(Storage.prototype, 'getItem').mockImplementation(() => {
      throw new DOMException('Blocked', 'SecurityError')
    })
    expect(() => mount()).not.toThrow()
    expect(fetchJob).not.toHaveBeenCalled()
  })
})
