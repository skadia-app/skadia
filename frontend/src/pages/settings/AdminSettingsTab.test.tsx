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

function renderAt(search: string) {
  render(
    <MemoryRouter initialEntries={[`/settings${search}`]}>
      <AdminSettingsTab />
      <LocationProbe />
    </MemoryRouter>,
  )
}

describe('AdminSettingsTab', () => {
  it('lists Daten, Aufgaben and Karten-Layer as sub-tabs', () => {
    renderAt('?section=data')
    expect(screen.getByRole('button', { name: 'Daten' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Aufgaben' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Karten-Layer' })).toBeInTheDocument()
    expect(screen.getByText('data sub tab')).toBeInTheDocument()
  })

  it('redirects the former map section to Daten', async () => {
    renderAt('?tab=admin&section=maps')
    expect(screen.getByText('data sub tab')).toBeInTheDocument()
    expect(await screen.findByTestId('location')).toHaveTextContent('?tab=admin&section=data')
  })

  it('shows the map layers sub-tab', () => {
    renderAt('?section=layers')
    expect(screen.getByText('layers sub tab')).toBeInTheDocument()
  })
})
