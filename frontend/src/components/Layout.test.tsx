import '@testing-library/jest-dom/vitest'
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ThemeProvider } from '@/lib/theme'

const userState = vi.hoisted(() => ({ isAdmin: false }))
const capabilitiesState = vi.hoisted(() => ({
  data: { features: { document_ml: { configured: false, available: false } } } as Record<string, unknown>,
}))

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => ({ isAdmin: userState.isAdmin }),
}))

vi.mock('@/hooks/useCapabilities', () => ({
  useCapabilities: () => ({ data: capabilitiesState.data }),
}))

vi.mock('@/components/ActiveJobsIndicator', () => ({ default: () => null }))
vi.mock('@/components/EmailVerifiedBanner', () => ({ EmailVerifiedBanner: () => null }))
vi.mock('@/components/ImportHub', () => ({ default: () => <button type="button">Import</button> }))
vi.mock('@/components/health/HealthEntryDialog', () => ({
  default: ({ onClose }: { onClose: () => void }) => (
    <div role="dialog">
      <button type="button" onClick={onClose}>
        Fertig
      </button>
    </div>
  ),
}))
vi.mock('@/components/NotificationCenter', () => ({ default: () => null }))
vi.mock('@/components/UserMenu', () => ({ default: () => <button type="button">User</button> }))

import Layout from './Layout'

function renderLayout(initialEntry = '/dashboard') {
  return render(
    <ThemeProvider>
      <MemoryRouter initialEntries={[initialEntry]}>
        <Routes>
          <Route element={<Layout />}>
            <Route path="*" element={<div>page</div>} />
          </Route>
        </Routes>
      </MemoryRouter>
    </ThemeProvider>,
  )
}

describe('Layout navigation', () => {
  beforeEach(() => {
    userState.isAdmin = false
    capabilitiesState.data = { features: { document_ml: { configured: false, available: false } } }
  })

  it('hides document review when document_ml is unavailable and shows it when available', async () => {
    const user = userEvent.setup()
    const { unmount } = renderLayout('/dashboard')

    await user.click(screen.getByRole('button', { name: 'Werkstatt' }))
    expect(screen.queryByRole('menuitem', { name: 'Dokument-Überprüfung' })).not.toBeInTheDocument()
    unmount()

    capabilitiesState.data = { features: { document_ml: { configured: true, available: true } } }
    renderLayout('/dashboard')

    await user.click(screen.getByRole('button', { name: 'Werkstatt' }))
    expect(screen.getByRole('menuitem', { name: 'Dokument-Überprüfung' })).toBeInTheDocument()
  })

  it('marks only Settings or only Administration active based on the tab query param', async () => {
    const user = userEvent.setup()
    userState.isAdmin = true

    const { unmount } = renderLayout('/settings')
    await user.click(screen.getByRole('button', { name: 'Werkstatt' }))
    expect(screen.getByRole('menuitem', { name: 'Einstellungen' })).toHaveAttribute('aria-current', 'page')
    expect(screen.getByRole('menuitem', { name: 'Administration' })).not.toHaveAttribute('aria-current')
    unmount()

    renderLayout('/settings?tab=admin&section=data')
    await user.click(screen.getByRole('button', { name: 'Werkstatt' }))
    expect(screen.getByRole('menuitem', { name: 'Einstellungen' })).not.toHaveAttribute('aria-current')
    expect(screen.getByRole('menuitem', { name: 'Administration' })).toHaveAttribute('aria-current', 'page')
  })

  it('omits Administration from workshop and mobile menus for non-admins', async () => {
    const user = userEvent.setup()
    userState.isAdmin = false

    renderLayout('/dashboard')
    await user.click(screen.getByRole('button', { name: 'Menü öffnen' }))
    expect(screen.getByRole('menuitem', { name: 'Einstellungen' })).toBeInTheDocument()
    expect(screen.queryByRole('menuitem', { name: 'Administration' })).not.toBeInTheDocument()
  })

  it('keeps the navigation when a page cannot be drawn and draws the next one', async () => {
    const user = userEvent.setup()
    vi.spyOn(console, 'error').mockImplementation(() => {})
    function BrokenPage(): never {
      throw new Error('internal detail')
    }
    render(
      <ThemeProvider>
        <MemoryRouter initialEntries={['/calendar']}>
          <Routes>
            <Route element={<Layout />}>
              <Route path="/calendar" element={<BrokenPage />} />
              <Route path="*" element={<div>page</div>} />
            </Route>
          </Routes>
        </MemoryRouter>
      </ThemeProvider>,
    )

    expect(screen.getByRole('alert')).toHaveTextContent('Fehler beim Laden dieser Ansicht')
    expect(screen.queryByText(/internal detail/)).not.toBeInTheDocument()

    await user.click(screen.getByRole('link', { name: 'skadia' }))
    expect(screen.getByText('page')).toBeInTheDocument()
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
    vi.mocked(console.error).mockRestore()
  })

  it('opens the measurement dialog outside of the header', async () => {
    const user = userEvent.setup()
    renderLayout('/dashboard')
    await user.click(screen.getByRole('button', { name: 'Messwerte eintragen' }))
    expect(screen.getByRole('banner')).not.toContainElement(screen.getByRole('dialog'))
    await user.click(screen.getByRole('button', { name: 'Fertig' }))
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })

  it('opens on mouse hover without stealing focus and stays open on immediate click', async () => {
    const user = userEvent.setup()
    renderLayout('/dashboard')

    const importBtn = screen.getByRole('button', { name: 'Import' })
    importBtn.focus()
    expect(document.activeElement).toBe(importBtn)

    const workshopBtn = screen.getByRole('button', { name: 'Werkstatt' })
    await user.hover(workshopBtn)
    expect(screen.getByRole('menu', { name: 'Werkstatt' })).toBeInTheDocument()
    expect(document.activeElement).toBe(importBtn)

    await user.click(workshopBtn)
    expect(screen.getByRole('menu', { name: 'Werkstatt' })).toBeInTheDocument()
  })
})
