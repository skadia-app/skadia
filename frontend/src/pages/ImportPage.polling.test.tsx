import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { ImportSourcePanel, type ImportSource, type KomootImportSelection } from './ImportPage'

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

function deferred<T>() {
  let resolve!: (value: T) => void
  let reject!: (error: Error) => void
  const promise = new Promise<T>((onResolve, onReject) => {
    resolve = onResolve
    reject = onReject
  })
  return { promise, resolve, reject }
}

type ImportJob = ReturnType<typeof importJob>
type StartResult = { status?: string; job_id?: string }

const { readJob, startJob } = vi.hoisted(() => ({
  readJob: vi.fn<(path: string, signal?: AbortSignal) => Promise<ImportJob>>(),
  startJob: vi.fn<(path: string) => Promise<StartResult>>(),
}))

vi.mock('@/api/client', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/client')>()),
  apiClient: (path: string, options?: { signal?: AbortSignal }) => {
    if (path === '/import/komoot/credentials') return Promise.resolve({ has_credentials: true, email: '' })
    if (path === '/import/komoot/scan') {
      return Promise.resolve({
        has_credentials: true,
        tour_count: 1,
        recorded_count: 1,
        planned_count: 0,
        new_count: 1,
      })
    }
    if (path.endsWith('/start')) return startJob(path)
    return readJob(path, options?.signal)
  },
  apiUploadWithProgress: async () => ({
    source_path: 'test-export',
    scan_result: { activities: { found: 1, existing: 0, new: 1 } },
  }),
}))

vi.mock('@/api/routes', () => ({
  getCapabilities: async () => ({ import_path_enabled: false }),
}))

vi.mock('@/api/importWizard', () => ({
  getFusionQueue: async () => ({ items: [] }),
}))

function mountImportSource(
  source: ImportSource,
  saved: { jobId: string; selection?: KomootImportSelection } = {
    jobId: 'test-job',
  },
) {
  localStorage.setItem(`skadia-import-job-${source}`, JSON.stringify(saved))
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

async function startFromWizard(source: ImportSource, container: HTMLElement) {
  await advance(0)
  if (source === 'komoot') {
    fireEvent.click(screen.getByRole('button', { name: 'Gespeicherte Zugangsdaten nutzen' }))
  } else {
    const input = container.querySelector<HTMLInputElement>('input[type=file]')
    if (!input) throw new Error('Missing export ZIP picker')
    fireEvent.change(input, { target: { files: [new File(['test'], 'test-export.zip')] } })
  }
  await advance(0)
  fireEvent.click(screen.getByRole('button', { name: /Import starten/ }))
  await advance(0)
}

describe.each(['garmin', 'strava', 'komoot'] as const)('%s job polling', source => {
  const originalScroll = Element.prototype.scrollIntoView
  const originalAbortAny = Object.getOwnPropertyDescriptor(AbortSignal, 'any')

  beforeEach(() => {
    vi.useFakeTimers()
    readJob.mockReset()
    startJob.mockReset()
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
    const slowPoll = deferred<ImportJob>()
    readJob.mockResolvedValueOnce(importJob('running')).mockReturnValue(slowPoll.promise)
    mountImportSource(source)
    await advance(0)

    await advance(6000)
    expect(readJob).toHaveBeenCalledTimes(2)
    expect(readJob.mock.calls[1][0]).toBe(`/import/${source}/jobs/test-job`)

    await act(async () => slowPoll.resolve(importJob('completed')))
    expect(screen.getByText('Abgeschlossen')).toBeInTheDocument()
    expect(localStorage.getItem(`skadia-import-job-${source}`)).toBe(JSON.stringify({ jobId: 'test-job' }))

    await advance(6000)
    expect(readJob).toHaveBeenCalledTimes(2)
  })

  it('retains the last-known job after completion instead of deleting a shared pointer', async () => {
    readJob.mockResolvedValueOnce(importJob('running')).mockResolvedValue(importJob('completed'))
    const saved = JSON.stringify({ jobId: 'test-job' })
    mountImportSource(source)
    await advance(2000)

    expect(screen.getByText('Abgeschlossen')).toBeInTheDocument()
    expect(localStorage.getItem(`skadia-import-job-${source}`)).toBe(saved)
  })

  it('does not delete a replacement written between reading and retiring an old job', async () => {
    readJob.mockResolvedValue(importJob('completed'))
    const storageKey = `skadia-import-job-${source}`
    const originalGetItem = Storage.prototype.getItem
    const savedReplacement = JSON.stringify({ jobId: 'replacement-job' })
    let reads = 0
    const getItem = vi.spyOn(Storage.prototype, 'getItem').mockImplementation(function (this: Storage, key) {
      const value = originalGetItem.call(this, key)
      if (key === storageKey && ++reads === 2) this.setItem(storageKey, savedReplacement)
      return value
    })
    try {
      mountImportSource(source)
      await advance(0)
      expect(localStorage.getItem(storageKey)).toBe(savedReplacement)
    } finally {
      getItem.mockRestore()
    }
  })

  it('does not begin polling after a pending reconnect unmounts', async () => {
    const reconnect = deferred<ImportJob>()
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

  it('does not erase a newer saved job when an old reconnect fails', async () => {
    const reconnect = deferred<ImportJob>()
    readJob.mockReturnValue(reconnect.promise)
    mountImportSource(source)

    const savedReplacement = JSON.stringify({ jobId: 'replacement-job' })
    localStorage.setItem(`skadia-import-job-${source}`, savedReplacement)
    await act(async () => reconnect.reject(new Error('offline')))
    expect(readJob).toHaveBeenCalledTimes(1)
    expect(localStorage.getItem(`skadia-import-job-${source}`)).toBe(savedReplacement)
  })

  it('ignores a successful reconnect when its saved job was replaced', async () => {
    const reconnect = deferred<ImportJob>()
    readJob.mockReturnValue(reconnect.promise)
    mountImportSource(source)

    const savedReplacement = JSON.stringify({ jobId: 'replacement-job' })
    localStorage.setItem(`skadia-import-job-${source}`, savedReplacement)
    await act(async () => reconnect.resolve(importJob('running')))
    await advance(6000)
    expect(readJob).toHaveBeenCalledTimes(1)
    expect(localStorage.getItem(`skadia-import-job-${source}`)).toBe(savedReplacement)
  })

  it('polls the acknowledged manual start instead of an older pending reconnect', async () => {
    const reconnect = deferred<ImportJob>()
    readJob.mockReturnValueOnce(reconnect.promise).mockResolvedValue({ ...importJob('running'), id: 'new-job' })
    startJob.mockResolvedValue({ job_id: 'new-job' })
    const panel = mountImportSource(source)

    await startFromWizard(source, panel.container)
    expect(startJob).toHaveBeenCalledWith(`/import/${source}/start`)
    expect(JSON.parse(localStorage.getItem(`skadia-import-job-${source}`) ?? '{}')).toMatchObject({
      jobId: 'new-job',
    })

    await act(async () => reconnect.resolve(importJob('running')))
    await advance(2000)
    expect(readJob).toHaveBeenCalledTimes(2)
    expect(readJob.mock.calls[1][0]).toBe(`/import/${source}/jobs/new-job`)
  })

  it('still follows an accepted manual start if reconnect storage is unavailable', async () => {
    const reconnect = deferred<ImportJob>()
    readJob.mockReturnValueOnce(reconnect.promise).mockResolvedValue({ ...importJob('running'), id: 'new-job' })
    startJob.mockResolvedValue({ job_id: 'new-job' })
    const panel = mountImportSource(source)
    const storageKey = `skadia-import-job-${source}`
    const originalSetItem = Storage.prototype.setItem
    const setItem = vi.spyOn(Storage.prototype, 'setItem').mockImplementation(function (this: Storage, key, value) {
      if (key === storageKey) throw new DOMException('Storage full', 'QuotaExceededError')
      originalSetItem.call(this, key, value)
    })

    try {
      await startFromWizard(source, panel.container)
      expect(setItem).toHaveBeenCalledWith(storageKey, expect.stringContaining('new-job'))
      expect(localStorage.getItem(storageKey)).toBe(JSON.stringify({ jobId: 'test-job' }))

      await act(async () => reconnect.resolve(importJob('running')))
      await advance(2000)
      expect(readJob).toHaveBeenCalledTimes(2)
      expect(readJob.mock.calls[1][0]).toBe(`/import/${source}/jobs/new-job`)
    } finally {
      setItem.mockRestore()
    }
  })

  if (source === 'komoot') {
    it.each(['completed', 'failed'] as const)(
      'keeps current options when a delayed reconnect reports %s',
      async status => {
        const reconnect = deferred<ImportJob>()
        const saved = {
          jobId: 'test-job',
          selection: { importRecorded: false, importPlanned: true, importPhotos: false },
        }
        const readStatus = vi.fn(() => status)
        const terminalJob = {
          ...importJob(status),
          get status() {
            return readStatus()
          },
        }
        readJob.mockReturnValueOnce(reconnect.promise)
        mountImportSource(source, saved)

        await advance(0)
        fireEvent.click(screen.getByRole('button', { name: 'Gespeicherte Zugangsdaten nutzen' }))
        await advance(0)
        const recorded = screen.getByRole('checkbox', { name: /Aufgezeichnete Aktivitäten/ })
        const planned = screen.getByRole('checkbox', { name: /Geplante Routen/ })
        const photos = screen.getByRole('checkbox', { name: 'Fotos importieren' })
        fireEvent.click(planned)
        expect(recorded).toBeChecked()
        expect(planned).not.toBeChecked()
        expect(photos).toBeChecked()
        expect(readStatus).not.toHaveBeenCalled()

        await act(async () => reconnect.resolve(terminalJob))
        expect(readStatus).toHaveBeenCalledOnce()
        expect(localStorage.getItem('skadia-import-job-komoot')).toBe(JSON.stringify(saved))
        expect(screen.getByRole('button', { name: /Import starten/ })).toBeEnabled()
        expect(recorded).toBeChecked()
        expect(planned).not.toBeChecked()
        expect(photos).toBeChecked()

        await advance(6000)
        expect(readJob).toHaveBeenCalledTimes(1)
      },
    )

    it('keeps the new job options if an older job reconnects while starting', async () => {
      const reconnect = deferred<ImportJob>()
      const start = deferred<StartResult>()
      readJob.mockReturnValueOnce(reconnect.promise).mockResolvedValue({ ...importJob('running'), id: 'new-job' })
      startJob.mockReturnValue(start.promise)
      const panel = mountImportSource(source, {
        jobId: 'test-job',
        selection: { importRecorded: false, importPlanned: true, importPhotos: false },
      })

      await startFromWizard(source, panel.container)
      await act(async () => reconnect.resolve(importJob('running')))
      await act(async () => start.resolve({ job_id: 'new-job' }))
      expect(JSON.parse(localStorage.getItem('skadia-import-job-komoot') ?? '{}')).toEqual({
        jobId: 'new-job',
        selection: { importRecorded: true, importPlanned: true, importPhotos: true },
      })

      await advance(2000)
      expect(readJob.mock.calls[1][0]).toBe('/import/komoot/jobs/new-job')
      expect(screen.getByText('Eintrag 1 / 2')).toBeInTheDocument()
    })

    it('keeps reattaching when a manual start returns already_running without a new ID', async () => {
      const reconnect = deferred<ImportJob>()
      readJob.mockReturnValueOnce(reconnect.promise).mockResolvedValue(importJob('running'))
      startJob.mockResolvedValue({ status: 'already_running' })
      const panel = mountImportSource(source)

      await startFromWizard(source, panel.container)
      expect(startJob).toHaveBeenCalledWith('/import/komoot/start')
      expect(localStorage.getItem('skadia-import-job-komoot')).toBe(JSON.stringify({ jobId: 'test-job' }))

      await act(async () => reconnect.resolve(importJob('running')))
      await advance(2000)
      expect(readJob).toHaveBeenCalledTimes(2)
      expect(readJob.mock.calls[1][0]).toBe('/import/komoot/jobs/test-job')
      expect(screen.queryByText('Import fehlgeschlagen')).not.toBeInTheDocument()
    })
  }

  it('aborts a hung poll and ignores its eventual result without AbortSignal.any', async () => {
    if (originalAbortAny) Object.defineProperty(AbortSignal, 'any', { ...originalAbortAny, value: undefined })
    const hung = deferred<ImportJob>()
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

  it('does not erase a newer saved job after an older poll completes', async () => {
    const slowPoll = deferred<ImportJob>()
    readJob.mockResolvedValueOnce(importJob('running')).mockReturnValueOnce(slowPoll.promise)
    mountImportSource(source)
    await advance(2000)
    expect(readJob).toHaveBeenCalledTimes(2)

    const savedReplacement = JSON.stringify({ jobId: 'replacement-job' })
    localStorage.setItem(`skadia-import-job-${source}`, savedReplacement)
    await act(async () => slowPoll.resolve(importJob('completed')))
    expect(screen.getByText('Abgeschlossen')).toBeInTheDocument()
    expect(localStorage.getItem(`skadia-import-job-${source}`)).toBe(savedReplacement)

    fireEvent.click(screen.getByRole('button', { name: /Neuen Import starten/ }))
    expect(localStorage.getItem(`skadia-import-job-${source}`)).toBe(savedReplacement)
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
    expect(localStorage.getItem(`skadia-import-job-${source}`)).toBe(JSON.stringify({ jobId: 'test-job' }))

    await advance(6000)
    expect(readJob).toHaveBeenCalledTimes(3)
  })
})
