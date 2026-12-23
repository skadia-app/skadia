import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { createMemoryRouter, MemoryRouter, RouterProvider, useLocation } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { i18n } from '@/i18n/i18n'
import { useWorkshopSelection } from '../selection'
import { useWorkshopLinks } from '../workshopLinks'
import { noticeCounts } from '@/test/noticeCounts'
import { notice, op, row, serviceEvent, workshopResponse, type HomeAccount } from '@/test/workshopHomeFixtures'
import { WorkshopHome } from './WorkshopHome'

const server = vi.hoisted(() => ({ account: undefined as unknown as HomeAccount, paths: [] as string[] }))
vi.mock('@/api/client', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/client')>()),
  apiClient: vi.fn((path: string) => {
    server.paths.push(path)
    if (!path.startsWith('/gear/workshop')) return Promise.reject(new Error(`unexpected request ${path}`))
    return Promise.resolve(workshopResponse(server.account, path))
  }),
}))
vi.mock('@/api/hardware', () => ({ fetchDevices: vi.fn(() => Promise.resolve([{ id: 'd1' }])) }))
vi.mock('@/providers/UserProvider', () => ({
  useCurrentUserId: () => 'owner',
  useUser: () => ({ locale: 'en', units: 'metric' }),
}))

function Home() {
  const links = useWorkshopLinks()
  const selection = useWorkshopSelection('UTC')
  const location = useLocation()
  return (
    <>
      <WorkshopHome links={links} selection={selection} zone="UTC" />
      <output data-testid="location">{location.pathname + location.search}</output>
    </>
  )
}

function renderHome(path = '/gear') {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[path]}>
        <Home />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

const location = () => screen.getByTestId('location').textContent ?? ''
const workshopPaths = () => server.paths.filter(path => path.startsWith('/gear/workshop'))

beforeEach(async () => {
  await i18n.changeLanguage('en')
  server.paths = []
  server.account = {
    activated: true,
    rows: [
      row('gear', 'trail', 'Trail bike'),
      row('gear', 'gravel', 'Gravel bike', { state: 'stored' }),
      row('gear', 'skis', 'Touring skis', { scope: 'winter', typeKey: 'ski' }),
      row('part', 'spare', 'Spare tyre', { state: 'stored', number: 7 }),
      row('part', 'wax', 'Wax kit', { state: 'new', categories: ['winter', 'other'] }),
    ],
    notices: [
      ...Array.from({ length: 22 }, (_, index) => notice(`n${index}`, `Task ${index}`)),
      notice('free', 'Wax base', {
        target: { kind: 'part', id: 'wax' },
        targetName: 'Wax kit',
        gearId: undefined,
        gearName: undefined,
        categories: ['winter', 'other'],
      }),
    ],
    operations: [op('o1', 'create', '2026-01-01T10:00:00Z'), op('o2', 'status', '2026-02-01T10:00:00Z')],
    events: [
      serviceEvent('e2', '2026-02-01T10:00:00Z', { kind: 'gear', id: 'trail' }, { description: 'Brake bleed' }),
      serviceEvent('e1', '2026-01-01T10:00:00Z', { kind: 'part', id: 'spare' }, { description: 'Patched' }),
    ],
  }
})

describe('WorkshopHome', () => {
  it('previews 20 open notices with the full count and links every match', async () => {
    renderHome()
    const panel = await screen.findByRole('region', { name: /Open maintenance/ })
    await within(panel).findByText('· 23')
    expect(within(panel).getAllByRole('listitem')).toHaveLength(20)
    // Phones list open maintenance before the equipment.
    expect(panel.className).toContain('order-first')
    expect(workshopPaths()).toContain('/gear/workshop?view=inventory&section=notices&maintenance=open&limit=20')
    fireEvent.click(within(panel).getByRole('button', { name: 'Show all 23 tasks' }))
    expect(location()).toBe('/gear?tab=maintenance&careFilter=open')
  })

  it('opens a notice at its equipment and keeps a free part in the stock filter', async () => {
    renderHome()
    const panel = await screen.findByRole('region', { name: /Open maintenance/ })
    const first = (await within(panel).findAllByRole('button', { name: /Task 0/ }))[0]
    // On narrow screens the state chip wraps below the title instead of breaking its words.
    expect(first).toHaveClass('flex-wrap')
    expect(within(first).getByText('Task 0').parentElement).toHaveClass('basis-40')
    fireEvent.click(first)
    expect(location()).toBe('/gear/trail?tab=wear&care=tasks&focus=n0&careFilter=all')
  })

  it('finds a free part with two categories under both and counts it once', async () => {
    const { unmount } = renderHome('/gear?type=winter')
    let panel = await screen.findByRole('region', { name: /Open maintenance/ })
    await within(panel).findByText('· 1')
    expect(within(panel).getByText('Wax kit · Wax base')).toBeInTheDocument()
    expect(within(panel).getByText('In storage')).toBeInTheDocument()
    unmount()

    renderHome('/gear?type=other')
    panel = await screen.findByRole('region', { name: /Open maintenance/ })
    await within(panel).findByText('· 1')
    expect(within(panel).getByText('Wax kit · Wax base')).toBeInTheDocument()
    // The account-wide count lists the part once next to the equipment notices.
    expect(workshopResponse(server.account, '/gear/workshop?section=notices').notices?.matches).toBe(23)
  })

  it('filters equipment on the server and keeps the filters in the address', async () => {
    renderHome()
    const equipment = await screen.findByRole('region', { name: /^Gear/ })
    await within(equipment).findByText('Trail bike')
    expect(within(equipment).queryByText('Gravel bike')).not.toBeInTheDocument()
    expect(workshopPaths()).toContain('/gear/workshop?limit=200&view=inventory&kind=gear&section=items&status=active')

    fireEvent.change(within(equipment).getByRole('combobox', { name: 'Filter by status' }), {
      target: { value: 'all' },
    })
    await within(equipment).findByText('Gravel bike')
    fireEvent.change(within(equipment).getByRole('combobox', { name: 'Filter by category' }), {
      target: { value: 'winter' },
    })
    await within(equipment).findByText('Touring skis')
    expect(within(equipment).queryByText('Trail bike')).not.toBeInTheDocument()
    expect(location()).toBe('/gear?status=all&type=winter')

    fireEvent.click(within(equipment).getByRole('button', { name: 'List' }))
    expect(location()).toBe('/gear?status=all&type=winter&layout=list')
    expect(within(equipment).getByText('Touring skis')).toBeInTheDocument()
    expect(within(equipment).getByRole('combobox', { name: 'Filter by category' })).toHaveValue('winter')
  })

  it('shows the search of the address again after going back', async () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const router = createMemoryRouter([{ path: '*', element: <Home /> }], { initialEntries: ['/gear?search=trail'] })
    render(
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>,
    )
    const field = await screen.findByRole('searchbox')
    expect(field).toHaveValue('trail')
    await act(() => router.navigate('/gear'))
    expect(field).toHaveValue('')
    fireEvent.change(field, { target: { value: 'gra' } })
    expect(field).toHaveValue('gra')
    await waitFor(() => expect(location()).toBe('/gear?search=gra'))
    await act(() => router.navigate(-1))
    await waitFor(() => expect(field).toHaveValue('trail'))
    expect(location()).toBe('/gear?search=trail')
  })

  it('narrows the stock down to the chosen category', async () => {
    renderHome('/gear?type=winter')
    const stock = await screen.findByRole('region', { name: /Available in stock/ })
    await within(stock).findByText('Wax kit')
    expect(within(stock).getByText('· 1')).toBeInTheDocument()
    expect(within(stock).queryByText('Spare tyre')).not.toBeInTheDocument()
    fireEvent.click(within(stock).getByRole('button', { name: 'Parts in stock' }))
    expect(location()).toContain('place=available')
  })

  it('shows free stock, the newest entries first and categories without equipment as a second group', async () => {
    const nested = { state: 'stored', free: false, active: false, reminders: true, parentId: 'wheel' } as const
    server.account.rows.push(row('part', 'rotor', 'Rotor on a stored wheel', { today: nested, at: nested }))
    renderHome()
    const stock = await screen.findByRole('region', { name: /Available in stock/ })
    await within(stock).findByText('Spare tyre')
    expect(within(stock).getByText('Wax kit')).toBeInTheDocument()
    expect(within(stock).getByText('· 2')).toBeInTheDocument()
    expect(within(stock).queryByText('Rotor on a stored wheel')).not.toBeInTheDocument()
    fireEvent.click(within(stock).getByRole('button', { name: /Spare tyre/ }))
    expect(location()).toBe('/gear?tab=inventory&component=spare')

    const recent = screen.getByRole('region', { name: /Recently done/ })
    await waitFor(() => expect(within(recent).getAllByRole('listitem')).toHaveLength(2))
    const entries = within(recent).getAllByRole('listitem')
    expect(entries[0]).toHaveTextContent('Brake bleed')
    await within(entries[0]).findByText('Trail bike')
    expect(entries[1]).toHaveTextContent('Patched')
    await within(entries[1]).findByText('Spare tyre · In storage')
    expect(workshopPaths()).toContain('/gear/workshop?view=inventory&section=events&limit=5')
    fireEvent.click(within(entries[1]).getByRole('button'))
    expect(location()).toBe('/gear?tab=maintenance&care=log&focus=e1')
    fireEvent.click(within(recent).getByRole('button', { name: /Full service log/ }))
    expect(location()).toBe('/gear?tab=maintenance&care=log')

    const more = screen.getByRole('region', { name: /More categories/ })
    await within(more).findByText('Shoes')
    expect(within(more).queryByText('Bikes')).not.toBeInTheDocument()
    expect(within(more).getByText('Sensors')).toBeInTheDocument()
  })

  it('lists equipment that needs maintenance first and sets apart equipment that shares a name', async () => {
    server.account.rows = [
      row('gear', 'city-a', 'Commuter', { brand: 'Town', model: 'One' }),
      row('gear', 'city-b', 'Commuter', { brand: 'Town', model: 'Two' }),
      row('gear', 'trail', 'Trail bike', {
        notices: {
          counts: noticeCounts({ open: 1, all: 1, due: 1 }),
          matches: 1,
          first: notice('n-trail', 'Brakes'),
          rows: null,
        },
      }),
    ]
    renderHome()
    const equipment = await screen.findByRole('region', { name: /^Gear/ })
    await within(equipment).findByText('Trail bike')
    const names = within(equipment)
      .getAllByRole('heading', { level: 3 })
      .map(heading => heading.textContent)
    expect(names).toEqual(['Trail bike', 'Commuter', 'Commuter'])
    expect(within(equipment).getByText(/Town One/)).toBeInTheDocument()
    expect(within(equipment).getByText(/Town Two/)).toBeInTheDocument()
  })

  it('welcomes an empty account with its first two steps and no empty lists', async () => {
    const onAddGear = vi.fn()
    const onAddPart = vi.fn()
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    function Empty() {
      const links = useWorkshopLinks()
      const selection = useWorkshopSelection('UTC')
      return (
        <WorkshopHome
          links={links}
          selection={selection}
          zone="UTC"
          empty
          onAddGear={onAddGear}
          onAddPart={onAddPart}
        />
      )
    }
    render(
      <QueryClientProvider client={client}>
        <MemoryRouter>
          <Empty />
        </MemoryRouter>
      </QueryClientProvider>,
    )
    const welcome = screen.getByRole('region', { name: 'Welcome to your gear' })
    expect(welcome.querySelector('p')).toBeNull()
    fireEvent.click(within(welcome).getByRole('button', { name: 'Add your first gear' }))
    fireEvent.click(within(welcome).getByRole('button', { name: 'Add part to stock' }))
    expect(onAddGear).toHaveBeenCalledOnce()
    expect(onAddPart).toHaveBeenCalledOnce()
    expect(screen.queryByRole('searchbox')).toBeNull()
    expect(screen.queryByRole('region', { name: /Open maintenance/ })).toBeNull()
    expect(screen.queryByRole('region', { name: /Available in stock/ })).toBeNull()
    expect(workshopPaths()).toEqual([])
    await screen.findByText('Sensors')
  })
})
