import '@testing-library/jest-dom/vitest'
import { render, screen } from '@testing-library/react'
import { MemoryRouter, Outlet } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import App from '@/App'

const user = vi.hoisted(() => ({ isAdmin: false }))

vi.mock('@/lib/theme', () => ({ ThemeProvider: ({ children }: { children: React.ReactNode }) => children }))
vi.mock('@/lib/accentColor', () => ({ AccentColorProvider: ({ children }: { children: React.ReactNode }) => children }))
vi.mock('@/lib/globalSportSettings', () => ({
  GlobalSportSettingsProvider: ({ children }: { children: React.ReactNode }) => children,
}))
vi.mock('@/lib/toast', () => ({ ToastProvider: ({ children }: { children: React.ReactNode }) => children }))
vi.mock('@/lib/modal', () => ({ ModalProvider: ({ children }: { children: React.ReactNode }) => children }))
vi.mock('@/components/Toast', () => ({ ToastContainer: () => null }))
vi.mock('@/components/Modal', () => ({ ModalContainer: () => null }))
vi.mock('@/components/ErrorBoundary', () => ({ default: ({ children }: { children: React.ReactNode }) => children }))
vi.mock('@/components/AuthGuard', () => ({ default: () => <Outlet /> }))
vi.mock('@/components/MustChangePasswordGuard', () => ({ MustChangePasswordGuard: () => <Outlet /> }))
vi.mock('@/providers/UserProvider', () => ({
  UserProviderLayout: () => <Outlet />,
  useCurrentUserId: () => 'user-1',
  useUser: () => ({ isAdmin: user.isAdmin }),
}))
vi.mock('@/components/Layout', () => ({ default: () => <Outlet /> }))
vi.mock('@/pages/DashboardPage', () => ({ default: () => <div>Dashboard Page</div> }))
vi.mock('@/pages/WorkshopReprocessPage', () => ({ default: () => <div>Reprocess Page</div> }))

function renderAppAt(path: string) {
  return render(
    <MemoryRouter initialEntries={[path]}>
      <App />
    </MemoryRouter>,
  )
}

describe('bulk reprocess route', () => {
  beforeEach(() => {
    user.isAdmin = false
  })

  it('sends non-admins away from a deep link', async () => {
    renderAppAt('/workshop/reprocess')
    expect(await screen.findByText('Dashboard Page')).toBeInTheDocument()
    expect(screen.queryByText('Reprocess Page')).not.toBeInTheDocument()
  })

  it('opens for admins', async () => {
    user.isAdmin = true
    renderAppAt('/workshop/reprocess')
    expect(await screen.findByText('Reprocess Page')).toBeInTheDocument()
  })
})
