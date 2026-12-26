import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { I18nProvider } from '@/i18n/I18nProvider'
import { i18n } from '@/i18n/i18n'
import DataExportControls from './DataExportControls'
import DataImportSection from './DataImportSection'

const { toast, download } = vi.hoisted(() => ({ toast: vi.fn(), download: vi.fn() }))
vi.mock('@/lib/toast', () => ({ useToast: () => ({ addToast: toast }) }))
vi.mock('@/api/client', async () => ({
  ...(await vi.importActual<typeof import('@/api/client')>('@/api/client')),
  triggerNativeDownload: download,
}))

function deferredResponse() {
  let resolve!: (value: Response) => void
  const promise = new Promise<Response>(done => {
    resolve = done
  })
  return { promise, resolve }
}

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })
const completed = {
  job_id: 'synthetic-job',
  status: 'completed',
  download_session_url: '/api/v1/auth/data-export/synthetic-job/download-session',
}

describe.each(['export', 'import'] as const)('backup %s polling lifecycle', kind => {
  let queryClient: QueryClient
  let status: ReturnType<typeof deferredResponse>
  let start: ReturnType<typeof deferredResponse>
  let session: ReturnType<typeof deferredResponse>
  let delayStart: boolean
  let delaySession: boolean
  let delayInitialLatest: boolean
  let initialLatest: ReturnType<typeof deferredResponse>
  let latestRequests: number
  let latestResponse: Record<string, unknown> | null
  let statusSignal: AbortSignal | undefined | null
  let statusRequests: number
  let sessionRequests: number
  const endpoint = `/api/v1/auth/data-${kind}`

  beforeEach(() => {
    vi.useFakeTimers()
    vi.clearAllMocks()
    queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    status = deferredResponse()
    start = deferredResponse()
    session = deferredResponse()
    delayStart = false
    delaySession = false
    delayInitialLatest = false
    initialLatest = deferredResponse()
    latestRequests = 0
    latestResponse = null
    statusSignal = undefined
    statusRequests = 0
    sessionRequests = 0
    vi.stubGlobal(
      'fetch',
      vi.fn(async (url: string, init?: RequestInit) => {
        if (url === '/api/v1/auth/data-export/latest') {
          latestRequests++
          if (delayInitialLatest && latestRequests === 1) return initialLatest.promise
          return latestResponse ? json(latestResponse) : json({}, 404)
        }
        if (url === endpoint && init?.method === 'POST') {
          return delayStart ? start.promise : json({ job_id: 'synthetic-job', status: 'running' })
        }
        if (url === `${endpoint}/synthetic-job`) {
          statusRequests++
          statusSignal = init?.signal
          // Deliberately allow an already-completing response to arrive after abort.
          return status.promise
        }
        if (url === `${endpoint}/synthetic-job/download-session`) {
          sessionRequests++
          return delaySession ? session.promise : json({ url: '/api/v1/downloads/synthetic-export' })
        }
        throw new Error(`Unexpected request: ${url}`)
      }),
    )
  })

  afterEach(() => {
    cleanup()
    queryClient.clear()
    vi.useRealTimers()
    vi.unstubAllGlobals()
  })

  function mountControls() {
    return render(
      <I18nProvider>
        <QueryClientProvider client={queryClient}>
          {kind === 'export' ? <DataExportControls /> : <DataImportSection resolveMultipartParts={() => []} />}
        </QueryClientProvider>
      </I18nProvider>,
    )
  }

  async function begin() {
    const view = mountControls()
    if (kind === 'import') {
      fireEvent.change(view.container.querySelector('input[type="file"]')!, {
        target: { files: [new File(['synthetic'], 'synthetic-backup.zip', { type: 'application/zip' })] },
      })
    }
    await act(async () => {
      fireEvent.click(
        screen.getByRole('button', {
          name: i18n.t(`account.data${kind === 'export' ? 'Export.export' : 'Import.upload'}`),
        }),
      )
    })
    return view
  }

  async function poll() {
    await act(async () => {
      await vi.advanceTimersByTimeAsync(kind === 'export' ? 5000 : 2000)
    })
    expect(statusRequests).toBe(1)
  }

  it('aborts the actual in-flight status request on unmount', async () => {
    const view = await begin()
    await poll()
    view.unmount()
    expect(statusSignal?.aborted).toBe(true)
    await act(async () => {
      status.resolve(json(completed))
    })
  })

  it.each(['completed', 'failed'])('ignores a late %s status after unmount', async terminal => {
    const view = await begin()
    await poll()
    toast.mockClear()
    view.unmount()
    await act(async () => {
      status.resolve(json({ ...completed, status: terminal }))
    })
    expect(toast).not.toHaveBeenCalled()
    expect(download).not.toHaveBeenCalled()
    expect(sessionRequests).toBe(0)
  })

  it('does not resume polling or announce a start that arrives after unmount', async () => {
    delayStart = true
    const view = await begin()
    view.unmount()
    await act(async () => {
      start.resolve(json({ job_id: 'synthetic-job', status: 'running' }))
    })
    await act(async () => {
      await vi.advanceTimersByTimeAsync(5000)
    })
    expect(toast).not.toHaveBeenCalled()
    expect(statusRequests).toBe(0)
  })

  if (kind === 'import') {
    it('refreshes colors when an import fails after restoring the profile', async () => {
      const palette = ['sport-colors', 'one', 0]
      queryClient.setQueryData(palette, {})
      queryClient.setQueryData(['sport-type-stats'], [])
      await begin()
      await poll()
      await act(async () => {
        status.resolve(json({ ...completed, status: 'failed' }))
      })
      expect(queryClient.getQueryState(palette)?.isInvalidated).toBe(true)
      expect(queryClient.getQueryState(['sport-type-stats'])?.isInvalidated).toBe(true)
    })
  }

  it('keeps the normal completed-job result', async () => {
    const palette = ['sport-colors', 'one', 0]
    queryClient.setQueryData(palette, {})
    queryClient.setQueryData(['sport-type-stats'], [])
    await begin()
    await poll()
    toast.mockClear()
    await act(async () => {
      status.resolve(json(completed))
    })
    expect(toast).toHaveBeenCalledWith(expect.objectContaining({ type: 'success' }))
    expect(queryClient.getQueryState(palette)?.isInvalidated).toBe(kind === 'import')
    expect(queryClient.getQueryState(['sport-type-stats'])?.isInvalidated).toBe(kind === 'import')
    if (kind === 'export') expect(download).toHaveBeenCalledOnce()
    else expect(screen.getByRole('button', { name: i18n.t('account.dataImport.newImport') })).toBeTruthy()
  })

  if (kind === 'export') {
    it.each(['completed', 'failed'] as const)('refreshes a cold cache for a %s result', async terminal => {
      delayInitialLatest = true
      delaySession = true
      const view = await begin()
      expect(queryClient.getQueryData(['data-export-latest'])).toBeUndefined()
      expect(latestRequests).toBe(1)
      await poll()
      latestResponse = { ...completed, status: terminal, partial: terminal === 'failed' }
      await act(async () => {
        status.resolve(json(latestResponse))
      })
      expect(sessionRequests).toBe(1)
      await act(async () => {
        initialLatest.resolve(json({}, 404))
        await vi.advanceTimersByTimeAsync(0)
      })
      await act(async () => {
        session.resolve(json({ url: '/api/v1/downloads/synthetic-export' }))
        await vi.advanceTimersByTimeAsync(0)
      })
      view.unmount()
      mountControls()
      await act(async () => {
        await vi.advanceTimersByTimeAsync(0)
      })
      expect(screen.getByRole('button', { name: i18n.t('account.dataExport.download') })).toBeEnabled()
      expect(queryClient.getQueryData(['data-export-latest'])).toEqual(latestResponse)
      expect(latestRequests).toBe(2)
      expect(statusRequests).toBe(1)
      expect(sessionRequests).toBe(1)
      expect(download).toHaveBeenCalledOnce()
    })

    it.each(['before', 'after'] as const)('finds exports when their start arrives %s remount', async arrival => {
      delayStart = true
      const view = await begin()
      expect(queryClient.getQueryData(['data-export-latest'])).toBeNull()
      view.unmount()
      latestResponse = completed

      if (arrival === 'after') {
        mountControls()
        expect(screen.queryByRole('button', { name: i18n.t('account.dataExport.download') })).toBeNull()
      }
      await act(async () => {
        start.resolve(json({ job_id: 'synthetic-job', status: 'running' }))
      })
      if (arrival === 'before') mountControls()
      await act(async () => {
        await vi.advanceTimersByTimeAsync(5000)
      })

      expect(screen.getByRole('button', { name: i18n.t('account.dataExport.download') })).toBeEnabled()
      expect(queryClient.getQueryData(['data-export-latest'])).toEqual(completed)
      expect(toast).not.toHaveBeenCalled()
      expect(download).not.toHaveBeenCalled()
      expect(statusRequests).toBe(0)
      expect(sessionRequests).toBe(0)
    })

    it.each(['completed', 'failed'] as const)('finds a late downloadable %s status after remount', async terminal => {
      const view = await begin()
      await poll()
      expect(queryClient.getQueryData(['data-export-latest'])).toBeNull()
      toast.mockClear()
      view.unmount()
      mountControls()
      expect(screen.queryByRole('button', { name: i18n.t('account.dataExport.download') })).toBeNull()
      latestResponse = { ...completed, status: terminal, partial: terminal === 'failed' }
      await act(async () => {
        status.resolve(json(latestResponse))
        await vi.advanceTimersByTimeAsync(5000)
      })
      expect(screen.getByRole('button', { name: i18n.t('account.dataExport.download') })).toBeEnabled()
      expect(queryClient.getQueryData(['data-export-latest'])).toEqual(latestResponse)
      expect(statusRequests).toBe(1)
      expect(sessionRequests).toBe(0)
      expect(download).not.toHaveBeenCalled()
      expect(toast).not.toHaveBeenCalled()
    })

    it.each(['completed', 'failed'] as const)('finds a downloadable %s result with a late session', async terminal => {
      delaySession = true
      const view = await begin()
      await poll()
      expect(queryClient.getQueryData(['data-export-latest'])).toBeNull()
      latestResponse = { ...completed, status: terminal, partial: terminal === 'failed' }
      await act(async () => {
        status.resolve(json(latestResponse))
      })
      expect(sessionRequests).toBe(1)
      toast.mockClear()
      view.unmount()
      mountControls()
      await act(async () => {
        session.resolve(json({ url: '/api/v1/downloads/synthetic-export' }))
        await vi.advanceTimersByTimeAsync(5000)
      })
      expect(screen.getByRole('button', { name: i18n.t('account.dataExport.download') })).toBeEnabled()
      expect(queryClient.getQueryData(['data-export-latest'])).toEqual(latestResponse)
      expect(statusRequests).toBe(1)
      expect(sessionRequests).toBe(1)
      expect(download).not.toHaveBeenCalled()
      expect(toast).not.toHaveBeenCalled()
    })
  }
})
