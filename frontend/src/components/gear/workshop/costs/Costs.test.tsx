import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { PartCostFields, ServiceCostFields } from './CostAttachments'
import { stockPayer } from './ledgerCommands'
import type { CostRow } from './types'
import type { CostPosting, WorkshopCostView } from '@/api/workshop'

const account = vi.hoisted(() => ({ currency: undefined as string | undefined }))
vi.mock('@/providers/UserProvider', () => ({
  useUser: () => ({ locale: 'de', units: 'metric' }),
  useCurrentUserId: () => 'owner',
  useAccountCurrency: () => account.currency,
}))
const api = vi.hoisted(() => vi.fn())
vi.mock('@/api/client', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/client')>()),
  apiClient: api,
}))
vi.mock('@/api/gear', () => ({
  fetchGear: vi.fn(async () => []),
  fetchGearDocuments: vi.fn(async () => []),
  listComponentDocuments: vi.fn(async () => []),
  uploadGearDocument: vi.fn(),
  uploadComponentDocument: vi.fn(),
  downloadGearDocumentFile: vi.fn(),
}))

const target = { kind: 'gear', id: 'bike' }
const part = { kind: 'part', id: 'chain' }
const rows = [
  { target, name: 'Pendlerfahrrad' },
  { target: part, name: 'Kette' },
]
const at = '2025-03-19T10:00:00Z'
const receipt = { id: 'invoice-60', amount: '60', currency: 'EUR' }
const base: WorkshopCostView = {
  totals: [],
  postings: [],
  relatedPurchases: [],
  issues: [],
  receipts: [receipt],
  operations: {},
  receiptOperations: {},
}
const review = vi.fn()

beforeEach(() => {
  review.mockClear()
  api.mockReset().mockResolvedValue({ costs: base })
  account.currency = undefined
})

function show(element: React.ReactNode) {
  return render(<QueryClientProvider client={new QueryClient()}>{element}</QueryClientProvider>)
}

function assign(label: RegExp, value: string, index = 0) {
  fireEvent.change(screen.getAllByLabelText(label)[index], { target: { value } })
}

function choose(price: string | RegExp) {
  fireEvent.click(screen.getByRole('radio', { name: price }))
}

describe('Workshop cost allocations and reports', () => {
  it('requires an explicit keep or reversal for every posting tied to a deleted service', async () => {
    const setChanges = vi.fn()
    const sample: CostPosting = {
      id: 'first',
      kind: 'service',
      state: 'booked',
      target,
      payerGearId: 'bike',
      amount: '20',
      currency: 'EUR',
      serviceId: 'cleaned',
      receiptIds: [receipt.id],
    }
    const costs = {
      ...base,
      postings: [sample, { ...sample, id: 'second', amount: '40' }, { ...sample, id: 'other', serviceId: 'waxed' }],
    }
    show(
      <ServiceCostFields
        context={{ at, removed: [{ id: 'cleaned' }], action: 'delete', setChanges }}
        costs={costs}
        rows={rows}
      />,
    )
    expect(setChanges).toHaveBeenLastCalledWith(null)
    const choices = screen.getAllByRole('combobox')
    fireEvent.change(choices[0], { target: { value: 'keep' } })
    expect(setChanges).toHaveBeenLastCalledWith(null)
    fireEvent.change(choices[1], { target: { value: 'reverse' } })
    await waitFor(() =>
      expect(setChanges).toHaveBeenLastCalledWith([
        expect.objectContaining({
          kind: 'cost',
          target,
          at,
          data: expect.objectContaining({ cost: { decision: { postingId: 'first', action: 'keep' } } }),
        }),
        expect.objectContaining({
          kind: 'cost',
          target,
          at,
          data: expect.objectContaining({ cost: { decision: { postingId: 'second', action: 'reverse' } } }),
        }),
      ]),
    )
  })

  it('offers to load the bookings again when a deletion cannot be decided without them', () => {
    const retry = vi.fn()
    const context = { at, removed: [{ id: 'cleaned' }], action: 'delete', setChanges: vi.fn() } as const
    show(
      <>
        <ServiceCostFields context={context} rows={rows} />
        <ServiceCostFields context={context} rows={rows} onRetryCosts={retry} />
      </>,
    )
    expect(screen.getByRole('status')).toHaveTextContent('Verknüpfte Buchungen werden geladen')
    expect(screen.getByRole('alert')).toHaveTextContent('Die Buchungen konnten nicht geladen werden.')
    fireEvent.click(screen.getByRole('button', { name: 'Erneut versuchen' }))
    expect(retry).toHaveBeenCalledOnce()
  })

  it('offers the equipment of a part as payer and the account currency once a cost is added', () => {
    account.currency = 'CHF'
    const setChanges = vi.fn()
    const mounted = [
      ...rows,
      { target: { kind: 'part', id: 'tire' }, name: 'Reifen', today: { state: 'mounted', gearId: 'bike' } },
    ] as CostRow[]
    show(
      <ServiceCostFields
        context={{ target: { kind: 'part', id: 'tire' }, at, eventRef: 'new', action: 'create', setChanges }}
        costs={base}
        rows={mounted}
      />,
    )
    choose('Betrag eingeben')
    expect(screen.getByLabelText(/^Kosten zählen zu$/)).toHaveValue('bike')
    expect(screen.getByLabelText(/^Währung/)).toHaveValue('Schweizer Franken (CHF)')
  })

  it('tells equipment of the same name apart as payer', () => {
    const twins = [
      { target, name: 'Pendlerfahrrad', brand: 'Nord', model: 'Eins' },
      { target: { kind: 'gear', id: 'twin' }, name: 'Pendlerfahrrad', brand: 'Nord', model: 'Zwei' },
    ] as CostRow[]
    show(
      <ServiceCostFields
        context={{ target: { kind: 'gear', id: 'bike' }, at, eventRef: 'new', action: 'create', setChanges: vi.fn() }}
        costs={base}
        rows={twins}
      />,
    )
    choose('Betrag eingeben')
    const names = within(screen.getByLabelText(/^Kosten zählen zu$/))
      .getAllByRole('option')
      .map(option => option.textContent)
    expect(names).toEqual(expect.arrayContaining(['Pendlerfahrrad · Nord Eins', 'Pendlerfahrrad · Nord Zwei']))
  })

  it('books a new stock part to the stock by default and keeps a payer chosen before', () => {
    show(
      <PartCostFields
        context={{ target: { kind: 'part', localRef: 'newPart' }, at, setChanges: vi.fn() }}
        costs={base}
        rows={rows}
        defaultPayer={stockPayer}
      />,
    )
    choose('Betrag eingeben')
    expect(screen.getByLabelText(/^Kosten zählen zu$/)).toHaveValue(stockPayer)
    expect(screen.getByLabelText(/^Währung/)).toHaveValue('')
    assign(/^Kosten zählen zu$/, 'bike')
    choose('Nichts eintragen')
    expect(screen.queryByLabelText(/^Kosten zählen zu$/)).toBeNull()
    choose('Betrag eingeben')
    expect(screen.getByLabelText(/^Kosten zählen zu$/)).toHaveValue('bike')
  })

  it('keeps included material without an amount while referencing a newly created part', async () => {
    const setChanges = vi.fn()
    const part = { kind: 'part', localRef: 'newPart' }
    show(<PartCostFields context={{ target: part, at, setChanges, ref: 'material' }} costs={base} rows={rows} />)
    choose(/^Schon mitbezahlt/)
    assign(/^Kosten zählen zu$/, 'bike')
    await waitFor(() =>
      expect(setChanges).toHaveBeenLastCalledWith([
        expect.objectContaining({
          target: part,
          ref: 'material',
          data: expect.objectContaining({
            cost: { posting: expect.objectContaining({ state: 'included', amount: undefined, payerGearId: 'bike' }) },
          }),
        }),
      ]),
    )
  })

  it('names the purchase that paid for an included part by its item and local date', () => {
    const paid = { id: 'paid', kind: 'purchase', state: 'booked', target: part, storage: true } as const
    show(
      <PartCostFields
        context={{ target: { kind: 'part', localRef: 'newPart' }, at, setChanges: vi.fn() }}
        costs={{ ...base, postings: [{ ...paid, amount: '60', currency: 'EUR', at: '2025-03-18T23:30:00Z' }] }}
        rows={rows}
        zone="Europe/Berlin"
      />,
    )
    choose(/^Schon mitbezahlt/)
    expect(screen.getByRole('option', { name: /^Kette · 19\.03\.2025 · 60,00/ })).toHaveValue('paid')
  })
})
