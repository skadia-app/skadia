import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { ApiError } from '@/api/client'
import type { RecordingCases } from '@/api/importWizard'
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

const { readJob, startJob, readFusion } = vi.hoisted(() => ({
  readJob: vi.fn<(path: string, signal?: AbortSignal) => Promise<ImportJob>>(),
  startJob: vi.fn<(path: string) => Promise<StartResult>>(),
  readFusion: vi.fn<(limit: number, signal?: AbortSignal) => Promise<RecordingCases>>(),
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

vi.mock('@/components/garmin/GarminConnectionPanel', () => ({ GarminConnectionPanel: () => null }))

vi.mock('@/api/routes', () => ({
  getCapabilities: async () => ({ import_path_enabled: false }),
}))

vi.mock('@/api/importWizard', () => ({
  getFusionCases: readFusion,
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
    readFusion.mockReset().mockResolvedValue({ cases: [], total: 0, computing: false })
    Element.prototype.scrollIntoView = vi.fn()
  })

  afterEach(() => {
    cleanup()
    vi.useRealTimers()
    Element.prototype.scrollIntoView = originalScroll
    if (originalAbortAny) Object.defineProperty(AbortSignal, 'any', originalAbortAny)
    localStorage.removeItem(`skadia-import-job-${source}`)
  })

  it('shows a requested import after one that was started here ended', async () => {
    localStorage.removeItem(`skadia-import-job-${source}`)
    readJob.mockImplementation(async path => importJob(path.endsWith('/local-job') ? 'completed' : 'running'))
    startJob.mockResolvedValue({ job_id: 'local-job' })
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const panel = (jobId?: string) => (
      <QueryClientProvider client={client}>
        <ImportSourcePanel source={source} jobId={jobId} />
      </QueryClientProvider>
    )
    const view = render(panel())
    await startFromWizard(source, view.container)
    await advance(2000)
    expect(screen.getByText('Abgeschlossen')).toBeInTheDocument()

    view.rerender(panel('other-job'))
    await advance(0)
    // Nothing of the ended import is left while the other one is read.
    expect(screen.queryByText('Abgeschlossen')).not.toBeInTheDocument()
    await advance(2000)
    expect(readJob.mock.lastCall?.[0]).toBe(`/import/${source}/jobs/other-job`)
    expect(screen.queryByText('Abgeschlossen')).not.toBeInTheDocument()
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
    it('shows replaced activities and reads rows without update counts', async () => {
      const completed = {
        ...importJob('completed'),
        module_results: [
          { kind: 'activities', created: 1, updated: 3, skipped: 2, open: 0, failed: 0 },
          { kind: 'routes', created: 4, skipped: 1, open: 0, failed: 0 },
        ],
      }
      readJob.mockResolvedValueOnce(importJob('running')).mockResolvedValue(completed)
      mountImportSource(source)
      await advance(2000)
      expect(screen.getByRole('columnheader', { name: 'Aktualisiert' })).toBeInTheDocument()
      expect(screen.getByRole('row', { name: /Aktivitäten 1 3 2 0 0/ })).toBeInTheDocument()
      expect(screen.getByRole('row', { name: /Routen 4 0 1 0 0/ })).toBeInTheDocument()
    })

    it.each([
      [1, '1 Datei konnte nicht heruntergeladen werden. Starte den Import später noch einmal.'],
      [2, '2 Dateien konnten nicht heruntergeladen werden. Starte den Import später noch einmal.'],
    ] as const)('shows the affected tour for %i failed downloads', async (count, message) => {
      const failures = [{ reason: 'file_download_failed', count, names: ['Morgenrunde'] }]
      const failed = {
        ...importJob('failed'),
        module_results: [{ kind: 'activities', created: 0, skipped: 0, open: 0, failed: count, failures }],
      }
      readJob.mockResolvedValueOnce(importJob('running')).mockResolvedValue(failed)
      mountImportSource(source)
      await advance(2000)
      expect(screen.getByText(message)).toBeInTheDocument()
      expect(screen.getByText(/Morgenrunde/)).toBeInTheDocument()
    })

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

    it('keeps following a restored job when already_running arrives afterwards', async () => {
      const reconnect = deferred<ImportJob>()
      const start = deferred<StartResult>()
      readJob.mockReturnValueOnce(reconnect.promise).mockResolvedValue(importJob('running'))
      startJob.mockReturnValue(start.promise)
      const panel = mountImportSource(source)
      await startFromWizard(source, panel.container)
      await act(async () => reconnect.resolve(importJob('running')))
      await advance(2000)
      await act(async () => start.resolve({ status: 'already_running' }))

      expect(screen.queryByText('Import fehlgeschlagen')).not.toBeInTheDocument()
      expect(screen.getByText('Eintrag 1 / 2')).toBeInTheDocument()
      expect(localStorage.getItem('skadia-import-job-komoot')).toBe(JSON.stringify({ jobId: 'test-job' }))
      await advance(2000)
      expect(readJob.mock.calls.at(-1)?.[0]).toBe('/import/komoot/jobs/test-job')
    })

    it.each(['completed', 'failed'] as const)(
      'keeps a restored %s result when already_running arrives afterwards',
      async status => {
        const reconnect = deferred<ImportJob>()
        const start = deferred<StartResult>()
        readJob.mockReturnValueOnce(reconnect.promise).mockResolvedValue(importJob(status))
        startJob.mockReturnValue(start.promise)
        const panel = mountImportSource(source)
        await startFromWizard(source, panel.container)
        await act(async () => reconnect.resolve(importJob('running')))
        await advance(2000)
        const statusLabel = status === 'completed' ? 'Abgeschlossen' : 'Fehlgeschlagen'
        expect(screen.getByText(statusLabel)).toBeInTheDocument()

        await act(async () => start.resolve({ status: 'already_running' }))

        expect(screen.getByText(statusLabel)).toBeInTheDocument()
        expect(screen.queryByRole('status')).not.toBeInTheDocument()
        expect(screen.queryByText('Starte Job...')).not.toBeInTheDocument()

        fireEvent.click(screen.getByRole('button', { name: /Neuen Import starten/ }))
        startJob.mockResolvedValue({ status: 'already_running' })
        await startFromWizard(source, panel.container)
        expect(screen.getByRole('status')).toHaveTextContent('Ein Import läuft bereits.')
        expect(screen.queryByText(statusLabel)).not.toBeInTheDocument()
      },
    )

    it.each(['already_running', 'accepted', 'failed'] as const)(
      'ignores an older start that finishes %s after the next start is accepted',
      async outcome => {
        const reconnect = deferred<ImportJob>()
        const oldStart = deferred<StartResult>()
        const newStart = deferred<StartResult>()
        readJob.mockReturnValueOnce(reconnect.promise).mockResolvedValueOnce(importJob('completed'))
        startJob.mockReturnValueOnce(oldStart.promise).mockReturnValueOnce(newStart.promise)
        const panel = mountImportSource(source)

        await startFromWizard(source, panel.container)
        await act(async () => reconnect.resolve(importJob('running')))
        await advance(2000)
        expect(screen.getByText('Abgeschlossen')).toBeInTheDocument()
        fireEvent.click(screen.getByRole('button', { name: /Neuen Import starten/ }))
        await startFromWizard(source, panel.container)
        readJob.mockResolvedValue({ ...importJob('running'), id: 'new-job' })
        await act(async () => newStart.resolve({ job_id: 'new-job' }))
        await advance(2000)
        const saved = localStorage.getItem('skadia-import-job-komoot')
        expect(JSON.parse(saved ?? '{}')).toMatchObject({ jobId: 'new-job' })

        await act(async () => {
          if (outcome === 'failed') oldStart.reject(new Error('Old start failed'))
          else oldStart.resolve(outcome === 'accepted' ? { job_id: 'old-job' } : { status: 'already_running' })
        })
        expect(screen.queryByRole('status')).not.toBeInTheDocument()
        expect(screen.queryByText('Old start failed')).not.toBeInTheDocument()
        expect(localStorage.getItem('skadia-import-job-komoot')).toBe(saved)
        await advance(2000)
        expect(readJob.mock.calls.at(-1)?.[0]).toBe('/import/komoot/jobs/new-job')
        expect(screen.getByText('Eintrag 1 / 2')).toBeInTheDocument()
      },
    )

    it('explains an already-running import when no saved job can be restored', async () => {
      startJob.mockResolvedValue({ status: 'already_running' })
      const panel = mountImportSource(source, { jobId: '' })
      await startFromWizard(source, panel.container)
      expect(screen.queryByText('Import fehlgeschlagen')).not.toBeInTheDocument()
      expect(screen.getByRole('status')).toHaveTextContent('Ein Import läuft bereits.')
      expect(readJob).not.toHaveBeenCalled()

      startJob.mockResolvedValue({ job_id: 'new-job' })
      readJob.mockResolvedValue({ ...importJob('running'), id: 'new-job' })
      fireEvent.click(screen.getByRole('button', { name: /Import starten/ }))
      await advance(0)
      await advance(2000)
      expect(screen.queryByRole('status')).not.toBeInTheDocument()
      expect(readJob.mock.calls.at(-1)?.[0]).toBe('/import/komoot/jobs/new-job')
      expect(screen.getByText('Eintrag 1 / 2')).toBeInTheDocument()
    })

    it('clears the already-running notice when returning to login', async () => {
      startJob.mockResolvedValue({ status: 'already_running' })
      const panel = mountImportSource(source, { jobId: '' })
      await startFromWizard(source, panel.container)
      expect(screen.getByRole('status')).toHaveTextContent('Ein Import läuft bereits.')

      fireEvent.click(screen.getByRole('button', { name: /Neu anmelden/ }))

      expect(panel.container.querySelector('input[type="email"]')).toBeInTheDocument()
      expect(screen.queryByRole('status')).not.toBeInTheDocument()
      expect(readJob).not.toHaveBeenCalled()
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

  if (source !== 'komoot') {
    it('clears the current item and logs the same counter again after a module transition', async () => {
      const current = { ...importJob('running'), current_module: '4/8' }
      readJob
        .mockResolvedValueOnce(importJob('running'))
        .mockResolvedValueOnce(current)
        .mockResolvedValueOnce({ ...current, current_module: '' })
        .mockResolvedValue(current)
      mountImportSource(source)
      await advance(2000)
      expect(screen.getAllByText('4/8')).toHaveLength(2)
      await advance(2000)
      expect(screen.getAllByText('4/8')).toHaveLength(1)
      await advance(2000)
      expect(screen.getAllByText('4/8')).toHaveLength(3)
    })

    it('explains expired uploads without disclosing the server response', async () => {
      readJob.mockResolvedValueOnce(importJob('running')).mockResolvedValue(importJob('completed'))
      const panel = mountImportSource(source)
      await advance(2000)
      fireEvent.click(screen.getByRole('button', { name: /Neuen Import starten/ }))
      startJob.mockRejectedValueOnce(new ApiError(400, 'private response', { code: 'import_upload_unavailable' }))
      await startFromWizard(source, panel.container)
      expect(screen.getByText(/Lade den Export erneut hoch/)).toBeInTheDocument()
      expect(panel.container.textContent).not.toContain('private response')
      fireEvent.click(screen.getByRole('button', { name: /Neuen Import starten/ }))
      startJob.mockResolvedValue({ job_id: 'retry' })
      await startFromWizard(source, panel.container)
      expect(startJob).toHaveBeenCalledTimes(2)
      expect(localStorage.getItem(`skadia-import-job-${source}`)).toBe(JSON.stringify({ jobId: 'retry' }))
    })

    it.each(['completed', 'failed'] as const)(
      'localizes %s job diagnostics and suppresses unsafe details',
      async status => {
        const job = {
          ...importJob(status),
          errors: [
            'health/health sleep file 1 record 2 (sleep_start): invalid timestamp format',
            'activities/activity row 3 (fit): file too large',
            'gear/gear file 7 (json): file too large',
            'activities/activity row 4 (secret): private response',
          ],
        }
        readJob.mockResolvedValueOnce(importJob('running')).mockResolvedValue(job)
        const panel = mountImportSource(source)
        await advance(2000)
        expect(panel.container.textContent).toMatch(/Schlaf.*Datei 1.*Datensatz 2.*Schlafbeginn.*Ungültiges Zeitformat/)
        expect(panel.container.textContent).toMatch(/Zeile 3.*FIT.*Datei zu groß/)
        expect(panel.container.textContent).toMatch(/Datei 7.*JSON.*Datei zu groß/)
        expect(panel.container.textContent).not.toMatch(/secret|private response|invalid timestamp|file too large/)
      },
    )

    it.each(['success', 'failure'] as const)(
      'ignores an old fusion lookup %s after the next job completes',
      async outcome => {
        const oldFusion = deferred<RecordingCases>()
        readFusion.mockReturnValueOnce(oldFusion.promise).mockResolvedValue({ cases: [], total: 1, computing: false })
        readJob.mockResolvedValueOnce(importJob('running')).mockResolvedValueOnce(importJob('completed'))
        const panel = mountImportSource(source)
        await advance(2000)
        expect(screen.getByText('Abgeschlossen')).toBeInTheDocument()

        fireEvent.click(screen.getByRole('button', { name: /Neuen Import starten/ }))
        startJob.mockResolvedValue({ job_id: 'new-job' })
        readJob.mockResolvedValue({ ...importJob('completed'), id: 'new-job' })
        await startFromWizard(source, panel.container)
        await advance(2000)
        await advance(1)
        expect(screen.getByText('1 offener Fall')).toBeInTheDocument()

        await act(async () => {
          if (outcome === 'failure') oldFusion.reject(new Error('offline'))
          else oldFusion.resolve({ cases: [], total: 132, computing: false })
        })
        await advance(1)
        expect(screen.getByText('1 offener Fall')).toBeInTheDocument()
        expect(screen.queryByText('132 offene Fälle')).not.toBeInTheDocument()
      },
    )

    it.each([0, 1])('does not reuse a restored summary while the next %i-candidate summary is pending', async count => {
      const reconnect = deferred<ImportJob>()
      const start = deferred<StartResult>()
      const nextFusion = deferred<RecordingCases>()
      readJob.mockReturnValueOnce(reconnect.promise).mockResolvedValueOnce(importJob('completed'))
      readFusion
        .mockResolvedValueOnce({ cases: [], total: 132, computing: false })
        .mockReturnValueOnce(nextFusion.promise)
      startJob.mockReturnValueOnce(start.promise)
      const panel = mountImportSource(source)

      await startFromWizard(source, panel.container)
      await act(async () => reconnect.resolve(importJob('running')))
      await advance(2000)
      await advance(1)
      expect(screen.getByText('132 offene Fälle')).toBeInTheDocument()

      readJob.mockResolvedValue({ ...importJob('completed'), id: 'new-job' })
      await act(async () => start.resolve({ job_id: 'new-job' }))
      await advance(2000)
      expect(screen.getByText('Abgeschlossen')).toBeInTheDocument()
      expect(readFusion).toHaveBeenCalledTimes(2)
      expect(screen.queryByText(/offene[r]? F/)).not.toBeInTheDocument()

      await act(async () => nextFusion.resolve({ cases: [], total: count, computing: false }))
      await advance(1)
      if (count) expect(screen.getByText('1 offener Fall')).toBeInTheDocument()
      else expect(screen.queryByText(/offene[r]? F/)).not.toBeInTheDocument()
    })

    it('aborts the fusion lookup when its completed job leaves the panel', async () => {
      readFusion.mockReturnValue(new Promise(() => {}))
      readJob.mockResolvedValueOnce(importJob('running')).mockResolvedValue(importJob('completed'))
      const panel = mountImportSource(source)
      await advance(2000)
      const signal = readFusion.mock.calls[0][1]
      panel.unmount()
      expect(signal?.aborted).toBe(true)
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
