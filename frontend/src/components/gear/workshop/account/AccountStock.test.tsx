import { fireEvent, render, screen, within } from '@testing-library/react'
import { useState } from 'react'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, describe, expect, it, vi } from 'vitest'
import type { WorkshopQuery, WorkshopRow, WorkshopView, CostPosting, WorkshopCostView } from '@/api/workshop'
import { useWorkshopSelection } from '../selection'
import type { PartPlace } from '../partPlace'
import { AccountStock } from './AccountStock'
import { stockPurchaseSummary } from './stockPurchases'

const hooks = vi.hoisted(() => ({ pages: vi.fn(), workshop: vi.fn() }))
vi.mock('@/api/workshop', () => ({ useWorkshopPages: hooks.pages, useWorkshop: hooks.workshop }))
vi.mock('@/providers/UserProvider', () => ({
  useAccountCurrency: () => 'EUR',
  useCurrentUserId: () => 'synthetic-owner',
  useUser: () => ({ locale: 'en', units: 'metric' }),
}))
vi.mock('@/lib/gearSchema', async importOriginal => ({
  ...(await importOriginal<typeof import('@/lib/gearSchema')>()),
  useGearSchema: () => ({
    gearTypes: [],
    componentTypes: [
      { key: 'bike.tire', usage: 'wear', labelDe: 'Reifen', labels: { de: 'Reifen', en: 'Tyre' } },
      {
        key: 'bike.front_tire',
        labelDe: 'Vorderreifen',
        labels: { de: 'Vorderreifen', en: 'Front tyre' },
        parentKey: 'bike.tire',
      },
      { key: 'bike.chain', labelDe: 'Kette', labels: { de: 'Kette', en: 'Chain' } },
    ],
  }),
}))

const now = '2026-03-31T12:00:00Z'

function part(id: string, name: string, typeKey: string): WorkshopRow {
  const location = { state: 'stored', free: true, active: false, reminders: true } as const
  return {
    target: { kind: 'part', id },
    name,
    number: 7,
    typeKey,
    review: 'none',
    today: location,
    at: location,
    totals: {},
    lifetime: {},
  }
}

const spare = part('spare', 'Spare tyre', 'bike.front_tire')

function view(overrides: Partial<WorkshopView> = {}): WorkshopView {
  return {
    revision: '2',
    view: 'inventory',
    activated: true,
    now,
    zone: 'UTC',
    asOf: now,
    range: {},
    mount: 'all',
    section: 'items',
    items: [spare],
    positions: [],
    typeGroups: ['bike.chain', 'bike.tire', 'other'],
    statusCounts: { all: 41, available: 9, mounted: 27, stored: 1, new: 8, retired: 5, unknown: 0 },
    operations: [],
    intervals: [],
    evidence: [],
    proposals: [],
    conflicts: [],
    legacyConflicts: [],
    counts: {
      events: 0,
      points: 0,
      notices: 0,
      items: 1,
      intervals: 0,
      operations: 0,
      evidence: 0,
      proposals: 0,
      conflicts: 0,
      legacyConflicts: 0,
      audit: 0,
    },
    ...overrides,
  }
}

function costs(postings: CostPosting[], issues: WorkshopCostView['issues'] = []): WorkshopCostView {
  return {
    totals: [],
    postings,
    relatedPurchases: [],
    issues,
    receipts: [],
    operations: {},
    receiptOperations: {},
  }
}

const purchase = (id: string, amount: string, extra: Partial<CostPosting> = {}): CostPosting => ({
  id,
  kind: 'purchase',
  state: 'booked',
  storage: true,
  at: '2026-03-02T10:00:00Z',
  amount,
  currency: 'EUR',
  ...extra,
})

afterEach(() => {
  localStorage.clear()
  hooks.pages.mockReset()
  hooks.workshop.mockReset()
})

function Page() {
  const selection = useWorkshopSelection('UTC', new Date(now))
  const [place, setPlace] = useState<PartPlace>('all')
  return (
    <AccountStock
      zone="UTC"
      rows={[spare]}
      selection={selection}
      selectedPartId={null}
      onSelect={vi.fn()}
      place={place}
      onPlaceChange={setPlace}
    />
  )
}

describe('AccountStock', () => {
  it('filters by status and part group on the server and shows the status counts', () => {
    hooks.pages.mockReturnValue({ data: { pages: [view()] }, isSuccess: true, isPending: false })
    hooks.workshop.mockReturnValue({ data: view({ view: 'costs', costs: costs([]) }), isPending: false })
    render(
      <MemoryRouter>
        <Page />
      </MemoryRouter>,
    )
    const requests = () => hooks.pages.mock.calls.map(([query]) => query as WorkshopQuery)
    // The page opens on every part, wherever it is.
    expect(requests().at(-1)).toMatchObject({ view: 'inventory', kind: 'part', status: undefined })
    expect(screen.getByRole('button', { name: 'Alle · 41' })).toHaveAttribute('aria-pressed', 'true')
    // Without any stock purchase there is no purchase summary.
    expect(screen.queryByText(/Lagerkäufe/)).toBeNull()

    // Only an empty "unclear" is left out; the archive is always in sight.
    const chips = screen.getByRole('group', { name: 'Wo die Teile sind' })
    expect(
      within(chips)
        .getAllByRole('button')
        .map(chip => chip.textContent),
    ).toEqual(['Alle · 41', 'Montiert · 27', 'Im Lager · 9', 'Archiv · 5'])
    fireEvent.click(screen.getByRole('button', { name: 'Archiv · 5' }))
    expect(requests().at(-1)).toMatchObject({ status: 'retired' })

    fireEvent.click(screen.getByRole('button', { name: 'Filter' }))
    // Free parts can be narrowed to the ones that were never mounted.
    fireEvent.change(screen.getByRole('combobox', { name: 'Freie Teile' }), { target: { value: 'new' } })
    expect(requests().at(-1)).toMatchObject({ status: 'new' })
    expect(screen.getByRole('button', { name: 'Noch nie montiert · 8' })).toHaveAttribute('aria-pressed', 'true')
    fireEvent.click(screen.getByRole('button', { name: 'Im Lager · 9' }))
    expect(requests().at(-1)).toMatchObject({ status: 'available' })
    const groups = screen.getByRole('combobox', { name: 'Teiletyp' })
    expect([...groups.querySelectorAll('option')].map(option => option.textContent)).toEqual([
      'Alle Teiletypen',
      'Kette',
      'Reifen',
      'Weitere Teile',
    ])
    fireEvent.change(groups, { target: { value: 'bike.tire' } })
    expect(requests().at(-1)).toMatchObject({ status: 'available', typeGroup: 'bike.tire' })
    const usage = screen.getByRole('combobox', { name: 'Verschleiß und Verbrauch' })
    fireEvent.change(usage, { target: { value: 'wear' } })
    expect(screen.getByText(/Spare tyre/)).toBeInTheDocument()
    fireEvent.change(usage, { target: { value: 'consumable' } })
    expect(screen.queryByText(/Spare tyre/)).not.toBeInTheDocument()
  })

  it('filters what was bought new or used apart from where the parts are', () => {
    const used: WorkshopRow = { ...spare, target: { kind: 'part', id: 'used' }, name: 'Used chain', condition: 'used' }
    hooks.pages.mockReturnValue({
      data: { pages: [view({ items: [{ ...spare, condition: 'new' }, used] })] },
      isSuccess: true,
      isPending: false,
    })
    hooks.workshop.mockReturnValue({ data: view({ view: 'costs', costs: costs([]) }), isPending: false })
    render(
      <MemoryRouter>
        <Page />
      </MemoryRouter>,
    )
    fireEvent.click(screen.getByRole('button', { name: 'Filter' }))
    fireEvent.change(screen.getByRole('combobox', { name: 'Kaufzustand' }), { target: { value: 'used' } })
    expect(screen.getByText('Used chain')).toBeInTheDocument()
    expect(screen.queryByText(/Spare tyre/)).toBeNull()
    expect(screen.getByRole('button', { name: 'Alle · 41' })).toHaveAttribute('aria-pressed', 'true')
  })

  it('says why no part is free and leads to all mounted parts', () => {
    const statusCounts = { all: 19, available: 0, mounted: 19, stored: 0, new: 0, retired: 0, unknown: 0 }
    const pages = (items: WorkshopRow[]) => ({
      data: { pages: [view({ statusCounts, items })] },
      isSuccess: true,
      isPending: false,
    })
    const [mounted, free] = [pages([spare]), pages([])]
    hooks.pages.mockImplementation((query: WorkshopQuery) => (query.status === 'available' ? free : mounted))
    hooks.workshop.mockReturnValue({ data: view({ view: 'costs', costs: costs([]) }), isPending: false })
    render(
      <MemoryRouter>
        <Page />
      </MemoryRouter>,
    )
    fireEvent.click(screen.getByRole('button', { name: 'Im Lager · 0' }))
    expect(screen.getByText('Keine freien Teile. 19 Teile sind montiert.')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Alle 19 Teile anzeigen' }))
    expect(screen.getByText(/Spare tyre/)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Alle · 19' })).toHaveAttribute('aria-pressed', 'true')
  })

  it('says how many parts sit in stored assemblies, so that the places add up', () => {
    const statusCounts = { all: 30, available: 7, mounted: 15, stored: 8, new: 1, retired: 6, unknown: 0 }
    hooks.pages.mockReturnValue({
      data: { pages: [view({ statusCounts })] },
      isSuccess: true,
      isPending: false,
    })
    hooks.workshop.mockReturnValue({ data: view({ view: 'costs', costs: costs([]) }), isPending: false })
    render(
      <MemoryRouter>
        <Page />
      </MemoryRouter>,
    )
    expect(screen.getByText('2 Teile stecken in eingelagerten Baugruppen.')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Montiert · 15' }))
    expect(screen.queryByText(/eingelagerten Baugruppen/)).toBeNull()
  })

  it('sums the stock purchases of the range exactly', () => {
    hooks.pages.mockReturnValue({ data: { pages: [view()] }, isSuccess: true, isPending: false })
    hooks.workshop.mockReturnValue({
      data: view({
        view: 'costs',
        costs: costs([
          purchase('a', '0.1', { target: { kind: 'part', id: 'spare' } }),
          purchase('b', '0.2'),
          purchase('gear', '900', { storage: false, payerGearId: 'bike' }),
        ]),
      }),
      isPending: false,
    })
    render(
      <MemoryRouter>
        <Page />
      </MemoryRouter>,
    )
    expect(hooks.workshop.mock.calls.at(-1)?.[0]).toMatchObject({ view: 'costs' })
    const purchases = screen.getByText(/Lagerkäufe · 0,30\s€/).closest('details')!
    expect(within(purchases).getByRole('button', { name: 'Spare tyre #7' })).toBeInTheDocument()
  })

  it('names a purchase whose part is not among the loaded ones', () => {
    hooks.pages.mockReturnValue({ data: { pages: [view()] }, isSuccess: true, isPending: false })
    const report = costs([
      purchase('a', '1', { target: { kind: 'part', id: 'later' } }),
      purchase('b', '2', { target: { kind: 'part', id: 'nameless' } }),
      purchase('c', '3'),
    ])
    hooks.workshop.mockReturnValue({
      data: view({ view: 'costs', costs: { ...report, names: { later: 'Winter tyre' } } }),
      isPending: false,
    })
    render(
      <MemoryRouter>
        <Page />
      </MemoryRouter>,
    )
    const names = within(screen.getByText(/Lagerkäufe ·/).closest('details')!)
      .getAllByRole('listitem')
      .map(item => item.children[1].textContent)
    expect(names).toEqual(['Winter tyre', 'Unbekanntes Teil', 'Ohne Teil'])
  })
})

describe('stockPurchaseSummary', () => {
  it('keeps exact decimals per currency', () => {
    const summary = stockPurchaseSummary(
      costs([purchase('a', '0.000000000000000001'), purchase('b', '12'), purchase('c', '3.5', { currency: 'USD' })]),
    )
    expect(summary.totals).toEqual([
      { currency: 'EUR', amount: '12.000000000000000001' },
      { currency: 'USD', amount: '3.5' },
    ])
    expect(summary.complete).toBe(true)
  })

  it('marks the sum incomplete for unknown prices and currencies', () => {
    expect(
      stockPurchaseSummary(costs([purchase('a', '1', { state: 'unknownPrice', amount: undefined })])),
    ).toMatchObject({ totals: [], complete: false })
    expect(
      stockPurchaseSummary(
        costs([purchase('a', '1', { currency: 'ABC' })], [{ code: 'unknownCurrency', postingId: 'a' }]),
      ),
    ).toMatchObject({ totals: [], complete: false })
  })

  it('lists undated purchases of a range last and leaves them out of its sum, like the report totals', () => {
    // A bounded report lists them apart from its postings.
    const report = { ...costs([purchase('a', '2')]), undated: [purchase('b', '1', { at: undefined })] }
    const summary = stockPurchaseSummary(report)
    expect(summary).toMatchObject({ totals: [{ currency: 'EUR', amount: '2' }], complete: true })
    expect(summary.purchases.map(posting => posting.id)).toEqual(['a', 'b'])
    // Over the whole lifetime they are ordinary postings and count.
    const lifetime = stockPurchaseSummary(costs([purchase('a', '2'), purchase('b', '1', { at: undefined })]))
    expect(lifetime).toMatchObject({ totals: [{ currency: 'EUR', amount: '3' }], complete: true })
  })
})
