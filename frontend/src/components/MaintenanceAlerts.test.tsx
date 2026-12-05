import { render, screen } from '@testing-library/react'
import '@testing-library/jest-dom/vitest'
import { describe, it, expect, vi } from 'vitest'
import { MemoryRouter } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import MaintenanceAlerts from './MaintenanceAlerts'
import { fetchMaintenanceAlerts } from '@/api/gear'
import { i18n } from '@/i18n/i18n'

const userPrefs = vi.hoisted(() => ({ locale: 'en', units: 'imperial' as 'metric' | 'imperial' }))

vi.mock('@/api/gear', () => ({
  fetchMaintenanceAlerts: vi.fn(() =>
    Promise.resolve([
      {
        interval_id: 'i1',
        gear_id: 'g1',
        gear_name: 'Prototyp Trail',
        component_id: 'c1',
        component_name: 'Vorderreifen',
        interval_name: 'Tauschen',
        interval_type: 'distance_m',
        is_overdue: false,
        current_value: 450000,
        threshold_value: 500000,
      },
      {
        interval_id: 'i2',
        gear_id: 'g1',
        gear_name: 'Prototyp Trail',
        component_id: 'c2',
        component_name: 'Hinterreifen',
        interval_name: 'Prüfen',
        interval_type: 'moving_time_s',
        is_overdue: true,
        current_value: 43200,
        threshold_value: 36000,
      },
    ]),
  ),
}))

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => userPrefs,
}))

function renderAlerts() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <MaintenanceAlerts />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

describe('MaintenanceAlerts', () => {
  it('groups alerts by gear, links each row to the affected component, and formats metric units', async () => {
    renderAlerts()

    const group = await screen.findByRole('heading', { name: 'Prototyp Trail' })
    const swapLink = screen.getByRole('link', { name: /Vorderreifen.*Tauschen/s })
    const checkLink = screen.getByRole('link', { name: /Hinterreifen.*Prüfen/s })

    expect(fetchMaintenanceAlerts).toHaveBeenCalled()
    expect(group).toBeInTheDocument()
    expect(swapLink).toHaveAttribute('href', '/gear/g1?tab=components&component=c1')
    expect(checkLink).toHaveAttribute('href', '/gear/g1?tab=components&component=c2')
    expect(screen.getByText('Tauschen: 279.6 mi / 310.7 mi')).toBeInTheDocument()
    expect(screen.getByText('Prüfen: 12 h / 10 h')).toBeInTheDocument()
    expect(swapLink).toHaveTextContent('90%')
    expect(checkLink).toHaveTextContent('Überfällig um 2 h')
  })

  it('shows overdue amounts in the selected units and keeps a one-second threshold visible', async () => {
    await i18n.changeLanguage('en')
    const alert = {
      interval_id: 'i3',
      gear_id: 'g1',
      gear_name: 'Test bike',
      component_id: 'c3',
      component_name: 'Test chain',
      interval_name: 'Check chain',
      interval_type: 'elapsed_time_s',
      is_overdue: true,
      current_value: 61,
      threshold_value: 1,
    }
    vi.mocked(fetchMaintenanceAlerts).mockResolvedValueOnce([
      alert,
      {
        ...alert,
        interval_id: 'i4',
        component_name: 'Test tire',
        interval_type: 'distance_m',
        current_value: 3218.688,
        threshold_value: 1609.344,
      },
      { ...alert, interval_id: 'i5', component_name: 'Test brake', current_value: 1 },
    ])
    renderAlerts()

    const chain = await screen.findByRole('link', { name: /Test chain/ })
    expect(chain).toHaveTextContent('1 min / 1 sec')
    expect(chain).toHaveTextContent('Overdue by 1 min')
    expect(screen.getByRole('link', { name: /Test tire/ })).toHaveTextContent('Overdue by 1.0 mi')
    expect(screen.getByRole('link', { name: /Test brake/ })).toHaveTextContent('Maintenance due')
  })

  it('promotes sub-hour times to the next unit when rounding reaches it', async () => {
    await i18n.changeLanguage('en')
    vi.mocked(fetchMaintenanceAlerts).mockResolvedValueOnce([
      {
        interval_id: 'i6',
        gear_id: 'g1',
        gear_name: 'Test bike',
        component_id: 'c6',
        component_name: 'Test cassette',
        interval_name: 'Check cassette',
        interval_type: 'moving_time_s',
        is_overdue: true,
        current_value: 3599,
        threshold_value: 59.96,
      },
    ])
    renderAlerts()

    const cassette = await screen.findByRole('link', { name: /Test cassette/ })
    expect(cassette).toHaveTextContent('1 h / 1 min')
    expect(cassette).toHaveTextContent('Overdue by 59 min')
  })
})
