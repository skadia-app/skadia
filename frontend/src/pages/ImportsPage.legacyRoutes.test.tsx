import '@testing-library/jest-dom/vitest'
import { render, screen } from '@testing-library/react'
import { MemoryRouter, Outlet, useLocation } from 'react-router-dom'
import { describe, expect, it, vi } from 'vitest'
import App from '@/App'
import { ApiError } from '@/api/client'

const { apiClient, addToast } = vi.hoisted(() => ({ apiClient: vi.fn(), addToast: vi.fn() }))
vi.mock('@/api/client', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/client')>()),
  apiClient,
}))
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

describe('legacy import routes', () => {
  it('reports a URL import failure without showing the URL or provider response', async () => {
    apiClient.mockRejectedValueOnce(new ApiError(400, 'private response', { detail: 'network request failed' }))
    renderAppAt('/import/url?url=https%3A%2F%2Fexample.invalid%2Fprivate.fit')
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
