import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter, useLocation, useNavigate } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ToastProvider } from '@/lib/toast'
import { getHotfolderSettings, updateHotfolderSettings } from '@/api/settings'

const userState = vi.hoisted(() => ({ isAdmin: false }))

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => ({
    user: { id: 1, username: 'demo', email: 'demo@example.com', role: userState.isAdmin ? 'admin' : 'user' },
    isAdmin: userState.isAdmin,
  }),
}))

vi.mock('@/hooks/useCapabilities', () => ({
  useCapabilities: () => ({ data: undefined }),
}))

vi.mock('@/lib/globalSportSettings', () => ({
  useGlobalSportSettings: () => ({
    getSportColor: () => '#F97316',
    setSportColor: vi.fn(),
    resetSportColor: vi.fn(),
    customColors: {},
    resetAllColors: vi.fn(),
    hideUnused: false,
    setHideUnused: vi.fn(),
  }),
}))

vi.mock('@/lib/useEnrichmentSettings', () => ({
  useEnrichmentSettings: () => ({
    data: null,
    isLoading: false,
    mutation: { isPending: false, mutate: vi.fn() },
  }),
}))

vi.mock('@/hooks/useMapLayers', () => ({
  useMapLayers: () => ({ layers: [], isLoading: false }),
  useMapLayersMerged: () => ({ base: [], disabled: [], isLoaded: false, userLayersLoaded: false }),
}))

vi.mock('@/api/settings', () => ({
  getHotfolderSettings: vi.fn(async () => ({
    can_edit: true,
    hotfolder_active: false,
    hotfolder_path: '',
    hotfolder_enabled: false,
  })),
  updateHotfolderSettings: vi.fn(async (enabled: boolean) => ({
    can_edit: true,
    hotfolder_active: enabled,
    hotfolder_path: '',
    hotfolder_enabled: enabled,
  })),
  getHeatmapSettings: vi.fn(async () => ({})),
  updateHeatmapSettings: vi.fn(async () => ({})),
}))

vi.mock('@/api/stats', () => ({
  fetchSportTypeStats: vi.fn(async () => []),
}))

vi.mock('@/pages/settings/AdminSettingsTab', () => ({
  default: ({ hideSubTabBar }: { hideSubTabBar?: boolean }) => (
    <div data-testid="admin-tab" data-hide-sub-tab-bar={String(Boolean(hideSubTabBar))}>
      admin panel
    </div>
  ),
}))

vi.mock('@/pages/settings/AccountSettingsTab', () => ({
  default: () => <div>account panel</div>,
}))

vi.mock('@/components/WeatherSettings', () => ({
  WeatherSettings: () => <div>weather settings</div>,
}))

vi.mock('@/components/AutoTitleDisplayPolicySelect', () => ({
  AutoTitleDisplayPolicySelect: () => <div>auto title policy</div>,
}))

vi.mock('@/pages/settings/ValuePlausibilitySettingsSection', () => ({
  ValuePlausibilitySettingsSection: () => <div>value plausibility</div>,
}))

import SettingsPage from './SettingsPage'

function LocationProbe() {
  const location = useLocation()
  return (
    <div data-testid="location" data-pathname={location.pathname}>
      {location.search}
    </div>
  )
}

function BackProbe() {
  const navigate = useNavigate()
  return (
    <button type="button" onClick={() => navigate(-1)}>
      Back probe
    </button>
  )
}

function renderSettings(initialEntry: string, previousEntry?: string) {
  const entries = previousEntry ? [previousEntry, initialEntry] : [initialEntry]
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const view = render(
    <QueryClientProvider client={queryClient}>
      <ToastProvider>
        <MemoryRouter initialEntries={entries}>
          <SettingsPage />
          <LocationProbe />
          <BackProbe />
        </MemoryRouter>
      </ToastProvider>
    </QueryClientProvider>,
  )
  return { ...view, queryClient }
}

describe('SettingsPage sidebar and admin gating', () => {
  beforeEach(() => {
    userState.isAdmin = false
  })

  it.each([false, true])('exposes About as the last personal tab with admin=%s', async isAdmin => {
    userState.isAdmin = isAdmin
    renderSettings('/settings?tab=about')
    const user = userEvent.setup()
    const personal = within(screen.getAllByRole('tablist')[0])
    const about = personal.getAllByRole('tab').at(-1)!
    expect(about).toHaveAccessibleName('Über Skadia')
    expect(about).toHaveAttribute('aria-selected', 'true')
    expect(screen.getByText(/^Web-Version /)).toBeVisible()
    expect(screen.queryByTestId('admin-tab')).not.toBeInTheDocument()

    about.focus()
    await user.keyboard('{ArrowDown}')
    expect(screen.getByTestId('location').textContent?.includes('tab=admin')).toBe(isAdmin)
    await user.selectOptions(screen.getByRole('combobox'), 'about')
    expect(screen.getByTestId('location')).toHaveTextContent('?tab=about')
    expect(screen.getByRole('tabpanel')).toHaveAccessibleName('Über Skadia')
  })

  it('falls back to general settings for non-admins opening ?tab=admin', () => {
    renderSettings('/settings?tab=admin')

    const generalTab = screen.getByRole('tab', { name: 'Allgemein' })
    expect(generalTab).toHaveAttribute('aria-selected', 'true')
    expect(generalTab).toHaveAttribute('tabindex', '0')
    expect(screen.queryByTestId('admin-tab')).not.toBeInTheDocument()
    expect(screen.getByRole('tabpanel')).toHaveAttribute('id', 'settings-panel-general')

    const mobileSelect = screen.getByRole('combobox') as HTMLSelectElement
    expect(mobileSelect.value).toBe('general')
  })

  it('renders separate ARIA-clean tablists for admins and switches admin sections via sidebar and mobile select', async () => {
    const user = userEvent.setup()
    userState.isAdmin = true

    renderSettings('/settings?tab=admin&section=data')

    const tablists = screen.getAllByRole('tablist')
    expect(tablists).toHaveLength(2)
    for (const tablist of tablists) {
      for (const child of Array.from(tablist.children)) {
        expect(child).toHaveAttribute('role', 'tab')
      }
    }

    expect(screen.getByTestId('admin-tab')).toHaveAttribute('data-hide-sub-tab-bar', 'true')
    const adminTablist = tablists[1]
    expect(within(adminTablist).getByRole('tab', { name: 'Geodaten' })).toHaveAttribute('aria-selected', 'true')

    await user.click(within(adminTablist).getByRole('tab', { name: 'Aufgaben' }))
    expect(screen.getByTestId('location')).toHaveTextContent('?tab=admin&section=tasks')

    await user.selectOptions(screen.getByRole('combobox'), 'konto')
    expect(screen.getByTestId('location')).toHaveTextContent('?tab=konto')
    expect(screen.getByText('account panel')).toBeInTheDocument()
  })

  it('moves focus across sidebar groups and replaces history without losing unrelated parameters', async () => {
    const user = userEvent.setup()
    userState.isAdmin = true

    renderSettings('/settings?tab=admin&section=maps&scope=keep', '/before?scope=original')
    const generalTab = screen.getByRole('tab', { name: 'Allgemein' })
    const dataTab = screen.getByRole('tab', { name: 'Geodaten' })
    const layersTab = screen.getByRole('tab', { name: 'Karten-Layer' })
    expect(dataTab).toHaveAttribute('aria-selected', 'true')

    dataTab.focus()
    await user.keyboard('{Home}')
    expect(generalTab).toHaveFocus()
    expect(generalTab).toHaveAttribute('aria-selected', 'true')
    expect(screen.getByTestId('location')).toHaveTextContent('?scope=keep')
    expect(screen.getByRole('link', { name: 'Werkstatt' })).toHaveAttribute('href', '/workshop')

    await user.keyboard('{End}')
    expect(layersTab).toHaveFocus()
    expect(layersTab).toHaveAttribute('aria-selected', 'true')
    expect(screen.getByTestId('location')).toHaveTextContent('?scope=keep&tab=admin&section=layers')

    await user.click(screen.getByRole('button', { name: 'Back probe' }))
    expect(screen.getByTestId('location')).toHaveAttribute('data-pathname', '/before')
    expect(screen.getByTestId('location')).toHaveTextContent('?scope=original')
  })

  it('only loads hotfolder settings on Import and keeps the saved state in the settings cache', async () => {
    const user = userEvent.setup()
    const getSettings = vi.mocked(getHotfolderSettings)
    const updateSettings = vi.mocked(updateHotfolderSettings)
    getSettings.mockClear()
    updateSettings.mockClear()
    const savedSettings = {
      can_edit: true,
      hotfolder_active: false,
      hotfolder_path: '/imports/saved-hotfolder',
      hotfolder_enabled: true,
    }
    updateSettings.mockResolvedValueOnce(savedSettings)

    const { queryClient } = renderSettings('/settings')
    expect(getSettings).not.toHaveBeenCalled()

    await user.click(screen.getByRole('tab', { name: 'Import' }))
    const hotfolder = screen.getByRole('switch', { name: 'Hotfolder aktivieren' })
    await waitFor(() => expect(hotfolder).toBeEnabled())
    expect(getSettings).toHaveBeenCalledTimes(1)
    expect(hotfolder).toHaveAttribute('aria-checked', 'false')

    await user.click(hotfolder)
    expect(updateSettings).toHaveBeenCalledTimes(1)
    expect(updateSettings.mock.calls[0]?.[0]).toBe(true)
    await waitFor(() => expect(hotfolder).toHaveAttribute('aria-checked', 'true'))
    await waitFor(() => expect(queryClient.getQueryData(['hotfolder-settings'])).toEqual(savedSettings))
  })
})
