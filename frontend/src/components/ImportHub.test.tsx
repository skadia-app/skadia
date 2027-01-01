import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '@/api/client'
import '@/i18n/i18n'
import ImportHub, { getImportHubAcceptAttr, ImportUploadPanel, isIOSPlatform } from './ImportHub'

const mocks = vi.hoisted(() => ({
  fetchImportQueueCount: vi.fn<() => Promise<number>>(),
  getHotfolderSettings: vi.fn<() => Promise<{ hotfolder_active: boolean }>>(),
  apiUpload: vi.fn(),
}))

vi.mock('@/api/importQueue', async () => {
  const actual = await vi.importActual<typeof import('@/api/importQueue')>('@/api/importQueue')
  return {
    ...actual,
    fetchImportQueueCount: mocks.fetchImportQueueCount,
  }
})

vi.mock('@/api/settings', () => ({
  getHotfolderSettings: mocks.getHotfolderSettings,
}))

vi.mock('@/api/client', async () => {
  const actual = await vi.importActual<typeof import('@/api/client')>('@/api/client')
  return {
    ...actual,
    apiUpload: mocks.apiUpload,
  }
})

function LocationProbe() {
  const location = useLocation()
  return <div data-testid="location">{location.pathname + location.search}</div>
}

function renderHub(initialEntry = '/') {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })

  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[initialEntry]}>
        <ImportHub />
        <Routes>
          <Route path="*" element={<LocationProbe />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

function renderUploadPanel() {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
  return {
    client,
    ...render(
      <QueryClientProvider client={client}>
        <ImportUploadPanel onGoToQueue={vi.fn()} onNavigate={vi.fn()} />
      </QueryClientProvider>,
    ),
  }
}

describe('ImportHub', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    mocks.apiUpload.mockReset()
    mocks.fetchImportQueueCount.mockResolvedValue(0)
    mocks.getHotfolderSettings.mockResolvedValue({ hotfolder_active: false })
    mocks.apiUpload.mockResolvedValue({ activity: { id: 'act-1' } })
  })

  it('navigates importer shortcuts to the central imports page', async () => {
    const user = userEvent.setup()
    renderHub('/dashboard')

    await user.click(screen.getByRole('button', { name: 'Import-Hub öffnen' }))
    await user.click(await screen.findByRole('button', { name: /Garmin Connect/i }))

    expect(screen.getByTestId('location')).toHaveTextContent('/imports?source=garmin')
  })

  it.each([
    ['Strava', '/imports?source=strava'],
    ['Komoot', '/imports?source=komoot'],
    ['Aktivität manuell erstellen', '/activities/manual'],
    ['Hotfolder nicht aktiv', '/settings'],
  ])('closes the hub and navigates the %s shortcut', async (name, destination) => {
    const user = userEvent.setup()
    renderHub('/dashboard')
    await user.click(screen.getByRole('button', { name: 'Import-Hub öffnen' }))
    await user.click(await screen.findByRole('button', { name: new RegExp(`${name}$`) }))
    expect(screen.getByTestId('location')).toHaveTextContent(destination)
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })

  it('shows pending and active hotfolder states and caps the trigger count', async () => {
    let resolve!: (value: { hotfolder_active: boolean }) => void
    mocks.getHotfolderSettings.mockReturnValue(
      new Promise(res => {
        resolve = res
      }),
    )
    mocks.fetchImportQueueCount.mockResolvedValue(12)
    const user = userEvent.setup()
    renderHub()
    expect(await screen.findByText('9+')).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: 'Import-Hub öffnen' }))
    expect(screen.getByRole('button', { name: 'Lade…' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: '12 zu prüfen' })).toBeInTheDocument()
    resolve({ hotfolder_active: true })
    expect(await screen.findByRole('button', { name: 'Hotfolder aktiv' })).toBeInTheDocument()
  })

  it('groups media outcomes in order, limits secondary groups and preserves their actions', async () => {
    const groups = ['assigned', 'queued', 'duplicate', 'skipped_limit_reached', 'error'] as const
    const results = groups.flatMap(status =>
      Array.from({ length: 4 }, (_, i) => ({
        status,
        filename: `${status}-${i}.jpg`,
        activity_id: status === 'assigned' ? `activity-${i}` : undefined,
        activity_title: status === 'assigned' ? `Synthetic activity ${i}` : undefined,
        error: status === 'error' ? 'processing failed' : undefined,
      })),
    )
    mocks.apiUpload.mockResolvedValueOnce({ results })
    const user = userEvent.setup()
    const { container } = renderHub()
    await user.click(screen.getByRole('button', { name: 'Import-Hub öffnen' }))
    fireEvent.change(container.querySelector('input[type="file"]')!, {
      target: { files: results.map(item => new File(['x'], item.filename)) },
    })
    const heading = await screen.findByText('Zugeordnet (4)')
    const panel = heading.parentElement!.parentElement!
    const headings = [...panel.querySelectorAll('p.font-semibold')].map(item => item.textContent)
    expect(headings).toEqual([
      'Zugeordnet (4)',
      'Zu prüfen (4)',
      'Duplikate (4)',
      'Übersprungen (4)',
      'Fehlgeschlagen (4)',
    ])
    expect(within(panel).getAllByText('1 weitere…')).toHaveLength(4)
    expect(within(panel).getByText('assigned-3.jpg')).toBeInTheDocument()
    for (const group of groups.slice(1)) {
      expect(within(panel).getByText(`${group}-2.jpg`)).toBeInTheDocument()
      expect(within(panel).queryByText(`${group}-3.jpg`)).not.toBeInTheDocument()
    }
    expect(within(panel).getByRole('link', { name: 'Synthetic activity 3' })).toHaveAttribute(
      'href',
      '/activities/activity-3',
    )
    expect(within(panel).getByText('queued-0.jpg').parentElement).toHaveTextContent('Zu prüfen')
    expect(within(panel).getByText('duplicate-0.jpg').parentElement).toHaveTextContent('Duplikat')
    expect(within(panel).getByText('skipped_limit_reached-0.jpg').parentElement).toHaveTextContent('Limit erreicht')
    await user.click(within(panel).getByRole('button', { name: 'Zu prüfen öffnen →' }))
    expect(screen.getByTestId('location')).toHaveTextContent('/imports?view=review')
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })

  it('navigates the queue badge to manual review', async () => {
    mocks.fetchImportQueueCount.mockResolvedValue(3)
    const user = userEvent.setup()
    renderHub('/dashboard')

    await user.click(screen.getByRole('button', { name: 'Import-Hub öffnen' }))
    await user.click(await screen.findByRole('button', { name: /3 zu prüfen/i }))

    expect(screen.getByTestId('location')).toHaveTextContent('/imports?view=review')
  })

  it('uses strict extensions on desktop and omits accept on iOS/iPadOS so activity files are not greyed out', () => {
    const desktopNav = { userAgent: 'Mozilla/5.0 (X11; Linux x86_64)', platform: 'Linux x86_64', maxTouchPoints: 0 }
    const iphoneNav = {
      userAgent: 'Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X)',
      platform: 'iPhone',
      maxTouchPoints: 5,
    }
    const ipadDesktopModeNav = {
      userAgent: 'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)',
      platform: 'MacIntel',
      maxTouchPoints: 5,
    }

    expect(isIOSPlatform(desktopNav)).toBe(false)
    expect(isIOSPlatform(iphoneNav)).toBe(true)
    expect(isIOSPlatform(ipadDesktopModeNav)).toBe(true)

    const desktopAccept = getImportHubAcceptAttr(desktopNav) ?? ''
    expect(desktopAccept).toContain('.fit')
    expect(desktopAccept).toContain('.fit.gz')
    expect(desktopAccept).toContain('.gpx.gz')
    expect(desktopAccept).toContain('.tcx.gz')
    expect(desktopAccept).toContain('.xml')
    expect(desktopAccept).not.toContain('application/octet-stream')

    expect(getImportHubAcceptAttr(iphoneNav)).toBeUndefined()
    expect(getImportHubAcceptAttr(ipadDesktopModeNav)).toBeUndefined()
  })

  it('shows an error instead of silently dropping unsupported files', async () => {
    const { container } = renderUploadPanel()
    const input = container.querySelector('input[type="file"]') as HTMLInputElement
    expect(input).not.toBeNull()

    const zipFile = new File(['zip'], 'export.zip', { type: 'application/zip' })
    fireEvent.change(input, { target: { files: [zipFile] } })

    expect(await screen.findByText('Nicht unterstütztes Dateiformat')).toBeInTheDocument()
    expect(screen.getByText('export.zip')).toBeInTheDocument()
    expect(mocks.apiUpload).not.toHaveBeenCalled()
  })

  it.each([
    [{ activity_id: 'a1' }, true],
    [{ status: 'duplicate', activity_id: 'a1' }, false],
  ])('refreshes activities and statistics after %o: %s', async (answer, refreshed) => {
    mocks.apiUpload.mockResolvedValue(answer)
    const { client, container } = renderUploadPanel()
    const views = [['activities', 'dashboard-recent'], ['lifetime-stats', ''], ['calendar-activities']]
    for (const key of views) client.setQueryData(key, {})
    const input = container.querySelector('input[type="file"]') as HTMLInputElement
    fireEvent.change(input, { target: { files: [new File(['fit'], 'ride.fit')] } })
    await waitFor(() => expect(mocks.apiUpload).toHaveBeenCalledTimes(1))
    await waitFor(() => expect(screen.queryByText(/wird verarbeitet/i)).not.toBeInTheDocument())
    await waitFor(() =>
      expect(views.map(key => client.getQueryState(key)?.isInvalidated)).toEqual(views.map(() => refreshed)),
    )
  })

  it('accepts gzipped activity exports (.fit.gz) and reports rejected files in mixed batches', async () => {
    const { container } = renderUploadPanel()
    const input = container.querySelector('input[type="file"]') as HTMLInputElement

    const fitGz = new File(['gzip'], 'ride.fit.gz', { type: 'application/gzip' })
    const badFile = new File(['bad'], 'archive.zip', { type: 'application/zip' })
    fireEvent.change(input, { target: { files: [fitGz, badFile] } })

    await waitFor(() => {
      expect(mocks.apiUpload).toHaveBeenCalledTimes(1)
    })
    expect(await screen.findByText('ride.fit.gz')).toBeInTheDocument()
    expect(await screen.findByText('archive.zip')).toBeInTheDocument()
    expect(await screen.findByText('Nicht unterstütztes Dateiformat')).toBeInTheDocument()
  })

  describe('multi-file activity batches', () => {
    function problem(status: number, detail: string): ApiError {
      const body = { type: 'about:blank', title: 'Error', status, detail }
      return new ApiError(status, JSON.stringify(body), body)
    }

    function deferred<T>() {
      let resolve!: (value: T) => void
      let reject!: (reason: unknown) => void
      const promise = new Promise<T>((res, rej) => {
        resolve = res
        reject = rej
      })
      return { promise, resolve, reject }
    }

    function dropFiles(container: HTMLElement, names: string[]) {
      const input = container.querySelector('input[type="file"]') as HTMLInputElement
      const files = names.map(name => new File(['x'], name, { type: 'application/octet-stream' }))
      fireEvent.change(input, { target: { files } })
    }

    it('shows completed/total counts and every file state while the batch is running', async () => {
      const first = deferred<unknown>()
      const second = deferred<unknown>()
      const third = deferred<unknown>()
      mocks.apiUpload
        .mockReturnValueOnce(first.promise)
        .mockReturnValueOnce(second.promise)
        .mockReturnValueOnce(third.promise)

      const { container } = renderUploadPanel()
      dropFiles(container, ['a.fit', 'b.gpx', 'c.tcx'])

      expect(await screen.findByText('0 von 3 Dateien verarbeitet')).toBeInTheDocument()
      const bar = screen.getByRole('progressbar', { name: 'Upload-Fortschritt' })
      expect(bar).toHaveAttribute('aria-valuenow', '0')
      expect(bar).toHaveAttribute('aria-valuemax', '3')
      expect(screen.getByText('a.fit')).toBeInTheDocument()
      expect(screen.getByText('b.gpx')).toBeInTheDocument()
      expect(screen.getByText('c.tcx')).toBeInTheDocument()
      expect(screen.getAllByText('Wartet')).toHaveLength(2)
      expect(screen.getAllByText('Wird verarbeitet…')).toHaveLength(1)
      expect(mocks.apiUpload).toHaveBeenCalledTimes(1)

      first.resolve({ activity: { id: 'act-a' } })
      expect(await screen.findByText('1 von 3 Dateien verarbeitet')).toBeInTheDocument()
      expect(screen.getByRole('progressbar')).toHaveAttribute('aria-valuenow', '1')
      expect(screen.getByText(/^Importiert/)).toBeInTheDocument()
      await waitFor(() => expect(mocks.apiUpload).toHaveBeenCalledTimes(2))

      second.resolve({ status: 'duplicate', activity_id: 'act-b' })
      expect(await screen.findByText('2 von 3 Dateien verarbeitet')).toBeInTheDocument()
      await waitFor(() => expect(mocks.apiUpload).toHaveBeenCalledTimes(3))

      third.resolve({ activity: { id: 'act-c' } })
      expect(await screen.findByText('3 Dateien verarbeitet')).toBeInTheDocument()
    })

    it('maps each API outcome to its own state and keeps the end-of-batch summary until dismissed', async () => {
      mocks.apiUpload
        .mockResolvedValueOnce({ activity: { id: 'act-1' } })
        .mockResolvedValueOnce({ status: 'duplicate', activity_id: 'act-2' })
        .mockRejectedValueOnce(problem(400, 'unsupported format'))
        .mockRejectedValueOnce(problem(422, 'invalid format'))
        .mockResolvedValueOnce({ status: 'enriched', activity_id: 'act-5' })
        .mockResolvedValueOnce({ status: 'completed', data_type: 'non_activity', fit_type: 32 })
        .mockRejectedValueOnce(problem(400, 'unsupported or unreadable file: decompress .gz: gzip: invalid header'))

      const { container } = renderUploadPanel()
      dropFiles(container, [
        'ride.fit',
        'again.fit',
        'weird.xml',
        'broken.fit',
        'update.gpx',
        'sleep.fit',
        'bad.fit.gz',
      ])

      expect(await screen.findByText('7 Dateien verarbeitet')).toBeInTheDocument()
      expect(
        screen.getByText(
          '1 importiert · 1 aktualisiert · 1 ohne Aktivität verarbeitet · 1 Duplikat · 1 nicht unterstützt · 2 fehlgeschlagen',
        ),
      ).toBeInTheDocument()
      expect(screen.getAllByText(/^Importiert/)).toHaveLength(1)
      expect(screen.getByText(/^Aktualisiert/)).toBeInTheDocument()
      expect(screen.getByText('Verarbeitet (keine Aktivität)')).toBeInTheDocument()
      expect(screen.getByText(/^Duplikat/)).toBeInTheDocument()
      expect(screen.getByText('Nicht unterstütztes Dateiformat')).toBeInTheDocument()
      expect(screen.getAllByText('Fehlgeschlagen')).toHaveLength(2)
      expect(screen.getByText('Ungültiges Dateiformat')).toBeInTheDocument()
      expect(screen.queryByText(/decompress/)).not.toBeInTheDocument()
      expect(screen.getAllByRole('button', { name: 'Aktivität öffnen' })).toHaveLength(3)
      expect(screen.getByRole('progressbar')).toHaveAttribute('aria-valuenow', '7')

      await userEvent.setup().click(screen.getByRole('button', { name: 'Weitere hochladen' }))
      expect(screen.queryByText('ride.fit')).not.toBeInTheDocument()
      expect(container.querySelector('input[type="file"]')).not.toBeNull()
    })

    it('keeps a single file listed when the edited activity kept its recording', async () => {
      mocks.apiUpload.mockResolvedValueOnce({ status: 'duplicate', activity_id: 'act-1', edits_kept: true })
      const { container } = renderUploadPanel()
      dropFiles(container, ['ride.fit'])

      expect(
        await screen.findByText('Die Aktivität ist zugeschnitten oder aufgeteilt. Ihre Aufnahme wurde nicht ersetzt.'),
      ).toBeInTheDocument()
      expect(screen.getByRole('button', { name: 'Aktivität öffnen' })).toBeInTheDocument()
    })

    it('localizes a media quota failure and hides provider details', async () => {
      mocks.apiUpload.mockResolvedValueOnce({
        results: [{ filename: 'private-server-name.jpg', status: 'storage_quota_exceeded', error: 'private response' }],
      })
      const { container } = renderUploadPanel()
      dropFiles(container, ['photo.jpg'])
      expect(await screen.findByText(/Speicherkontingent überschritten/)).toBeInTheDocument()
      expect(container.textContent).not.toContain('private response')
      expect(container.textContent).not.toContain('private-server-name')
      expect(container.textContent).toContain('photo.jpg')
    })

    it('shows a generic message with the status instead of a raw proxy error page', async () => {
      const html = '<html><body><h1>502 Bad Gateway</h1></body></html>'
      mocks.apiUpload.mockRejectedValueOnce(new ApiError(502, html))

      const { container } = renderUploadPanel()
      dropFiles(container, ['one.fit', 'two.fit'])

      expect(await screen.findByText('Der Server hat die Datei nicht angenommen (HTTP 502)')).toBeInTheDocument()
      expect(screen.queryByText(/Bad Gateway/)).not.toBeInTheDocument()
    })

    it('counts a failed request as processed and continues with the remaining files', async () => {
      mocks.apiUpload
        .mockRejectedValueOnce(new TypeError('Failed to fetch'))
        .mockResolvedValueOnce({ activity: { id: 'act-2' } })

      const { container } = renderUploadPanel()
      dropFiles(container, ['one.fit', 'two.fit'])

      expect(await screen.findByText('2 Dateien verarbeitet')).toBeInTheDocument()
      expect(screen.getByText('1 importiert · 1 fehlgeschlagen')).toBeInTheDocument()
      expect(screen.getByText('Netzwerkfehler')).toBeInTheDocument()
      expect(mocks.apiUpload).toHaveBeenCalledTimes(2)
    })

    it('lists files rejected before upload as already processed', async () => {
      const gate = deferred<unknown>()
      mocks.apiUpload.mockReturnValueOnce(gate.promise)

      const { container } = renderUploadPanel()
      dropFiles(container, ['ride.fit', 'notes.zip'])

      expect(await screen.findByText('1 von 2 Dateien verarbeitet')).toBeInTheDocument()
      expect(screen.getByText('notes.zip')).toBeInTheDocument()
      expect(screen.getByText('Nicht unterstütztes Dateiformat')).toBeInTheDocument()

      gate.resolve({ activity: { id: 'act-1' } })
      expect(await screen.findByText('2 Dateien verarbeitet')).toBeInTheDocument()
      expect(screen.getByText('1 importiert · 1 nicht unterstützt')).toBeInTheDocument()
    })

    function uploadedNames(): string[] {
      return mocks.apiUpload.mock.calls.map(call => ((call[1] as FormData).get('file') as File).name)
    }

    it('appends files picked during a running batch to the same sequential run', async () => {
      const first = deferred<unknown>()
      const second = deferred<unknown>()
      const third = deferred<unknown>()
      mocks.apiUpload
        .mockReturnValueOnce(first.promise)
        .mockReturnValueOnce(second.promise)
        .mockReturnValueOnce(third.promise)

      const { container } = renderUploadPanel()
      dropFiles(container, ['a.fit', 'b.fit'])
      expect(await screen.findByText('0 von 2 Dateien verarbeitet')).toBeInTheDocument()

      dropFiles(container, ['c.gpx', 'notes.zip'])
      expect(await screen.findByText('1 von 4 Dateien verarbeitet')).toBeInTheDocument()
      expect(screen.getByRole('progressbar')).toHaveAttribute('aria-valuemax', '4')
      expect(screen.getByRole('progressbar')).toHaveAttribute('aria-valuenow', '1')
      expect(screen.getByText('c.gpx')).toBeInTheDocument()
      expect(screen.getByText('Nicht unterstütztes Dateiformat')).toBeInTheDocument()
      // The running file is untouched and no second request was started.
      expect(screen.getAllByText('Wird verarbeitet…')).toHaveLength(1)
      expect(mocks.apiUpload).toHaveBeenCalledTimes(1)

      first.resolve({ activity: { id: 'act-a' } })
      await waitFor(() => expect(mocks.apiUpload).toHaveBeenCalledTimes(2))
      expect(screen.getByText('2 von 4 Dateien verarbeitet')).toBeInTheDocument()

      second.resolve({ activity: { id: 'act-b' } })
      await waitFor(() => expect(mocks.apiUpload).toHaveBeenCalledTimes(3))
      third.resolve({ status: 'duplicate', activity_id: 'act-c' })

      expect(await screen.findByText('4 Dateien verarbeitet')).toBeInTheDocument()
      expect(screen.getByText('2 importiert · 1 Duplikat · 1 nicht unterstützt')).toBeInTheDocument()
      expect(uploadedNames()).toEqual(['a.fit', 'b.fit', 'c.gpx'])
    })

    it('appends a window drop to a running batch instead of dropping it', async () => {
      const first = deferred<unknown>()
      mocks.apiUpload.mockReturnValueOnce(first.promise).mockResolvedValueOnce({ activity: { id: 'act-b' } })

      renderHub()
      const fileOf = (name: string) => new File(['x'], name, { type: 'application/octet-stream' })
      fireEvent.drop(window, { dataTransfer: { files: [fileOf('a.fit')], types: ['Files'] } })
      expect(await screen.findByText('0 von 1 Datei verarbeitet')).toBeInTheDocument()

      fireEvent.drop(window, { dataTransfer: { files: [fileOf('b.fit')], types: ['Files'] } })
      expect(await screen.findByText('0 von 2 Dateien verarbeitet')).toBeInTheDocument()
      expect(mocks.apiUpload).toHaveBeenCalledTimes(1)

      first.resolve({ activity: { id: 'act-a' } })
      expect(await screen.findByText('2 Dateien verarbeitet')).toBeInTheDocument()
      expect(uploadedNames()).toEqual(['a.fit', 'b.fit'])
    })

    it('uploads media picked during a running batch after the activity files', async () => {
      const first = deferred<unknown>()
      mocks.apiUpload.mockReturnValueOnce(first.promise).mockResolvedValueOnce({ results: [{ status: 'queued' }] })

      const { container } = renderUploadPanel()
      dropFiles(container, ['a.fit'])
      expect(await screen.findByText('0 von 1 Datei verarbeitet')).toBeInTheDocument()
      dropFiles(container, ['photo.jpg'])
      expect(mocks.apiUpload).toHaveBeenCalledTimes(1)

      first.resolve({ activity: { id: 'act-a' } })
      expect(await screen.findByText('1 Datei verarbeitet')).toBeInTheDocument()
      expect(screen.getByText('photo.jpg')).toBeInTheDocument()
      expect(screen.getByText('a.fit')).toBeInTheDocument()
      expect(mocks.apiUpload).toHaveBeenCalledTimes(2)
    })

    it('sends a distinct idempotency key with every activity upload', async () => {
      const { container } = renderUploadPanel()
      dropFiles(container, ['a.fit', 'b.fit'])

      expect(await screen.findByText('2 Dateien verarbeitet')).toBeInTheDocument()
      const keys = mocks.apiUpload.mock.calls.map(call => (call[2] as { idempotencyKey?: string }).idempotencyKey)
      expect(keys).toHaveLength(2)
      expect(keys[0]).toBeTruthy()
      expect(keys[0]).not.toBe(keys[1])
    })

    it('stops the remaining uploads when the panel unmounts', async () => {
      const first = deferred<unknown>()
      mocks.apiUpload.mockReturnValueOnce(first.promise)

      const { container, unmount } = renderUploadPanel()
      dropFiles(container, ['a.fit', 'b.fit', 'c.fit'])
      expect(await screen.findByText('0 von 3 Dateien verarbeitet')).toBeInTheDocument()
      const signal = (mocks.apiUpload.mock.calls[0][2] as { signal: AbortSignal }).signal
      expect(signal.aborted).toBe(false)

      unmount()
      expect(signal.aborted).toBe(true)

      first.resolve({ activity: { id: 'act-a' } })
      await act(async () => {
        await Promise.resolve()
      })
      expect(mocks.apiUpload).toHaveBeenCalledTimes(1)
    })

    it('cancels a single waiting file and still sends the others', async () => {
      const first = deferred<unknown>()
      mocks.apiUpload.mockReturnValueOnce(first.promise)

      const { container } = renderUploadPanel()
      dropFiles(container, ['a.fit', 'b.fit', 'c.fit'])
      fireEvent.click(await screen.findByRole('button', { name: 'Upload von b.fit abbrechen' }))

      expect(screen.getByText('Abgebrochen')).toBeInTheDocument()
      expect(screen.getByText('0 von 2 Dateien verarbeitet')).toBeInTheDocument()
      expect(screen.queryByRole('button', { name: 'Upload von b.fit abbrechen' })).not.toBeInTheDocument()

      first.resolve({ activity: { id: 'act-a' } })
      expect(await screen.findByText('2 Dateien verarbeitet')).toBeInTheDocument()
      expect(screen.getByText('2 importiert · 1 abgebrochen')).toBeInTheDocument()
      expect(uploadedNames()).toEqual(['a.fit', 'c.fit'])
    })

    it('cancels the whole batch but reports the outcome of the file being processed', async () => {
      const first = deferred<unknown>()
      mocks.apiUpload.mockReturnValueOnce(first.promise)
      const fetchSpy = vi.spyOn(globalThis, 'fetch')

      const { container } = renderUploadPanel()
      dropFiles(container, ['a.fit', 'b.fit', 'photo.jpg'])
      expect(await screen.findByText('0 von 3 Dateien verarbeitet')).toBeInTheDocument()
      expect(screen.queryByRole('button', { name: 'Upload von a.fit abbrechen' })).not.toBeInTheDocument()
      const signal = (mocks.apiUpload.mock.calls[0][2] as { signal: AbortSignal }).signal

      fireEvent.click(screen.getByRole('button', { name: 'Alle wartenden abbrechen' }))
      expect(signal.aborted).toBe(false)
      expect(screen.getByText('Wird verarbeitet…')).toBeInTheDocument()
      expect(screen.getByText('photo.jpg')).toBeInTheDocument()
      expect(screen.getAllByText('Abgebrochen')).toHaveLength(2)
      expect(screen.queryByRole('button', { name: 'Alle wartenden abbrechen' })).not.toBeInTheDocument()

      first.resolve({ activity: { id: 'act-a' } })
      expect(await screen.findByText('1 importiert · 2 abgebrochen')).toBeInTheDocument()
      expect(uploadedNames()).toEqual(['a.fit'])
      expect(fetchSpy).not.toHaveBeenCalled()
      fetchSpy.mockRestore()
    })

    it('sends files that are added after the batch was cancelled', async () => {
      const first = deferred<unknown>()
      mocks.apiUpload.mockReturnValueOnce(first.promise)

      const { container } = renderUploadPanel()
      dropFiles(container, ['a.fit', 'b.fit'])
      fireEvent.click(await screen.findByRole('button', { name: 'Alle wartenden abbrechen' }))
      dropFiles(container, ['c.fit'])

      first.resolve({ activity: { id: 'act-a' } })
      expect(await screen.findByText('2 importiert · 1 abgebrochen')).toBeInTheDocument()
      expect(uploadedNames()).toEqual(['a.fit', 'c.fit'])
    })

    it('clears finished entries and keeps the failed ones until the list is dismissed', async () => {
      mocks.apiUpload
        .mockResolvedValueOnce({ activity: { id: 'act-a' } })
        .mockRejectedValueOnce(problem(500, ''))
        .mockResolvedValueOnce({ status: 'duplicate', activity_id: 'act-c' })

      const { container } = renderUploadPanel()
      dropFiles(container, ['a.fit', 'b.fit', 'c.fit'])
      fireEvent.click(await screen.findByRole('button', { name: 'Fertige ausblenden' }))

      expect(screen.queryByText('a.fit')).not.toBeInTheDocument()
      expect(screen.queryByText('c.fit')).not.toBeInTheDocument()
      expect(screen.getByText('b.fit')).toBeInTheDocument()
      expect(screen.queryByRole('button', { name: 'Fertige ausblenden' })).not.toBeInTheDocument()

      fireEvent.click(screen.getByRole('button', { name: 'Weitere hochladen' }))
      expect(screen.queryByText('b.fit')).not.toBeInTheDocument()
    })

    it('returns to the drop zone when clearing leaves nothing', async () => {
      const { container } = renderUploadPanel()
      dropFiles(container, ['a.fit', 'b.fit'])
      const clear = await screen.findByRole('button', { name: 'Fertige ausblenden' })
      clear.focus()
      fireEvent.click(clear)

      expect(screen.queryByText('a.fit')).not.toBeInTheDocument()
      const dropZone = container.querySelector('input[type="file"]')
      expect(dropZone).not.toBeNull()
      // The next Tab reaches the drop zone instead of starting at the top of the page.
      expect(document.activeElement).not.toBe(document.body)
      expect(document.activeElement).toContainElement(dropZone as HTMLElement)
    })

    it('counts the batch as finished only after its photos were sent', async () => {
      const media = deferred<unknown>()
      mocks.apiUpload.mockResolvedValueOnce({ activity: { id: 'act-1' } }).mockReturnValueOnce(media.promise)

      const { container } = renderUploadPanel()
      dropFiles(container, ['ride.fit', 'photo.jpg'])
      expect(await screen.findByText('1 von 2 Dateien verarbeitet')).toBeInTheDocument()
      expect(screen.getByText('Wird verarbeitet…')).toBeInTheDocument()
      // Clearing now would bring the entry back with the next result.
      expect(screen.queryByRole('button', { name: 'Fertige ausblenden' })).not.toBeInTheDocument()

      media.resolve({ results: [{ filename: 'photo.jpg', status: 'queued' }] })
      fireEvent.click(await screen.findByRole('button', { name: 'Fertige ausblenden' }))
      expect(screen.queryByText('ride.fit')).not.toBeInTheDocument()
      expect(screen.getByText('photo.jpg')).toBeInTheDocument()
    })

    it('lists and cancels photos that wait behind another photo', async () => {
      const first = deferred<unknown>()
      mocks.apiUpload.mockReturnValueOnce(first.promise).mockResolvedValue({ results: [{ status: 'queued' }] })

      const { container } = renderUploadPanel()
      dropFiles(container, ['one.jpg'])
      expect(await screen.findByText('0 von 1 Datei verarbeitet')).toBeInTheDocument()
      dropFiles(container, ['two.jpg', 'three.jpg'])
      fireEvent.click(screen.getByRole('button', { name: 'Upload von two.jpg abbrechen' }))

      first.resolve({ results: [{ filename: 'one.jpg', status: 'queued' }] })
      expect(await screen.findByText('1 abgebrochen')).toBeInTheDocument()
      expect(screen.getByText('two.jpg')).toBeInTheDocument()
      const sent = mocks.apiUpload.mock.calls.flatMap(call =>
        [...(call[1] as FormData).values()].flatMap(value => (value instanceof File ? [value.name] : [])),
      )
      expect(sent).toEqual(['one.jpg', 'three.jpg'])
    })

    it('lets a remounted panel start its own run after an aborted one', async () => {
      const first = deferred<unknown>()
      mocks.apiUpload.mockReturnValueOnce(first.promise)

      const initial = renderUploadPanel()
      dropFiles(initial.container, ['a.fit', 'b.fit'])
      expect(await screen.findByText('0 von 2 Dateien verarbeitet')).toBeInTheDocument()
      initial.unmount()

      const remounted = renderUploadPanel()
      dropFiles(remounted.container, ['c.fit', 'd.fit'])
      expect(await screen.findByText('2 Dateien verarbeitet')).toBeInTheDocument()
      expect(uploadedNames()).toEqual(['a.fit', 'c.fit', 'd.fit'])
    })

    it('does not let an earlier success confirmation timer cut a later one short', async () => {
      vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] })
      try {
        renderHub()
        const fileOf = (name: string) => new File(['x'], name, { type: 'application/octet-stream' })
        const dropOne = async (name: string) => {
          fireEvent.drop(window, { dataTransfer: { files: [fileOf(name)], types: ['Files'] } })
          await act(async () => {
            await vi.advanceTimersByTimeAsync(0)
          })
        }

        await dropOne('a.fit')
        expect(screen.getByText('1 Aktivität importiert')).toBeInTheDocument()

        await act(async () => {
          await vi.advanceTimersByTimeAsync(3000)
        })
        await dropOne('b.fit')
        expect(screen.getByText('1 Aktivität importiert')).toBeInTheDocument()

        // 4.5 s after the first confirmation: its timer would have fired by now.
        await act(async () => {
          await vi.advanceTimersByTimeAsync(1500)
        })
        expect(screen.getByText('1 Aktivität importiert')).toBeInTheDocument()

        await act(async () => {
          await vi.advanceTimersByTimeAsync(3000)
        })
        expect(screen.queryByText('1 Aktivität importiert')).not.toBeInTheDocument()
      } finally {
        vi.useRealTimers()
      }
    })

    it('announces through a single live region that changes only when the batch size changes or ends', async () => {
      const first = deferred<unknown>()
      const second = deferred<unknown>()
      mocks.apiUpload.mockReturnValueOnce(first.promise).mockReturnValueOnce(second.promise)

      const { container } = renderUploadPanel()
      dropFiles(container, ['a.fit', 'b.fit'])
      expect(await screen.findByText('0 von 2 Dateien verarbeitet')).toBeInTheDocument()

      const region = screen.getByRole('status')
      expect(screen.getAllByRole('status')).toHaveLength(1)
      expect(region).toHaveAttribute('aria-live', 'polite')
      expect(region).toHaveTextContent('Upload läuft: 2 Dateien')

      first.resolve({ activity: { id: 'act-a' } })
      expect(await screen.findByText('1 von 2 Dateien verarbeitet')).toBeInTheDocument()
      expect(region).toHaveTextContent('Upload läuft: 2 Dateien')

      dropFiles(container, ['c.fit'])
      expect(await screen.findByText('1 von 3 Dateien verarbeitet')).toBeInTheDocument()
      expect(region).toHaveTextContent('Upload läuft: 3 Dateien')

      mocks.apiUpload.mockResolvedValueOnce({ activity: { id: 'act-c' } })
      second.resolve({ activity: { id: 'act-b' } })
      expect(await screen.findByText('3 Dateien verarbeitet')).toBeInTheDocument()
      expect(region).toHaveTextContent('Upload abgeschlossen: 3 Dateien verarbeitet · 3 importiert')
      expect(screen.getAllByRole('status')).toHaveLength(1)
    })

    it('announces the end of a run that includes photos once and keeps it when finished files are cleared', async () => {
      const media = deferred<unknown>()
      mocks.apiUpload.mockResolvedValueOnce({ activity: { id: 'act-1' } }).mockReturnValueOnce(media.promise)

      const { container } = renderUploadPanel()
      const region = screen.getByRole('status')
      expect(region).toBeEmptyDOMElement()
      dropFiles(container, ['ride.fit', 'one.jpg', 'two.jpg'])
      expect(await screen.findByText('1 von 3 Dateien verarbeitet')).toBeInTheDocument()
      expect(region).toHaveTextContent('Upload läuft: 3 Dateien')

      media.resolve({
        results: [
          { filename: 'one.jpg', status: 'queued' },
          { filename: 'two.jpg', status: 'error', error: 'processing failed' },
        ],
      })
      const clear = await screen.findByRole('button', { name: 'Fertige ausblenden' })
      const finished =
        'Upload abgeschlossen: 3 Dateien verarbeitet · 1 importiert · 1 ohne Aktivität verarbeitet · 1 fehlgeschlagen'
      expect(region).toHaveTextContent(finished)
      fireEvent.click(clear)
      expect(screen.queryByText('ride.fit')).not.toBeInTheDocument()
      expect(region).toHaveTextContent(finished)
      expect(screen.getAllByRole('status')).toEqual([region])
    })

    it('announces the result of a single file and of a failed photo', async () => {
      const { container } = renderUploadPanel()
      const region = screen.getByRole('status')
      dropFiles(container, ['ride.fit'])
      expect(await screen.findByText('1 Aktivität importiert')).toBeInTheDocument()
      expect(region).toHaveTextContent('Upload abgeschlossen: 1 Datei verarbeitet · 1 importiert')

      fireEvent.click(screen.getByRole('button', { name: 'Weitere' }))
      expect(region).toBeEmptyDOMElement()
      mocks.apiUpload.mockRejectedValueOnce(problem(500, ''))
      dropFiles(container, ['photo.jpg'])
      expect(await screen.findByRole('button', { name: 'Erneut versuchen' })).toBeInTheDocument()
      expect(region).toHaveTextContent('Upload abgeschlossen: 1 Datei verarbeitet · 1 fehlgeschlagen')
    })

    it('does not report processed files when only cancelled ones are listed', async () => {
      const first = deferred<unknown>()
      mocks.apiUpload.mockReturnValueOnce(first.promise)

      const { container } = renderUploadPanel()
      dropFiles(container, ['one.jpg'])
      expect(await screen.findByText('0 von 1 Datei verarbeitet')).toBeInTheDocument()
      dropFiles(container, ['two.jpg'])
      fireEvent.click(screen.getByRole('button', { name: 'Upload von two.jpg abbrechen' }))
      first.resolve({ results: [{ filename: 'one.jpg', status: 'queued' }] })

      expect(await screen.findByText('1 abgebrochen')).toBeInTheDocument()
      expect(screen.queryByText(/0 Dateien verarbeitet/)).not.toBeInTheDocument()
    })

    it('moves focus to the next file that can be cancelled', async () => {
      mocks.apiUpload.mockReturnValueOnce(deferred<unknown>().promise)

      const { container } = renderUploadPanel()
      dropFiles(container, ['a.fit', 'b.fit', 'c.fit', 'd.fit'])
      const cancelButton = (name: string) => screen.getByRole('button', { name: `Upload von ${name} abbrechen` })
      const user = userEvent.setup()
      await screen.findByText('0 von 4 Dateien verarbeitet')

      cancelButton('c.fit').focus()
      await user.keyboard('{Enter}')
      expect(cancelButton('d.fit')).toHaveFocus()
      await user.keyboard('{Enter}')
      expect(cancelButton('b.fit')).toHaveFocus()
      await user.keyboard('{Enter}')
      // Nothing is left to cancel, so focus stays in the view.
      expect(document.body).not.toHaveFocus()
      expect(document.activeElement).toContainElement(screen.getByText('a.fit'))
    })

    it('keeps focus in the view when the focused file starts on its own', async () => {
      const first = deferred<unknown>()
      mocks.apiUpload.mockReturnValueOnce(first.promise).mockReturnValueOnce(deferred<unknown>().promise)

      const { container } = renderUploadPanel()
      dropFiles(container, ['a.fit', 'b.fit', 'c.fit'])
      const waiting = await screen.findByRole('button', { name: 'Upload von b.fit abbrechen' })
      waiting.focus()
      first.resolve({ activity: { id: 'act-a' } })
      await waitFor(() => expect(waiting).not.toBeInTheDocument())

      expect(document.body).not.toHaveFocus()
      expect(document.activeElement).toContainElement(screen.getByText('b.fit'))
      expect(screen.getByRole('button', { name: 'Upload von c.fit abbrechen' })).not.toHaveFocus()
    })

    it('lists the outcome of each photo while the batch goes on', async () => {
      const media = deferred<unknown>()
      mocks.apiUpload.mockReturnValueOnce(media.promise).mockReturnValueOnce(deferred<unknown>().promise)

      const { container } = renderUploadPanel()
      dropFiles(container, ['same.jpg', 'same.jpg', 'full.jpg'])
      expect(await screen.findByText('0 von 3 Dateien verarbeitet')).toBeInTheDocument()
      dropFiles(container, ['ride.fit'])
      media.resolve({
        results: [
          { filename: 'same.jpg', status: 'queued' },
          { filename: 'same.jpg', status: 'duplicate' },
          { filename: 'full.jpg', status: 'storage_quota_exceeded' },
        ],
      })

      expect(await screen.findByText('3 von 4 Dateien verarbeitet')).toBeInTheDocument()
      expect(screen.getByText('Verarbeitet (keine Aktivität)')).toBeInTheDocument()
      expect(screen.getByText('Duplikat')).toBeInTheDocument()
      expect(screen.getByText('Fehlgeschlagen')).toBeInTheDocument()
      expect(screen.getByText(/^Speicherkontingent überschritten/)).toBeInTheDocument()
    })

    it('scrolls the file being processed into view without moving focus', async () => {
      const scrolled: Array<string | null> = []
      const original = Element.prototype.scrollIntoView
      Element.prototype.scrollIntoView = vi.fn(function (this: Element, options?: boolean | ScrollIntoViewOptions) {
        expect(options).toEqual({ block: 'nearest' })
        scrolled.push(this.querySelector('[title]')?.getAttribute('title') ?? null)
      })
      try {
        const first = deferred<unknown>()
        const second = deferred<unknown>()
        mocks.apiUpload.mockReturnValueOnce(first.promise).mockReturnValueOnce(second.promise)

        const { container } = renderUploadPanel()
        dropFiles(container, ['a.fit', 'b.fit'])
        expect(await screen.findByText('0 von 2 Dateien verarbeitet')).toBeInTheDocument()
        expect(scrolled).toEqual(['a.fit'])

        first.resolve({ activity: { id: 'act-a' } })
        await waitFor(() => expect(scrolled).toEqual(['a.fit', 'b.fit']))
        second.resolve({ activity: { id: 'act-b' } })
        expect(await screen.findByText('2 Dateien verarbeitet')).toBeInTheDocument()
        expect(document.body).toHaveFocus()
      } finally {
        Element.prototype.scrollIntoView = original
      }
    })

    it('keeps the compact confirmation for a single imported file', async () => {
      const { container } = renderUploadPanel()
      dropFiles(container, ['ride.fit'])

      expect(await screen.findByText('1 Aktivität importiert')).toBeInTheDocument()
    })

    it('keeps activity outcomes visible next to the media result of the same drop', async () => {
      mocks.apiUpload
        .mockResolvedValueOnce({ activity: { id: 'act-1' } })
        .mockResolvedValueOnce({ results: [{ status: 'queued' }] })

      const { container } = renderUploadPanel()
      dropFiles(container, ['ride.fit', 'photo.jpg'])

      expect(await screen.findByText('1 Datei verarbeitet')).toBeInTheDocument()
      expect(screen.getByText('photo.jpg')).toBeInTheDocument()
      expect(screen.getByText('ride.fit')).toBeInTheDocument()
    })
  })
})
