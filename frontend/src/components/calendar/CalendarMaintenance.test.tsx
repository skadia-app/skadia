import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, within } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { Notice } from '@/api/workshop'
import CalendarPage from '@/pages/CalendarPage'

const mocks = vi.hoisted(() => ({
  head: vi.fn(),
  pages: vi.fn(),
}))

vi.mock('@/api/workshop', () => ({ useWorkshop: mocks.head, useWorkshopPages: mocks.pages }))
vi.mock('@/api/gear', () => ({ fetchGear: vi.fn(async () => []) }))
vi.mock('@/api/activities', () => ({ fetchActivities: vi.fn(async () => ({ activities: [] })) }))
vi.mock('@/api/stats', () => ({ fetchPMC: vi.fn(async () => []) }))
vi.mock('@/api/health', () => ({
  fetchHealthDailySummary: vi.fn(async () => []),
  fetchHealthSleep: vi.fn(async () => []),
  fetchHealthHRV: vi.fn(async () => []),
}))
vi.mock('@/providers/UserProvider', () => ({
  useUser: () => ({ locale: 'de', units: 'metric' }),
  useAccountToday: () => '2027-03-10',
}))
vi.mock('echarts/core', () => ({ use: vi.fn(), init: vi.fn() }))

const notices: Notice[] = [
  {
    id: 'sealant',
    kind: 'task',
    name: 'Check sealant',
    target: { kind: 'part', id: 'tyre' },
    targetName: 'Rear tyre',
    gearId: 'bike',
    gearName: 'Trail bike',
    state: 'current',
    dueAt: '2027-03-12T00:00:00Z',
  },
  {
    id: 'fork',
    kind: 'task',
    name: 'Fork service',
    target: { kind: 'gear', id: 'bike' },
    gearId: 'bike',
    gearName: 'Trail bike',
    state: 'current',
    dueAt: '2027-03-13T00:00:00Z',
    estimated: true,
  },
  {
    id: 'chain',
    kind: 'task',
    name: 'Wax chain',
    target: { kind: 'gear', id: 'bike' },
    gearId: 'bike',
    gearName: 'Trail bike',
    state: 'overdue',
  },
]

const equipment = [
  { target: { kind: 'gear', id: 'bike' }, name: 'Trail bike', model: 'Model A' },
  { target: { kind: 'gear', id: 'other' }, name: 'Trail bike', model: 'Model B' },
]

function setup({ activated = true, zone = 'UTC', rows = notices } = {}) {
  mocks.head.mockReturnValue({ data: { activated } })
  const read = (...pages: object[]) => ({ data: { pages }, hasNextPage: false, isFetching: false, isError: false })
  // The second piece of equipment of the same name is on a later page.
  const items = read(...equipment.map(item => ({ revision: '1', section: 'items', items: [item] })))
  const board = read({ zone, notices: { counts: {}, matches: rows.length, rows } })
  mocks.pages.mockImplementation((query: { section?: string }) => (query.section === 'items' ? items : board))
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <CalendarPage />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

beforeEach(() => {
  vi.useFakeTimers({ toFake: ['Date'] })
  vi.setSystemTime(new Date('2027-03-10T12:00:00'))
  localStorage.removeItem('skadia-cal-maintenance')
})

afterEach(() => {
  vi.useRealTimers()
  vi.clearAllMocks()
})

describe('CalendarPage maintenance', () => {
  it('shows deadlines, forecasts and due work with links into the workshop', () => {
    setup()
    expect(mocks.pages).toHaveBeenCalledWith(
      { view: 'inventory', section: 'notices', maintenance: 'all', limit: 200 },
      true,
    )
    const deadline = screen.getByRole('link', {
      name: 'Trail bike · Model A · Rear tyre · Check sealant · Feste Frist',
    })
    expect(deadline).toHaveAttribute('href', '/gear/bike?tab=wear&care=tasks&focus=sealant&careFilter=all')
    // The cell itself tells a fixed date from an estimate and shows the whole name of the work.
    expect(within(deadline).getByText('Feste Frist')).toBeInTheDocument()
    expect(within(deadline).getByText('Rear tyre · Check sealant')).not.toHaveClass('truncate')
    const forecast = screen.getByRole('link', { name: /^Trail bike · Model A · Fork service · Voraussichtlich/ })
    expect(forecast.getAttribute('aria-label')).toContain('bei gleichbleibender Nutzung')
    const due = screen.getByRole('link', { name: 'Trail bike · Model A · Wax chain · Überfällig' })
    // Due work sits in today's cell, under the name of its equipment.
    const cell = within(due.closest('td')!)
    expect(cell.getByText('10')).toBeInTheDocument()
    expect(cell.getByText('Trail bike · Model A')).toBeInTheDocument()
    expect(screen.getByText('Prognose bei gleichbleibender Nutzung')).toBeInTheDocument()
  })

  it('hides maintenance behind its toggle and remembers the choice', () => {
    setup()
    const toggle = screen.getByRole('switch', { name: 'Wartung' })
    fireEvent.click(toggle)
    expect(toggle).toHaveAttribute('aria-checked', 'false')
    expect(screen.queryByRole('link', { name: /Wax chain/ })).not.toBeInTheDocument()
    expect(localStorage.getItem('skadia-cal-maintenance')).toBe('false')
    expect(mocks.pages).toHaveBeenLastCalledWith(expect.anything(), false)
  })

  it('opens the whole list of a day that holds more than its cell shows', () => {
    const due = (id: string): Notice => ({ ...notices[2], id, name: `Job ${id}` })
    setup({ rows: ['a', 'b', 'c', 'd', 'e'].map(due) })
    expect(screen.queryByRole('link', { name: /Job e/ })).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: '+2 Wartung' }))
    const dialog = within(screen.getByRole('dialog', { name: 'Wartung · Mittwoch, 10. März' }))
    expect(dialog.getAllByRole('link')).toHaveLength(5)
    expect(dialog.getByRole('link', { name: /Job e/ })).toHaveAttribute('href', expect.stringContaining('focus=e'))
    fireEvent.click(dialog.getByRole('button', { name: 'Schließen' }))
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })

  it('lists due work on the day it is in the workshop zone', () => {
    vi.setSystemTime(new Date('2027-03-10T12:00:00Z'))
    setup({ zone: 'Pacific/Kiritimati' })
    const cell = screen.getByRole('link', { name: /Wax chain/ }).closest('td')!
    expect(within(cell).getByText('11')).toBeInTheDocument()
  })

  it('marks days with maintenance in the year view and lists the work when they are opened', () => {
    const { container } = setup()
    fireEvent.click(screen.getByRole('button', { name: 'Jahr' }))
    const day = (key: string) => container.querySelector<HTMLElement>(`[data-calendar-day="${key}"]`)!
    const deadline = within(day('2027-03-12'))
    expect(deadline.getByTitle('Trail bike · Model A')).toBeInTheDocument()
    fireEvent.click(deadline.getByText('12'))
    expect(deadline.getByRole('button', { name: '×' })).toBeInTheDocument()
    expect(deadline.getByRole('link', { name: /Check sealant/ })).toHaveAttribute(
      'href',
      '/gear/bike?tab=wear&care=tasks&focus=sealant&careFilter=all',
    )
    expect(within(day('2027-03-11')).queryByTitle(/Trail bike/)).not.toBeInTheDocument()
  })

  it('shows nothing for accounts without an active workshop', () => {
    setup({ activated: false })
    expect(screen.queryByRole('switch', { name: 'Wartung' })).not.toBeInTheDocument()
    expect(screen.queryByRole('link', { name: /Wax chain/ })).not.toBeInTheDocument()
    expect(mocks.pages).toHaveBeenLastCalledWith(expect.anything(), false)
  })
})

describe('CalendarPage week navigation', () => {
  it('names how far the arrows move: one full view of eight weeks', () => {
    setup()
    const back = screen.getByRole('button', { name: '8 Wochen zurück' })
    expect(back).toHaveAttribute('title', '8 Wochen zurück')
    expect(screen.getByRole('button', { name: '8 Wochen vor' })).toBeInTheDocument()
  })
})
