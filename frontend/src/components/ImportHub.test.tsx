import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import '@/i18n/i18n'
import ImportHub, { getImportHubAcceptAttr, ImportUploadPanel, isIOSPlatform } from './ImportHub'

const mocks = vi.hoisted(() => ({
  fetchImportQueueCount: vi.fn<() => Promise<number>>(),
  getShadowFSSettings: vi.fn<() => Promise<{ hotfolder_enabled: boolean }>>(),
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
  getShadowFSSettings: mocks.getShadowFSSettings,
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
  return render(
    <QueryClientProvider client={client}>
      <ImportUploadPanel onGoToQueue={vi.fn()} onNavigate={vi.fn()} />
    </QueryClientProvider>,
  )
}

describe('ImportHub', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    mocks.fetchImportQueueCount.mockResolvedValue(0)
    mocks.getShadowFSSettings.mockResolvedValue({ hotfolder_enabled: false })
    mocks.apiUpload.mockResolvedValue({ status: 'created', activity_id: 'act-1' })
  })

  it('navigates importer shortcuts to the central imports page', async () => {
    const user = userEvent.setup()
    renderHub('/dashboard')

    await user.click(screen.getByRole('button', { name: 'Import-Hub öffnen' }))
    await user.click(await screen.findByRole('button', { name: /Garmin Connect/i }))

    expect(screen.getByTestId('location')).toHaveTextContent('/imports?source=garmin')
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

    expect(await screen.findByText(/Nicht unterstütztes Dateiformat: export\.zip/)).toBeInTheDocument()
    expect(mocks.apiUpload).not.toHaveBeenCalled()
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
})
