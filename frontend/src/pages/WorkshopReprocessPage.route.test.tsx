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
vi.mock('@/lib/toast', () => ({
  ToastProvider: ({ children }: { children: React.ReactNode }) => children,
  useToast: () => ({ addToast: vi.fn() }),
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
  useUser: () => ({ isAdmin: user.isAdmin }),
}))
vi.mock('@/components/Layout', () => ({ default: () => <Outlet /> }))
vi.mock('@/pages/DashboardPage', () => ({ default: () => <div>Dashboard Page</div> }))
vi.mock('@/pages/WorkshopReprocessPage', () => ({ default: () => <div>Reprocess Page</div> }))
vi.mock('@/pages/WorkshopTasksPage', () => ({ default: () => <div>Scheduled Tasks Page</div> }))

function renderAppAt(path: string) {
  return render(
    <MemoryRouter initialEntries={[path]}>
      <App />
    </MemoryRouter>,
  )
}

describe('workshop reprocess and scheduled tasks routes', () => {
  beforeEach(() => {
    user.isAdmin = false
  })

  it('opens the reprocess page for non-admins', async () => {
    renderAppAt('/workshop/reprocess')
    expect(await screen.findByText('Reprocess Page')).toBeInTheDocument()
    expect(screen.queryByText('Dashboard Page')).not.toBeInTheDocument()
  })

  it('opens the reprocess page for admins', async () => {
    user.isAdmin = true
    renderAppAt('/workshop/reprocess')
    expect(await screen.findByText('Reprocess Page')).toBeInTheDocument()
  })

  it('opens the scheduled tasks page for non-admins', async () => {
    renderAppAt('/workshop/tasks')
    expect(await screen.findByText('Scheduled Tasks Page')).toBeInTheDocument()
  })
})
