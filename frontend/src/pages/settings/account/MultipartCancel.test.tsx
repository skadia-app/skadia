import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { I18nProvider } from '@/i18n/I18nProvider'
import { i18n } from '@/i18n/i18n'
import DataImportSection from './DataImportSection'

const { toast } = vi.hoisted(() => ({ toast: vi.fn() }))
vi.mock('@/lib/toast', () => ({ useToast: () => ({ addToast: toast }) }))

function deferred() {
  let resolve!: (value: Response) => void
  const promise = new Promise<Response>(done => {
    resolve = done
  })
  return { promise, resolve }
}
const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })
const part = { name: 'synthetic-part.zip' }

describe('multipart cancellation ownership', () => {
  let parts: ReturnType<typeof deferred>[]
  let cancels: ReturnType<typeof deferred>[]
  let status: ReturnType<typeof deferred>
  let cancelCalls: number
  let creates: number
  let replacement: ReturnType<typeof deferred> | null
  let cancelledJobs: string[]
  let statusSignal: AbortSignal | undefined | null

  beforeEach(() => {
    vi.useFakeTimers()
    toast.mockClear()
    parts = [deferred(), deferred()]
    cancels = [deferred(), deferred()]
    status = deferred()
    cancelCalls = 0
    creates = 0
    replacement = null
    cancelledJobs = []
    statusSignal = undefined
    vi.stubGlobal(
      'fetch',
      vi.fn(async (url: string, init?: RequestInit) => {
        if (url === '/api/v1/auth/data-import/multipart') {
          if (creates > 0 && replacement) return replacement.promise
          return json({ job_id: `synthetic-job-${creates++}` })
        }
        if (url === '/api/v1/auth/data-import') {
          return replacement?.promise ?? json({ job_id: 'synthetic-job-1' })
        }
        if (url.endsWith('/cancel')) {
          cancelledJobs.push(url)
          return cancels[cancelCalls++].promise
        }
        if (url.endsWith('/parts/synthetic-part.zip')) return parts[url.includes('synthetic-job-0') ? 0 : 1].promise
        if (url.endsWith('/start')) return json({ status: 'running' })
        if (url === '/api/v1/auth/data-import/synthetic-job-0') return json({ status: 'completed' })
        if (url === '/api/v1/auth/data-import/synthetic-job-1') {
          statusSignal = init?.signal
          return status.promise
        }
        throw new Error(`Unexpected request: ${url}`)
      }),
    )
  })
  afterEach(() => {
    cleanup()
    vi.useRealTimers()
    vi.unstubAllGlobals()
  })
  const button = (key: string) => screen.getByRole('button', { name: i18n.t(key) })
  async function selectAndStart() {
    await act(async () => {
      fireEvent.click(button('account.dataImport.multipartExport'))
    })
    await act(async () => {
      const manifest = new File([], 'manifest.json', { type: 'application/json' })
      Object.defineProperty(manifest, 'text', {
        value: async () => JSON.stringify({ format_version: 1, multipart: true }),
      })
      fireEvent.change(screen.getByLabelText(i18n.t('account.dataImport.multipartFilesAria')), {
        target: { files: [manifest, new File(['synthetic'], part.name)] },
      })
    })
    await act(async () => {
      fireEvent.click(button('account.dataImport.upload'))
    })
  }
  async function begin() {
    const view = render(
      <I18nProvider>
        <QueryClientProvider client={new QueryClient()}>
          <DataImportSection resolveMultipartParts={() => [part]} />
        </QueryClientProvider>
      </I18nProvider>,
    )
    await selectAndStart()
    return view
  }
  async function cancel() {
    await act(async () => {
      fireEvent.click(button('account.actions.cancel'))
    })
  }
  async function pollSecond() {
    await act(async () => {
      parts[1].resolve(json({ status: 'received' }))
    })
    await act(async () => {
      await vi.advanceTimersByTimeAsync(2000)
    })
    expect(statusSignal).toBeTruthy()
    expect(statusSignal?.aborted).toBe(false)
  }

  async function retryAs(mode: 'single' | 'multipart', container: HTMLElement) {
    if (mode === 'single') {
      await act(async () => {
        fireEvent.click(button('account.dataImport.singleZip'))
      })
      fireEvent.change(container.querySelector<HTMLInputElement>('input[type="file"]')!, {
        target: { files: [new File(['synthetic'], 'synthetic-backup.zip')] },
      })
    }
    await act(async () => {
      fireEvent.click(button('account.dataImport.upload'))
    })
  }
  async function finishSecond(mode: 'single' | 'multipart') {
    if (mode === 'multipart') {
      await pollSecond()
    } else {
      await act(async () => {
        await vi.advanceTimersByTimeAsync(2000)
      })
      expect(statusSignal?.aborted).toBe(false)
    }
    await act(async () => {
      status.resolve(json({ status: 'completed' }))
    })
    expect(button('account.dataImport.newImport')).toBeInTheDocument()
  }

  it.each([
    ['upload_stalled', 400, 'uploadStalled'],
    ['upload_expired', 409, 'uploadUnavailable'],
  ])('says why an upload failed with %s', async (error, code, text) => {
    const failure = { type: 'error', message: i18n.t(`importsPage.diagnostics.${text}`) }
    const view = await begin()
    await act(async () => {
      parts[0].resolve(json({ error }, code))
    })
    expect(toast).toHaveBeenLastCalledWith(expect.objectContaining(failure))
    toast.mockClear()
    replacement = deferred()
    await retryAs('single', view.container)
    await act(async () => {
      replacement?.resolve(json({ error }, code))
    })
    expect(toast).toHaveBeenLastCalledWith(expect.objectContaining(failure))
  })

  it.each(['multipart', 'single'] as const)(
    'retains the original cancel handle when a %s replacement is rejected',
    async mode => {
      const view = await begin()
      await act(async () => {
        parts[0].resolve(json({ error: 'synthetic part failure' }, 400))
      })
      replacement = deferred()
      await retryAs(mode, view.container)
      expect(button('account.actions.cancel')).toBeEnabled()
      await act(async () => {
        replacement?.resolve(json({ error: 'synthetic upload still active' }, 429))
      })
      expect(button('account.actions.cancel')).toBeEnabled()
      await cancel()
      expect(cancelledJobs).toEqual(['/api/v1/auth/data-import/synthetic-job-0/cancel'])
      await act(async () => {
        cancels[0].resolve(json({ status: 'cancelled' }))
      })
      expect(screen.queryByRole('button', { name: i18n.t('account.actions.cancel') })).not.toBeInTheDocument()
      replacement = null
      await retryAs(mode, view.container)
      await finishSecond(mode)
    },
  )

  it.each(['multipart', 'single'] as const)(
    'does not release a pending %s replacement when the original cancellation succeeds',
    async mode => {
      const view = await begin()
      await act(async () => {
        parts[0].resolve(json({ error: 'synthetic part failure' }, 400))
      })
      await cancel()
      replacement = deferred()
      await retryAs(mode, view.container)
      await act(async () => {
        cancels[0].resolve(json({ status: 'cancelled' }))
      })
      expect(button('account.dataImport.uploading')).toBeDisabled()
      expect(screen.queryByRole('button', { name: i18n.t('account.actions.cancel') })).not.toBeInTheDocument()
      await act(async () => {
        replacement?.resolve(json({ job_id: 'synthetic-job-1' }))
      })
      await finishSecond(mode)
    },
  )

  it.each([200, 500])('targets the accepted replacement despite a stale cancel reply (%s)', async code => {
    await begin()
    await act(async () => {
      parts[0].resolve(json({ error: 'synthetic part failure' }, 400))
    })
    await cancel()
    await act(async () => {
      fireEvent.click(button('account.dataImport.upload'))
    })
    expect(button('account.actions.cancel')).toBeEnabled()
    await cancel()
    expect(cancelledJobs).toEqual([
      '/api/v1/auth/data-import/synthetic-job-0/cancel',
      '/api/v1/auth/data-import/synthetic-job-1/cancel',
    ])
    toast.mockClear()
    await act(async () => {
      cancels[0].resolve(json({ status: 'cancelled' }, code))
    })
    expect(button('account.actions.cancel')).toBeDisabled()
    expect(button('account.dataImport.uploading')).toBeDisabled()
    expect(toast).not.toHaveBeenCalled()
    await act(async () => {
      cancels[1].resolve(json({ status: 'cancelled' }))
      parts[1].resolve(json({ status: 'received' }))
    })
    expect(button('account.dataImport.upload')).toBeEnabled()
    expect(screen.queryByRole('button', { name: i18n.t('account.actions.cancel') })).not.toBeInTheDocument()
  })

  it('deduplicates cancel and cannot abort a subsequent import with an older reply', async () => {
    await begin()
    await cancel()
    await cancel()
    await act(async () => {
      cancels[0].resolve(json({ status: 'cancelled' }))
    })
    await act(async () => {
      fireEvent.click(button('account.dataImport.upload'))
    })
    await pollSecond()
    await act(async () => {
      cancels[1].resolve(json({ status: 'cancelled' }))
    })
    expect(statusSignal?.aborted).toBe(false)
    expect(screen.queryByRole('button', { name: i18n.t('account.dataImport.upload') })).not.toBeInTheDocument()
    expect(cancelCalls).toBe(1)
    await act(async () => {
      parts[0].resolve(json({ status: 'received' }))
      status.resolve(json({ status: 'completed' }))
    })
    expect(button('account.dataImport.newImport')).toBeInTheDocument()
  })

  it.each([200, 500])(
    'ignores a stale cancel response (%s) after the old upload finishes and another begins',
    async code => {
      await begin()
      await cancel()
      await act(async () => {
        parts[0].resolve(json({ status: 'received' }))
      })
      await act(async () => {
        await vi.advanceTimersByTimeAsync(2000)
      })
      fireEvent.click(button('account.dataImport.newImport'))
      await selectAndStart()
      await pollSecond()
      toast.mockClear()
      await act(async () => {
        cancels[0].resolve(json({ status: 'cancelled' }, code))
      })
      expect(statusSignal?.aborted).toBe(false)
      expect(toast).not.toHaveBeenCalled()
      expect(screen.queryByRole('button', { name: i18n.t('account.dataImport.upload') })).not.toBeInTheDocument()
      await act(async () => {
        status.resolve(json({ status: 'completed' }))
      })
    },
  )

  it('keeps a failed cancellation available for retry', async () => {
    await begin()
    await cancel()
    await act(async () => {
      cancels[0].resolve(json({ error: 'synthetic temporary failure' }, 500))
    })
    expect(button('account.actions.cancel')).toBeEnabled()
    expect(toast).toHaveBeenCalledWith({ type: 'error', title: i18n.t('common.error'), duration: 0 })
    await cancel()
    await act(async () => {
      cancels[1].resolve(json({ status: 'cancelled' }))
    })
    expect(button('account.dataImport.upload')).toBeEnabled()
    expect(screen.queryByRole('button', { name: i18n.t('account.actions.cancel') })).not.toBeInTheDocument()
    await act(async () => {
      parts[0].resolve(json({ status: 'received' }))
    })
  })

  it('does not release a newer pending cancellation when an old reply arrives', async () => {
    await begin()
    await cancel()
    await act(async () => {
      parts[0].resolve(json({ status: 'received' }))
    })
    await act(async () => {
      await vi.advanceTimersByTimeAsync(2000)
    })
    fireEvent.click(button('account.dataImport.newImport'))
    await selectAndStart()
    await cancel()
    expect(button('account.actions.cancel')).toBeDisabled()
    await act(async () => {
      cancels[0].resolve(json({ status: 'cancelled' }))
    })
    expect(button('account.actions.cancel')).toBeDisabled()
    await act(async () => {
      cancels[1].resolve(json({ status: 'cancelled' }))
    })
    expect(button('account.dataImport.upload')).toBeEnabled()
    await act(async () => {
      parts[1].resolve(json({ status: 'received' }))
    })
  })

  it('ignores cancellation failure after unmount', async () => {
    const view = await begin()
    await cancel()
    view.unmount()
    await act(async () => {
      cancels[0].resolve(json({ error: 'synthetic temporary failure' }, 500))
      parts[0].resolve(json({ status: 'received' }))
    })
    expect(toast).not.toHaveBeenCalled()
  })
})
