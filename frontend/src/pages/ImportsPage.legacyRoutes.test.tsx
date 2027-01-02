import '@testing-library/jest-dom/vitest'
import { act, fireEvent, render, screen } from '@testing-library/react'
import { StrictMode } from 'react'
import { Link, MemoryRouter, Outlet, useLocation } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import App from '@/App'
import { ApiError } from '@/api/client'

const { apiClient, addToast } = vi.hoisted(() => ({ apiClient: vi.fn(), addToast: vi.fn() }))
vi.mock('@/api/client', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/client')>()),
  apiClient,
}))
vi.mock('@/pages/ActivityDetailPage', () => ({ default: () => <div>Activity</div> }))
vi.mock('@/pages/DashboardPage', () => ({ default: () => <div>Dashboard</div> }))

vi.mock('@/lib/theme', () => ({ ThemeProvider: ({ children }: { children: React.ReactNode }) => children }))
vi.mock('@/lib/accentColor', () => ({ AccentColorProvider: ({ children }: { children: React.ReactNode }) => children }))
vi.mock('@/lib/globalSportSettings', () => ({
  GlobalSportSettingsProvider: ({ children }: { children: React.ReactNode }) => children,
}))
vi.mock('@/lib/toast', () => ({
  useToast: () => ({ addToast }),
  ToastProvider: ({ children }: { children: React.ReactNode }) => children,
}))
vi.mock('@/lib/modal', () => ({ ModalProvider: ({ children }: { children: React.ReactNode }) => children }))
vi.mock('@/components/dictation/DictationProvider', () => ({
  DictationProvider: ({ children }: { children: React.ReactNode }) => children,
}))
vi.mock('@/components/Toast', () => ({ ToastContainer: () => null }))
vi.mock('@/components/Modal', () => ({ ModalContainer: () => null }))
vi.mock('@/components/ErrorBoundary', () => ({ default: ({ children }: { children: React.ReactNode }) => children }))
vi.mock('@/components/AuthGuard', () => ({ default: () => <Outlet /> }))
vi.mock('@/components/MustChangePasswordGuard', () => ({ MustChangePasswordGuard: () => <Outlet /> }))
vi.mock('@/providers/UserProvider', () => ({
  UserProviderLayout: () => <Outlet />,
  useCurrentUserId: () => 'user-1',
}))
vi.mock('@/components/Layout', () => ({ default: () => <Outlet /> }))
vi.mock('@/components/AdminGuard', () => ({ AdminGuard: () => <Outlet /> }))
vi.mock('@/pages/ImportPage', () => ({ default: () => <div>Legacy Import Page</div> }))
vi.mock('@/pages/ImportQueuePage', () => ({ default: () => <div>Legacy Import Queue Page</div> }))
vi.mock('@/pages/ImportsPage', () => ({
  default: () => {
    const location = useLocation()
    return <div>Imports Page: {location.pathname + location.search}</div>
  },
}))

function renderAppAt(path: string) {
  return render(
    <MemoryRouter initialEntries={[path]}>
      <App />
    </MemoryRouter>,
  )
}

const source = 'https://example.invalid/private?part=a+b&other=%2F#private'
const importPath = '/import/url?' + new URLSearchParams({ url: source })
const confirmImport = () => screen.getByRole('button', { name: 'Importieren' })

describe('legacy import routes', () => {
  beforeEach(() => {
    apiClient.mockReset()
    addToast.mockClear()
  })

  it('waits for confirmation across renders and leaves without importing on cancel', async () => {
    apiClient.mockResolvedValue({})
    const app = () => (
      <StrictMode>
        <MemoryRouter initialEntries={[importPath]}>
          <App />
        </MemoryRouter>
      </StrictMode>
    )
    const view = render(app())
    view.rerender(app())
    expect(apiClient).not.toHaveBeenCalled()
    expect(screen.getByRole('dialog')).toHaveTextContent('https://example.invalid')
    expect(screen.getByRole('dialog')).not.toHaveTextContent('private')
    fireEvent.click(screen.getByRole('button', { name: 'Abbrechen' }))
    await screen.findByText('Dashboard')
    expect(addToast).not.toHaveBeenCalled()
    expect(apiClient).not.toHaveBeenCalled()
  })

  it('imports only the confirmed URL once and ignores stale results after navigation', async () => {
    let finishFirst!: () => void
    const first = new Promise<void>(resolve => {
      finishFirst = resolve
    })
    apiClient.mockReturnValueOnce(first).mockResolvedValueOnce({ activity: { id: 'test' } })
    const next = 'https://example.invalid/next'
    render(
      <MemoryRouter initialEntries={[importPath]}>
        <Link to={'/import/url?' + new URLSearchParams({ url: next })}>Next</Link>
        <App />
      </MemoryRouter>,
    )
    fireEvent.click(confirmImport())
    const pending = screen.getByRole('button', { name: 'Datei wird importiert …' })
    expect(pending).toBeDisabled()
    fireEvent.click(pending)
    expect(apiClient).toHaveBeenCalledWith(
      '/import/from-url',
      expect.objectContaining({ method: 'POST', body: { url: source } }),
    )
    fireEvent.click(screen.getByText('Next'))
    await act(async () => finishFirst())
    expect(apiClient).toHaveBeenCalledTimes(1)
    fireEvent.click(confirmImport())
    await screen.findByText('Activity')
    expect(apiClient).toHaveBeenCalledTimes(2)
    expect(apiClient).toHaveBeenLastCalledWith(
      '/import/from-url',
      expect.objectContaining({ method: 'POST', body: { url: next } }),
    )
  })

  it.each([
    '',
    '?url=',
    '?url=file:///private',
    '?url=https://example.invalid/%25zz',
    '?url=https://example.invalid/%00',
    '?url=https://example.invalid&url=https://example.invalid',
  ])('leaves invalid or ambiguous links without importing (%s)', async search => {
    renderAppAt('/import/url' + search)
    await screen.findByText('Dashboard')
    expect(addToast).toHaveBeenCalledTimes(1)
    expect(addToast).toHaveBeenCalledWith({ type: 'error', title: 'Ungültiger Importlink', duration: 0 })
    expect(apiClient).not.toHaveBeenCalled()
  })

  it('reports a URL import failure without showing the URL or provider response', async () => {
    apiClient.mockRejectedValueOnce(new ApiError(400, 'private response', { detail: 'network request failed' }))
    renderAppAt(importPath)
    fireEvent.click(confirmImport())
    await screen.findByText('Dashboard')
    expect(addToast).toHaveBeenCalledWith({
      type: 'error',
      title: 'Import fehlgeschlagen',
      message: 'Netzwerkanfrage fehlgeschlagen',
      duration: 0,
    })
  })

  it.each([
    ['/settings/import?tab=garmin', '/imports?source=garmin'],
    ['/settings/import?tab=strava', '/imports?source=strava'],
    ['/settings/import?tab=komoot', '/imports?source=komoot'],
    ['/settings/import?tab=queue', '/imports?view=review'],
    ['/queue', '/imports?view=review'],
    ['/workshop/import-queue', '/imports?view=review'],
    ['/settings/import', '/imports?view=import'],
  ])('redirects %s to %s', async (from, to) => {
    renderAppAt(from)

    expect(await screen.findByText(`Imports Page: ${to}`)).toBeInTheDocument()
  })
})
