import '@testing-library/jest-dom/vitest'
import { render, screen } from '@testing-library/react'
import { MemoryRouter, useLocation } from 'react-router-dom'
import { describe, expect, it, vi } from 'vitest'
import AdminSettingsTab from './AdminSettingsTab'

vi.mock('@/pages/admin/AdminUsersPage', () => ({ default: () => <div>users</div> }))
vi.mock('@/pages/settings/AdminSystemTab', () => ({ default: () => <div>system</div> }))
vi.mock('@/pages/settings/AdminSystemStatusTab', () => ({ default: () => <div>status</div> }))
vi.mock('@/components/AdminStorageDashboard', () => ({ default: () => <div>storage</div> }))
vi.mock('@/components/AdminLibrarySettingsTab', () => ({ AdminLibrarySettingsTab: () => <div>library</div> }))
vi.mock('@/pages/settings/AdminDataSubTab', () => ({ default: () => <div>data sub tab</div> }))
vi.mock('@/pages/settings/AdminTasksSubTab', () => ({ default: () => <div>tasks sub tab</div> }))
vi.mock('@/pages/settings/AdminMapLayersSubTab', () => ({ default: () => <div>layers sub tab</div> }))

function LocationProbe() {
  return <div data-testid="location">{useLocation().search}</div>
}

function renderAt(search: string, hideSubTabBar = false) {
  render(
    <MemoryRouter initialEntries={[`/settings${search}`]}>
      <AdminSettingsTab hideSubTabBar={hideSubTabBar} />
      <LocationProbe />
    </MemoryRouter>,
  )
}

describe('AdminSettingsTab', () => {
  it('lists Geodaten, Aufgaben and Karten-Layer as sub-tabs', () => {
    renderAt('?section=data')
    expect(screen.getByRole('button', { name: 'Geodaten' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Aufgaben' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Karten-Layer' })).toBeInTheDocument()
    expect(screen.getByText('data sub tab')).toBeInTheDocument()
  })

  it('redirects the former map section to Daten', async () => {
    renderAt('?tab=admin&section=maps')
    expect(screen.getByText('data sub tab')).toBeInTheDocument()
    expect(await screen.findByTestId('location')).toHaveTextContent('?tab=admin&section=data')
  })

  it('links the audit log from the user administration', () => {
    renderAt('')
    expect(screen.getByRole('link', { name: 'Audit Log' })).toHaveAttribute('href', '/admin/audit-log')
  })

  it('shows the map layers sub-tab', () => {
    renderAt('?section=layers')
    expect(screen.getByText('layers sub tab')).toBeInTheDocument()
  })

  it('hides the horizontal sub-tab bar when hideSubTabBar is true', () => {
    renderAt('?section=data', true)
    expect(screen.queryByRole('button', { name: 'Geodaten' })).not.toBeInTheDocument()
    expect(screen.getByText('data sub tab')).toBeInTheDocument()
  })
})
