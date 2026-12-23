import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import type { ReactNode } from 'react'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '@/api/client'
import type { Activity, ActivityGearAssignment } from '@/api/types'
import { i18n } from '@/i18n/i18n'
import ActivityGearSection from './ActivityGearSection'

const addActivityGearAssignment = vi.fn()
const fetchActivity = vi.fn()
const removeActivityGearAssignment = vi.fn()
const fetchGear = vi.fn()

vi.mock('@/api/activities', () => ({
  addActivityGearAssignment: (...args: unknown[]) => addActivityGearAssignment(...args),
  fetchActivity: (...args: unknown[]) => fetchActivity(...args),
  removeActivityGearAssignment: (...args: unknown[]) => removeActivityGearAssignment(...args),
}))

vi.mock('@/api/gear', () => ({
  fetchGear: (...args: unknown[]) => fetchGear(...args),
}))

function wrapper(queryClient: QueryClient) {
  return ({ children }: { children: ReactNode }) => (
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
    </MemoryRouter>
  )
}

function renderSection() {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  return {
    queryClient,
    user: userEvent.setup(),
    ...render(<ActivityGearSection activityId="activity-1" assignments={[]} />, { wrapper: wrapper(queryClient) }),
  }
}

describe('ActivityGearSection', () => {
  beforeEach(async () => {
    await i18n.changeLanguage('de')
    vi.clearAllMocks()
    fetchGear.mockResolvedValue([
      { id: 'gear-1', name: 'Prototyp Trail 2020', type: 'bike.mtb.enduro', is_retired: false },
    ])
    fetchActivity.mockResolvedValue({ id: 'activity-1', gear_assignments: [] } as unknown as Activity)
  })

  it('links assigned gear to its equipment as it was at the start of the activity', () => {
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const assignment = {
      id: 'assignment-1',
      gear_id: 'gear-1',
      gear_name: 'Prototyp Trail 2020',
      gear_type: 'bike.mtb.enduro',
      role_key: 'bike',
      role_label: '',
    }
    render(<ActivityGearSection activityId="activity-1" assignments={[assignment]} />, {
      wrapper: wrapper(queryClient),
    })
    expect(screen.getByRole('link', { name: 'Prototyp Trail 2020' })).toHaveAttribute(
      'href',
      '/gear/gear-1?activity=activity-1',
    )
  })

  it('tells equipment of the same name apart, assigned or on offer', async () => {
    const pair = (id: string, purchased_at: string) => ({
      id,
      name: 'Laufschuh Zwilling',
      type: 'shoes.running',
      is_retired: false,
      purchased_at,
    })
    fetchGear.mockResolvedValue([pair('one', '2026-03-01'), pair('two', '2026-05-01')])
    const assignment = {
      id: 'assignment-1',
      gear_id: 'one',
      gear_name: 'Laufschuh Zwilling',
      gear_type: 'shoes.running',
      role_key: 'primary',
      role_label: '',
    }
    render(<ActivityGearSection activityId="activity-1" assignments={[assignment]} />, {
      wrapper: wrapper(new QueryClient({ defaultOptions: { queries: { retry: false } } })),
    })
    expect(await screen.findByRole('link', { name: /Laufschuh Zwilling · gekauft/ })).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Ausrüstung hinzufügen' }))
    expect(await screen.findByRole('option', { name: /Laufschuh Zwilling · gekauft/ })).toBeInTheDocument()
  })

  it('surfaces failed assignment mutations instead of silently resetting the selector', async () => {
    addActivityGearAssignment.mockRejectedValue(new ApiError(404, 'not found'))
    const { user } = renderSection()

    await user.click(screen.getByRole('button', { name: 'Ausrüstung hinzufügen' }))
    await user.selectOptions(await screen.findByRole('combobox', { name: 'Ausrüstung wählen' }), 'gear-1')

    expect(addActivityGearAssignment).toHaveBeenCalledWith('activity-1', 'gear-1')
    expect(await screen.findByText('Ausrüstungszuordnung konnte nicht geändert werden.')).toBeInTheDocument()
    expect(
      screen.getByText('Diese Ausrüstung oder Zuordnung gibt es nicht mehr. Lade die Seite neu.'),
    ).toBeInTheDocument()
  })

  it('localizes visible assignment controls and errors in English', async () => {
    await i18n.changeLanguage('en')
    addActivityGearAssignment.mockRejectedValue(new ApiError(404, 'not found'))
    const { user } = renderSection()

    expect(screen.getByText('No gear')).toBeInTheDocument()

    await user.click(screen.getByRole('button', { name: 'Add gear' }))
    await user.selectOptions(await screen.findByRole('combobox', { name: 'Choose gear' }), 'gear-1')

    expect(await screen.findByText('Gear assignment could not be updated.')).toBeInTheDocument()
    expect(screen.getByText('This gear or assignment no longer exists. Reload the page.')).toBeInTheDocument()
    expect(screen.queryByText('Ausrüstungszuordnung konnte nicht geändert werden.')).not.toBeInTheDocument()
  })

  it('refreshes the activity after a successful assignment', async () => {
    addActivityGearAssignment.mockResolvedValue({
      id: 'assignment-1',
      gear_id: 'gear-1',
      gear_name: 'Prototyp Trail 2020',
      gear_type: 'bike.mtb.enduro',
      role_key: 'primary',
      role_label: 'Hauptausrüstung',
    })
    fetchActivity.mockResolvedValue({
      id: 'activity-1',
      gear_assignments: [
        {
          id: 'assignment-1',
          gear_id: 'gear-1',
          gear_name: 'Prototyp Trail 2020',
          gear_type: 'bike.mtb.enduro',
          role_key: 'primary',
          role_label: 'Hauptausrüstung',
        },
      ],
    } as unknown as Activity)
    const { queryClient, user } = renderSection()
    const invalidate = vi.spyOn(queryClient, 'invalidateQueries')

    await user.click(screen.getByRole('button', { name: 'Ausrüstung hinzufügen' }))
    await user.selectOptions(await screen.findByRole('combobox', { name: 'Ausrüstung wählen' }), 'gear-1')

    await waitFor(() => expect(fetchActivity).toHaveBeenCalledWith('activity-1'))
    // The linked equipment page, also at the activity start, shows the new assignment.
    for (const key of ['workshop', 'gear-detail', 'gear-costs', 'maintenance-alerts'])
      await waitFor(() => expect(invalidate).toHaveBeenCalledWith({ queryKey: [key] }))
    expect(queryClient.getQueryData<Activity>(['activity', 'activity-1'])?.gear_assignments?.[0]?.gear_name).toBe(
      'Prototyp Trail 2020',
    )
  })

  it('shows the assignment role in the interface language', async () => {
    await i18n.changeLanguage('en')
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
    render(
      <ActivityGearSection
        activityId="activity-1"
        assignments={[
          {
            id: 'assignment-1',
            gear_id: 'gear-2',
            gear_name: 'Foxtrot Helmet',
            gear_type: 'helmet',
            role_key: 'worn',
            role_label: 'Getragen',
          } as ActivityGearAssignment,
        ]}
      />,
      { wrapper: wrapper(queryClient) },
    )

    expect(screen.getByText('Worn')).toBeInTheDocument()
    expect(screen.queryByText('Getragen')).not.toBeInTheDocument()
  })

  it('offers to make a non-primary bike the primary gear without a dialog', async () => {
    addActivityGearAssignment.mockResolvedValue({ id: 'assignment-2', gear_id: 'bike-b', role_key: 'primary' })
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
    const user = userEvent.setup()
    const assignment = (id: string, gearId: string, name: string, type: string, role: string) =>
      ({
        id,
        gear_id: gearId,
        gear_name: name,
        gear_type: type,
        role_key: role,
        role_label: role,
      }) as ActivityGearAssignment
    render(
      <ActivityGearSection
        activityId="activity-1"
        assignments={[
          assignment('assignment-1', 'bike-a', 'Golf Bike', 'bike.road', 'primary'),
          assignment('assignment-2', 'bike-b', 'Hotel Bike', 'bike.gravel', 'additional'),
          assignment('assignment-3', 'helmet', 'India Helmet', 'helmet', 'worn'),
          assignment('assignment-4', 'bike-c', 'Juliet Bike', 'bike', 'carried'),
          assignment('assignment-5', 'bike-a', 'Golf Bike', 'bike.road', 'carried'),
        ]}
      />,
      { wrapper: wrapper(queryClient) },
    )

    // Any role of a primary-default gear type, unless the same item is already primary.
    expect(screen.queryByRole('button', { name: 'Golf Bike als Hauptausrüstung setzen' })).not.toBeInTheDocument()
    const actions = screen.getAllByRole('button', { name: /als Hauptausrüstung setzen/ })
    expect(actions).toHaveLength(2)
    await user.click(screen.getByRole('button', { name: 'Hotel Bike als Hauptausrüstung setzen' }))

    expect(addActivityGearAssignment).toHaveBeenCalledWith('activity-1', 'bike-b', 'primary')
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    await waitFor(() => expect(fetchActivity).toHaveBeenCalledWith('activity-1'))
  })

  it.each([
    ['workshop_assignment_stored', /war beim Start dieser Aktivität eingelagert/],
    ['workshop_assignment_retired', /war beim Start dieser Aktivität ausgemustert/],
    ['workshop_assignment_new', /war beim Start dieser Aktivität nicht im Einsatz/],
  ])('explains %s and links to the gear instead of suggesting a retry', async (code, text) => {
    addActivityGearAssignment.mockRejectedValueOnce(new ApiError(409, 'Gear was not active', { code }))
    const { user } = renderSection()
    await user.click(screen.getByRole('button', { name: 'Ausrüstung hinzufügen' }))
    await user.selectOptions(await screen.findByRole('combobox'), 'gear-1')
    const alert = await screen.findByRole('alert')
    expect(alert).toHaveTextContent(text)
    expect(alert).not.toHaveTextContent(/erneut/)
    expect(within(alert).getByRole('link', { name: '„Prototyp Trail 2020“ öffnen' })).toHaveAttribute(
      'href',
      '/gear/gear-1',
    )
  })

  it('identifies conflicting usage values without refreshing a rejected change', async () => {
    addActivityGearAssignment.mockRejectedValueOnce(
      new ApiError(409, '', {
        error: 'gear_assignment_conflict',
        details: { gear_id: 'gear-1', field: 'distance_m_override', values: ['20000', '35000'] },
      }),
    )
    const { user } = renderSection()
    await user.click(screen.getByRole('button', { name: 'Ausrüstung hinzufügen' }))
    await user.selectOptions(await screen.findByRole('combobox'), 'gear-1')
    expect(await screen.findByRole('alert')).toHaveTextContent(/Prototyp Trail 2020.*Distanz.*20000.*35000/)
    expect(fetchActivity).not.toHaveBeenCalled()
  })

  it('lists gear for the activity sport first, then gear without a sport, then other gear', async () => {
    fetchGear.mockResolvedValue(mixedGear)
    const user = userEvent.setup()
    renderForRide()

    await user.click(screen.getByRole('button', { name: 'Ausrüstung hinzufügen' }))
    const picker = await screen.findByRole('combobox', { name: 'Ausrüstung wählen' })
    const matching = await within(picker).findByRole('group', { name: 'Für Radfahren' })
    const unrestricted = within(picker).getByRole('group', { name: 'Ohne Sportart' })
    const other = within(picker).getByRole('group', { name: 'Weitere Ausrüstung' })
    const values = (group: HTMLElement) =>
      within(group)
        .getAllByRole('option')
        .map(option => (option as HTMLOptionElement).value)
    expect(values(matching)).toEqual(['bike', 'gravel-shoes'])
    expect(values(unrestricted)).toEqual(['bottle'])
    expect(values(other)).toEqual(['running-shoes', 'skis'])
    expect(
      within(picker)
        .getAllByRole('group')
        .map(group => group.getAttribute('label')),
    ).toEqual(['Für Radfahren', 'Ohne Sportart', 'Weitere Ausrüstung'])
  })

  it('adds gear from the other group without an extra step', async () => {
    fetchGear.mockResolvedValue(mixedGear)
    addActivityGearAssignment.mockResolvedValue({ id: 'assignment-1', gear_id: 'running-shoes' })
    const user = userEvent.setup()
    renderForRide()

    await user.click(screen.getByRole('button', { name: 'Ausrüstung hinzufügen' }))
    const picker = await screen.findByRole('combobox', { name: 'Ausrüstung wählen' })
    await within(picker).findByRole('group', { name: 'Weitere Ausrüstung' })
    await user.selectOptions(picker, 'running-shoes')

    expect(addActivityGearAssignment).toHaveBeenCalledWith('activity-1', 'running-shoes')
  })

  it('shows one flat list when every item suits the sport', async () => {
    fetchGear.mockResolvedValue(mixedGear.filter(gear => gear.id === 'bike' || gear.id === 'gravel-shoes'))
    const user = userEvent.setup()
    renderForRide()

    await user.click(screen.getByRole('button', { name: 'Ausrüstung hinzufügen' }))
    const picker = await screen.findByRole('combobox', { name: 'Ausrüstung wählen' })
    await waitFor(() => expect(within(picker).getAllByRole('option')).toHaveLength(3))
    expect(within(picker).queryByRole('group')).not.toBeInTheDocument()
  })
})

// Running shoes and skis are stored without predicates, as forms and imports
// do; the API derives their type defaults as effective predicates.
const mixedGear = [
  {
    id: 'bike',
    name: 'Alpha Bike',
    type: 'bike.road',
    is_retired: false,
    applicable_sport_predicates: [{ sport_type: 'cycling', sub_type: 'road' }],
    effective_sport_predicates: [{ sport_type: 'cycling', sub_type: 'road' }],
  },
  {
    id: 'gravel-shoes',
    name: 'Bravo Clip Shoes',
    type: 'shoes.cycling.gravel',
    is_retired: false,
    applicable_sport_predicates: [{ sport_type: 'cycling', sub_type: 'gravel_cycling' }],
    effective_sport_predicates: [{ sport_type: 'cycling', sub_type: 'gravel_cycling' }],
  },
  {
    id: 'running-shoes',
    name: 'Charlie Runners',
    type: 'shoes.running',
    is_retired: false,
    applicable_sport_predicates: [],
    effective_sport_predicates: [{ sport_type: 'running' }],
  },
  {
    id: 'skis',
    name: 'Delta Skis',
    type: 'ski',
    is_retired: false,
    applicable_sport_predicates: [],
    effective_sport_predicates: [{ sport_type: 'alpine_skiing' }],
  },
  {
    id: 'bottle',
    name: 'Echo Bottle',
    type: 'other',
    is_retired: false,
    applicable_sport_predicates: [],
    effective_sport_predicates: [],
  },
]

function renderForRide() {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  return render(<ActivityGearSection activityId="activity-1" assignments={[]} sportType="cycling" />, {
    wrapper: wrapper(queryClient),
  })
}
