import { render, screen, waitFor } from '@testing-library/react'
import '@testing-library/jest-dom/vitest'
import { beforeEach, describe, it, expect, vi } from 'vitest'
import { MemoryRouter } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import MaintenanceAlerts from './MaintenanceAlerts'
import { fetchMaintenanceAlerts } from '@/api/gear'
import { i18n } from '@/i18n/i18n'
import type { GearCategoryScope } from '@/lib/gearSchemaTypes'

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

function renderAlerts(scope?: GearCategoryScope) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const view = render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <MaintenanceAlerts scope={scope} />
      </MemoryRouter>
    </QueryClientProvider>,
  )
  return { ...view, client }
}

describe('MaintenanceAlerts', () => {
  beforeEach(() => {
    vi.clearAllMocks()
  })

  it('asks to clarify a value from earlier records instead of calling it due', async () => {
    vi.mocked(fetchMaintenanceAlerts).mockResolvedValueOnce([
      {
        interval_id: 'i3',
        gear_id: 'g2',
        gear_name: 'Tourenrad',
        component_id: 'c3',
        component_name: 'Kette',
        interval_name: 'Tauschen',
        interval_type: 'distance_m',
        is_overdue: false,
        current_value: 620000,
        threshold_value: 500000,
        unconfirmed: true,
      },
    ])
    renderAlerts()
    expect(await screen.findByRole('link', { name: /Kette/ })).toHaveTextContent('Stand klären')
    expect(screen.queryByText('Bald fällig')).toBeNull()
  })

  it('names the stock for parts without equipment and links to them there', async () => {
    await i18n.changeLanguage('de')
    vi.mocked(fetchMaintenanceAlerts).mockResolvedValueOnce([
      {
        interval_id: 'i4',
        gear_id: '',
        gear_name: '',
        component_id: 'c4',
        component_name: 'Kette',
        interval_name: 'Wachsen',
        interval_type: 'distance_m',
        is_overdue: true,
        current_value: 620000,
        threshold_value: 500000,
      },
    ])
    renderAlerts()
    expect(await screen.findByRole('heading', { name: 'Im Lager' })).toBeInTheDocument()
    expect(screen.getByRole('link', { name: /Kette/ })).toHaveAttribute('href', '/gear?tab=inventory&component=c4')
  })

  it('names work on the equipment itself, its date or unit, and links to its maintenance plan', async () => {
    await i18n.changeLanguage('de')
    userPrefs.locale = 'de'
    const alert = {
      interval_id: 'yearly',
      gear_id: 'g1',
      gear_name: 'Tourenrad',
      component_id: '',
      component_name: '',
      interval_name: 'Jahresservice',
      interval_type: 'deadline',
      is_overdue: true,
      current_value: 0,
      threshold_value: 0,
      due_on: '2026-05-12',
    }
    vi.mocked(fetchMaintenanceAlerts).mockResolvedValueOnce([
      alert,
      { ...alert, interval_id: 'soon', interval_name: 'Lagerservice', is_overdue: false, due_on: '2026-08-01' },
      {
        ...alert,
        interval_id: 'pads',
        interval_name: 'Belagstärke',
        interval_type: 'pad_thickness',
        current_value: 0.8,
        threshold_value: 1,
        due_on: undefined,
        unit: 'mm',
      },
    ])
    try {
      renderAlerts()
      const yearly = await screen.findByRole('link', { name: /Jahresservice/ })
      expect(yearly).toHaveTextContent('TourenradJahresservice: 12.05.2026Wartung fällig')
      expect(yearly).toHaveAttribute('href', '/gear/g1?tab=wear&care=tasks&focus=yearly&careFilter=all')
      const soon = screen.getByRole('link', { name: /Lagerservice/ })
      expect(soon).toHaveTextContent('01.08.2026Bald fällig')
      const pads = screen.getByRole('link', { name: /Belagstärke/ })
      expect(pads).toHaveTextContent('Belagstärke: 0,8 mm / 1 mmVerschleißgrenze erreicht')
      expect(pads).toHaveAttribute('href', '/gear/g1?tab=wear&care=measurements&focus=pads&careFilter=all')
    } finally {
      userPrefs.locale = 'en'
    }
  })

  it('groups alerts by gear, links each row to the affected component, and formats metric units', async () => {
    renderAlerts()

    const group = await screen.findByRole('heading', { name: 'Prototyp Trail' })
    const swapLink = screen.getByRole('link', { name: /Vorderreifen.*Tauschen/s })
    const checkLink = screen.getByRole('link', { name: /Hinterreifen.*Prüfen/s })

    expect(fetchMaintenanceAlerts).toHaveBeenCalledWith(undefined)
    expect(group).toBeInTheDocument()
    expect(swapLink).toHaveAttribute('href', '/gear/g1?tab=components&component=c1')
    expect(checkLink).toHaveAttribute('href', '/gear/g1?tab=components&component=c2')
    expect(screen.getByText('Tauschen: 279.6 mi / 310.7 mi')).toBeInTheDocument()
    expect(screen.getByText('Prüfen: 12 hr / 10 hr')).toBeInTheDocument()
    expect(swapLink).toHaveTextContent('90%')
    expect(checkLink).toHaveTextContent('2 hr überfällig')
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
    expect(cassette).toHaveTextContent('1 hr / 1 min')
    expect(cassette).toHaveTextContent('Overdue by 59 min')
  })

  it('shows days and hours with the short units of the selected language', async () => {
    await i18n.changeLanguage('de')
    userPrefs.locale = 'de'
    const alert = {
      interval_id: 'i7',
      gear_id: 'g1',
      gear_name: 'Testrad',
      component_id: 'c7',
      component_name: 'Testkette',
      interval_name: 'Kette prüfen',
      interval_type: 'elapsed_days',
      is_overdue: true,
      current_value: 170,
      threshold_value: 120,
    }
    vi.mocked(fetchMaintenanceAlerts).mockResolvedValueOnce([
      alert,
      {
        ...alert,
        interval_id: 'i8',
        component_name: 'Testlager',
        interval_type: 'moving_time_s',
        current_value: 13 * 3600,
        threshold_value: 10 * 3600,
      },
      {
        ...alert,
        interval_id: 'i9',
        component_name: 'Testnabe',
        interval_type: 'moving_time_s',
        is_overdue: false,
        current_value: 90 * 60,
        threshold_value: 10 * 3600,
      },
      {
        ...alert,
        interval_id: 'i10',
        component_name: 'Testkurbel',
        current_value: 120.25,
        threshold_value: 120,
      },
    ])
    try {
      renderAlerts()
      const chain = await screen.findByRole('link', { name: /Testkette/ })
      expect(chain).toHaveTextContent('170 Tg. / 120 Tg.')
      expect(chain).toHaveTextContent('50 Tg. überfällig')
      expect(screen.getByRole('link', { name: /Testlager/ })).toHaveTextContent('13 Std. / 10 Std.')
      // Hours keep a tenth like minutes do: 90 minutes are 1.5 hours, not 2.
      expect(screen.getByRole('link', { name: /Testnabe/ })).toHaveTextContent('1,5 Std. / 10 Std.')
      const crank = screen.getByRole('link', { name: /Testkurbel/ })
      expect(crank).toHaveTextContent('120 Tg. / 120 Tg.')
      expect(crank).toHaveTextContent('6 Std. überfällig')
    } finally {
      userPrefs.locale = 'en'
    }
  })

  it('requests alerts for the given scope and renders them', async () => {
    await i18n.changeLanguage('en')
    vi.mocked(fetchMaintenanceAlerts).mockResolvedValueOnce([
      {
        interval_id: 'i-shoe',
        gear_id: 'shoe-1',
        gear_name: 'Running Shoe',
        component_id: 'c-sole',
        component_name: 'Outsole',
        interval_name: 'Check',
        interval_type: 'distance_m',
        is_overdue: false,
        current_value: 450000,
        threshold_value: 500000,
      },
    ])

    const { client } = renderAlerts('shoes')

    expect(await screen.findByRole('heading', { name: 'Running Shoe' })).toBeInTheDocument()
    expect(fetchMaintenanceAlerts).toHaveBeenCalledTimes(1)
    expect(fetchMaintenanceAlerts).toHaveBeenCalledWith('shoes')
    expect(screen.getByText('1 entry')).toBeInTheDocument()
    expect(client.getQueryState(['maintenance-alerts', 'shoes'])?.status).toBe('success')
  })

  it('renders nothing after a scoped query resolves with an empty alert list', async () => {
    vi.mocked(fetchMaintenanceAlerts).mockResolvedValueOnce([])
    const { container, client } = renderAlerts('shoes')

    await waitFor(() => {
      expect(client.getQueryState(['maintenance-alerts', 'shoes'])?.status).toBe('success')
    })

    expect(fetchMaintenanceAlerts).toHaveBeenCalledTimes(1)
    expect(fetchMaintenanceAlerts).toHaveBeenCalledWith('shoes')
    expect(container).toBeEmptyDOMElement()
  })

  it('replaces alerts when scope changes and refetches on prefix invalidation', async () => {
    await i18n.changeLanguage('en')
    vi.mocked(fetchMaintenanceAlerts)
      .mockResolvedValueOnce([
        {
          interval_id: 'i-bike',
          gear_id: 'bike-1',
          gear_name: 'Trail Bike',
          component_id: 'c-chain',
          component_name: 'Chain',
          interval_name: 'Replace',
          interval_type: 'distance_m',
          is_overdue: true,
          current_value: 600000,
          threshold_value: 500000,
        },
      ])
      .mockResolvedValueOnce([
        {
          interval_id: 'i-shoe',
          gear_id: 'shoe-1',
          gear_name: 'Running Shoe',
          component_id: 'c-sole',
          component_name: 'Outsole',
          interval_name: 'Check',
          interval_type: 'distance_m',
          is_overdue: false,
          current_value: 450000,
          threshold_value: 500000,
        },
      ])
      .mockResolvedValueOnce([
        {
          interval_id: 'i-shoe-2',
          gear_id: 'shoe-1',
          gear_name: 'Running Shoe Updated',
          component_id: 'c-sole',
          component_name: 'Outsole',
          interval_name: 'Check',
          interval_type: 'distance_m',
          is_overdue: true,
          current_value: 520000,
          threshold_value: 500000,
        },
      ])

    const { rerender, client } = renderAlerts('bike')
    expect(await screen.findByRole('heading', { name: 'Trail Bike' })).toBeInTheDocument()

    rerender(
      <QueryClientProvider client={client}>
        <MemoryRouter>
          <MaintenanceAlerts scope="shoes" />
        </MemoryRouter>
      </QueryClientProvider>,
    )

    expect(await screen.findByRole('heading', { name: 'Running Shoe' })).toBeInTheDocument()
    expect(screen.queryByRole('heading', { name: 'Trail Bike' })).not.toBeInTheDocument()
    expect(fetchMaintenanceAlerts).toHaveBeenNthCalledWith(1, 'bike')
    expect(fetchMaintenanceAlerts).toHaveBeenNthCalledWith(2, 'shoes')

    await client.invalidateQueries({ queryKey: ['maintenance-alerts'] })

    expect(await screen.findByRole('heading', { name: 'Running Shoe Updated' })).toBeInTheDocument()
    expect(fetchMaintenanceAlerts).toHaveBeenNthCalledWith(3, 'shoes')
  })
})
