import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { GearDocument } from '@/api/types'
import { PartCostFields, ServiceCostFields } from './CostAttachments'
import {
  exactSplit,
  formatCostAmount,
  formatRatio,
  offeredMoney,
  receiptMoney,
  remainingUnits,
  stockPayer,
} from './ledgerCommands'
import { PostingEditor } from './PostingEditor'
import { SplitEditor } from './SplitEditor'
import { WorkshopComparisons } from './WorkshopComparisons'
import { CostImpactView } from './CostImpactView'
import { WorkshopCosts } from './WorkshopCosts'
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
const events = [
  { id: 'cleaned', target, at, order: 1, description: 'Kette gereinigt' },
  { id: 'waxed', target: part, at, order: 2, description: 'Kette gewachst', legacy: true },
]
const base: WorkshopCostView = {
  totals: [],
  postings: [],
  relatedPurchases: [],
  issues: [],
  receipts: [receipt],
  operations: {},
  receiptOperations: {},
}
const currencyTotal = (currency: string, amount: string) => ({
  currency,
  amount,
  complete: true,
  perKm: null,
  perMovingHour: null,
})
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

const confirm = () => screen.getByRole('button', { name: 'Änderungen prüfen' })

describe('Workshop cost allocations and reports', () => {
  it('conserves a receipt total exactly and avoids display rounding of stored money', () => {
    expect(exactSplit('60', ['20', '40,000'])).toBe(true)
    expect(exactSplit('10.3', ['10.1', '0.2'])).toBe(true)
    expect(exactSplit('10.3', ['10.1', '0.200000000000000001'])).toBe(false)
    expect(exactSplit('60', ['20', '40e0'])).toBe(false)
    expect(remainingUnits('10.3', ['10.1', '0.200000000000000001'])).toBe(-1n)
    expect(remainingUnits('', ['1'])).toBeUndefined()
    expect(formatCostAmount('123456789012345678901.1234', 'EUR', 'de')).toBe('123.456.789.012.345.678.901,1234 €')
  })

  it('allocates one 60 EUR receipt as 20 and 40 between two recorded services in a single review', () => {
    show(
      <SplitEditor
        costs={base}
        rows={rows}
        zone="Europe/Berlin"
        query={{}}
        receiptId={receipt.id}
        events={events}
        onReview={review}
        onClose={vi.fn()}
      />,
    )
    assign(/^Zuordnen zu$/, 'event:cleaned')
    assign(/^Zuordnen zu$/, 'event:waxed', 1)
    assign(/^Kosten zählen zu$/, 'bike', 1)
    const rest = screen.getByText(/^Noch aufzuteilen: 60,00\s€$/)
    expect(rest.compareDocumentPosition(screen.getAllByLabelText(/^Zuordnen zu$/)[0])).toBe(
      Node.DOCUMENT_POSITION_FOLLOWING,
    )
    assign(/^Anteil \(EUR\)$/, '60')
    expect(rest).toHaveTextContent('Alles verteilt, aber ein Anteil hat noch keinen Betrag.')
    assign(/^Anteil \(EUR\)$/, '20')
    assign(/^Anteil \(EUR\)$/, '41', 1)
    expect(rest).toHaveTextContent(/^1,00\s€ zu viel verteilt$/)
    expect(confirm()).toBeDisabled()
    assign(/^Anteil \(EUR\)$/, '40', 1)
    expect(rest).toHaveTextContent('Vollständig aufgeteilt')
    fireEvent.click(confirm())
    expect(review).toHaveBeenCalledOnce()
    expect(review.mock.calls[0][0]).toMatchObject([
      { kind: 'cost', data: { cost: { receipt: { ...receipt, split: true } } } },
      {
        kind: 'cost',
        data: { cost: { posting: { serviceId: 'cleaned', amount: '20', currency: 'EUR', receiptIds: [receipt.id] } } },
      },
      {
        kind: 'cost',
        data: {
          cost: { posting: { legacyServiceId: 'waxed', amount: '40', currency: 'EUR', receiptIds: [receipt.id] } },
        },
      },
    ])
    expect(new Set(review.mock.calls[0][0].map((change: { at: string }) => change.at)).size).toBe(1)
  })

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

  it('offers the account currency only for amounts still to be entered', () => {
    expect(offeredMoney({}, 'CHF')).toEqual({ amount: '', currency: 'CHF' })
    expect(offeredMoney({}, undefined)).toEqual({ amount: '', currency: '' })
    expect(offeredMoney({ amount: '20', currency: 'EUR' }, 'CHF')).toEqual({ amount: '20', currency: 'EUR' })
    expect(offeredMoney({ amount: '20' }, 'CHF')).toEqual({ amount: '20', currency: '' })
    const file = { id: 'file', document_currency: 'EUR' } as GearDocument
    expect(receiptMoney(undefined, file).currency).toBeUndefined()
    expect(receiptMoney(undefined, { ...file, document_amount: 12.5 })).toEqual({ amount: '12.5', currency: 'EUR' })
  })

  it('lets the currency of a receipt win over the account currency but not over a chosen one', () => {
    account.currency = 'CHF'
    const open = () =>
      show(
        <PostingEditor
          costs={base}
          rows={rows}
          zone="Europe/Berlin"
          query={{ gear: 'bike' }}
          onReview={review}
          onClose={vi.fn()}
        />,
      )
    const currency = () => screen.getByLabelText<HTMLInputElement>(/^Währung/)
    open()
    expect(currency().value).toBe('Schweizer Franken (CHF)')
    assign(/^Buchungsart$/, 'document')
    assign(/^Beleg$/, receipt.id)
    expect(currency().value).toBe('Euro (EUR)')
    cleanup()

    open()
    fireEvent.focus(currency())
    fireEvent.click(screen.getByRole('option', { name: 'US-Dollar (USD)' }))
    assign(/^Buchungsart$/, 'document')
    assign(/^Beleg$/, receipt.id)
    expect(currency().value).toBe('US-Dollar (USD)')
  })

  it.each(['Buchung erfassen', 'Beleg aufteilen'])(
    'offers the activities of the equipment as the time in „%s“',
    async action => {
      api.mockImplementation(async (path: string) =>
        path.includes('section=evidence')
          ? {
              revision: '1',
              section: 'evidence',
              evidence: [{ activityId: 'ride', activityTitle: 'Abendrunde', startedAt: at, endedAt: at }],
            }
          : { revision: '1', section: 'operations', operations: [] },
      )
      show(<WorkshopCosts costs={base} rows={rows} zone="Europe/Berlin" query={{ gear: 'bike' }} onReview={review} />)
      fireEvent.click(screen.getByRole('button', { name: action }))
      const dialog = within(screen.getByRole('dialog'))
      fireEvent.change(await dialog.findByRole('combobox', { name: 'Zeitpunkt' }), {
        target: { value: (await dialog.findByRole<HTMLOptionElement>('option', { name: /Vor einer/ })).value },
      })
      expect(dialog.getByRole('option', { name: /Abendrunde/ })).toBeVisible()
    },
  )

  it('lists the account currency first in cards and sums and names the currency of each sum', () => {
    account.currency = 'EUR'
    const postings: CostPosting[] = (['CHF', 'EUR'] as const).map(currency => ({
      id: currency,
      kind: 'purchase',
      state: 'booked',
      target,
      payerGearId: 'bike',
      at,
      amount: '10',
      currency,
    }))
    const costs = { ...base, postings, totals: [currencyTotal('CHF', '10'), currencyTotal('EUR', '10')] }
    show(<WorkshopCosts costs={costs} rows={rows} zone="Europe/Berlin" query={{ gear: 'bike' }} onReview={review} />)
    const cards = screen.getAllByRole('region', { name: 'Ausgaben' }).map(card => card.textContent)
    expect(cards[0]).toContain('€')
    expect(cards[1]).toContain('CHF')
    expect(screen.getAllByText(/^Summe/).map(term => term.textContent)).toEqual(['Summe EUR', 'Summe CHF'])
  })

  it('says nothing about bookings while they are read', () => {
    const view = (props: object) => (
      <WorkshopCosts rows={rows} zone="Europe/Berlin" query={{ gear: 'bike' }} onReview={review} {...props} />
    )
    show(view({ pending: true }))
    expect(screen.getByRole('status')).toHaveTextContent('Buchungen werden geladen')
    expect(screen.queryByText('Keine Buchungen in dieser Auswahl.')).toBeNull()
    cleanup()
    show(view({ costs: base }))
    expect(screen.queryByRole('status')).toBeNull()
    expect(screen.getByText('Keine Buchungen in dieser Auswahl.')).toBeTruthy()
  })

  it('says why fields of a recorded booking are locked', () => {
    const booked: CostPosting = {
      id: 'share',
      kind: 'service',
      state: 'booked',
      target,
      payerGearId: 'bike',
      at,
      amount: '20',
      currency: 'EUR',
      receiptIds: [receipt.id],
    }
    const costs = { ...base, postings: [booked], receipts: [{ ...receipt, split: true }] }
    show(
      <PostingEditor
        costs={costs}
        posting={booked}
        rows={rows}
        zone="Europe/Berlin"
        query={{}}
        onReview={review}
        onClose={vi.fn()}
      />,
    )
    expect(screen.getByLabelText(/^Buchungsart$/)).toBeDisabled()
    expect(screen.getByText(/^Die übrigen ausgegrauten Angaben stehen nach dem Erfassen fest/)).toBeVisible()
    expect(screen.queryByText(/^Ausgegraute Angaben/)).toBeNull()
    const amount = screen.getByRole('textbox', { name: /^Betrag/ })
    expect(amount).toBeDisabled()
    expect(amount).toHaveAccessibleDescription(/aufgeteilten Beleg.*über „Aufteilung ändern“/)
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

  it('shows each currency independently and no invented zero price for an included part', () => {
    const costs = {
      ...base,
      totals: [currencyTotal('EUR', '60'), currencyTotal('USD', '10')],
      postings: [{ kind: 'purchase', id: 'included', target, state: 'included', at, payerGearId: 'bike' } as const],
    }
    show(<WorkshopCosts costs={costs} rows={rows} zone="Europe/Berlin" query={{ gear: 'bike' }} onReview={review} />)
    expect(screen.getByText(/60,00\s€/)).toBeTruthy()
    expect(screen.getByText(/10,00\s\$/)).toBeTruthy()
    expect(screen.getByText('Im Kaufpreis enthalten')).toBeTruthy()
    expect(screen.queryByText(/^0,00\s€$/)).toBeNull()
  })

  it('splits the total into acquisition, parts and service and sums the listed postings', () => {
    const posting = (id: string, kind: CostPosting['kind'], subject: typeof target, amount: string): CostPosting => ({
      id,
      kind,
      state: 'booked',
      target: subject,
      payerGearId: 'bike',
      at,
      amount,
      currency: 'EUR',
    })
    const costs = {
      ...base,
      totals: [currencyTotal('EUR', '1000.50')],
      postings: [
        posting('bike-price', 'purchase', target, '900'),
        posting('chain-price', 'purchase', part, '60.25'),
        posting('wax', 'service', part, '40.25'),
      ],
    }
    show(
      <WorkshopCosts
        costs={costs}
        rows={rows}
        zone="Europe/Berlin"
        query={{ gear: 'bike', from: '2025-01-01' }}
        onReview={review}
      />,
    )
    const spending = screen.getByRole('region', { name: 'Ausgaben' })
    expect(within(spending).getByText(/1\.000,50\s€/)).toBeTruthy()
    const legend = within(spending).getAllByRole('listitem')
    expect(legend.map(item => item.textContent)).toEqual([
      expect.stringMatching(/^Kauf von Ausrüstung900,00\s€$/),
      expect.stringMatching(/^Kauf von Teilen60,25\s€$/),
      expect.stringMatching(/^Wartung40,25\s€$/),
    ])
    expect(screen.getByRole('region', { name: 'Kosten nach Nutzung' })).toBeTruthy()
    expect(screen.getByText('Summe').nextElementSibling?.textContent).toMatch(/1\.000,50\s€/)
    fireEvent.change(screen.getByLabelText('Buchungsart'), { target: { value: 'service' } })
    expect(screen.getByText('Summe').nextElementSibling?.textContent).toMatch(/40,25\s€/)
    expect(screen.queryByText('Nur bekannte Beträge')).toBeNull()
  })

  it('marks the sum of the listed postings when one of them lacks a price or currency', () => {
    const posting: CostPosting = { id: 'known', kind: 'purchase', state: 'booked', target, at, amount: '900' }
    const sumOf = (other: Partial<CostPosting>, query = {}) => {
      const postings = [
        { ...posting, currency: 'EUR' },
        { ...posting, id: 'other', ...other },
      ]
      const { unmount } = show(
        <WorkshopCosts
          costs={{ ...base, postings }}
          rows={rows}
          zone="Europe/Berlin"
          query={{ gear: 'bike', ...query }}
          onReview={review}
        />,
      )
      const text = screen.getByText('Summe').textContent
      unmount()
      return text
    }
    expect(sumOf({ currency: undefined })).toBe('SummeNur bekannte Beträge')
    expect(sumOf({ state: 'unknownPrice', amount: undefined })).toBe('SummeNur bekannte Beträge')
    expect(sumOf({ state: 'included', amount: undefined })).toBe('Summe')
    expect(sumOf({ currency: 'EUR', at: undefined }, { from: '2025-01-01' })).toBe('Summe')
  })

  it('names only costs that count towards other equipment and keeps every action per line', async () => {
    const posting = (id: string, extra: Partial<CostPosting>): CostPosting => ({
      id,
      kind: 'purchase',
      state: 'booked',
      target: part,
      payerGearId: 'bike',
      at,
      amount: '28',
      currency: 'EUR',
      ...extra,
    })
    const costs = {
      ...base,
      receipts: [],
      totals: [currencyTotal('EUR', '28')],
      postings: [posting('own', {}), posting('stock', { payerGearId: undefined, storage: true, amount: '5' })],
    }
    show(<WorkshopCosts costs={costs} rows={rows} zone="Europe/Berlin" query={{ gear: 'bike' }} onReview={review} />)
    const line = (id: string) => within(document.querySelector<HTMLElement>(`[data-posting="${id}"]`)!)
    expect(line('own').queryByText(/Kosten zählen zu/)).toBeNull()
    expect(line('stock').getByText(/Kosten zählen zu/)).toBeTruthy()

    fireEvent.pointerDown(line('own').getByRole('button', { name: 'Kette: weitere Aktionen' }), {
      button: 0,
      pointerType: 'mouse',
    })
    expect(await screen.findByRole('menuitem', { name: 'Bearbeiten' })).toBeTruthy()
    fireEvent.click(screen.getByRole('menuitem', { name: 'Buchung stornieren' }))
    expect(await screen.findByRole('dialog')).toBeTruthy()
  })

  it('rounds the cost per use and refers every distance to 100 km', () => {
    account.currency = 'EUR'
    expect(formatRatio(0.165756235197, 'EUR', 'de')).toBe('0,17\u00a0€')
    expect(formatRatio(0.0004567, 'EUR', 'de')).toBe('0,000457\u00a0€')
    expect(formatRatio(undefined, 'EUR', 'de')).toBe('—')
    const costs = {
      ...base,
      totals: [
        { ...currencyTotal('EUR', '12.5'), perKm: '0.01275334558', perMovingHour: '0.165756235197' },
        { ...currencyTotal('CHF', '250'), perKm: '0.25' },
      ],
    }
    show(<WorkshopCosts costs={costs} rows={rows} zone="Europe/Berlin" query={{ gear: 'bike' }} onReview={review} />)
    const [usage, francs] = screen.getAllByRole('region', { name: 'Kosten nach Nutzung' })
    expect(within(usage).getByText('Pro 100 km').nextElementSibling?.textContent).toMatch(/^1,28\s€$/)
    expect(within(francs).getByText('Pro 100 km').nextElementSibling?.textContent).toMatch(/^25,00\sCHF$/)
    expect(within(usage).getByText('Pro Bewegungsstunde').nextElementSibling?.textContent).toMatch(/^0,17\s€$/)
  })

  it('labels purchases of parts outside the view and marks older prices without currency', () => {
    const legacy: CostPosting = {
      id: 'legacy:gear_components:spare',
      kind: 'purchase',
      state: 'booked',
      target: { kind: 'part', id: 'spare-tyre-1234' },
      amount: '64.9',
    }
    const unnamed = { ...legacy, id: 'p3', target: { kind: 'part' as const, id: 'gone-tyre-1234' } }
    const costs = {
      ...base,
      receipts: [],
      relatedPurchases: [legacy, { ...legacy, id: 'p2', target: part }, unnamed],
      names: { 'spare-tyre-1234': 'Ersatzreifen' },
    }
    show(<WorkshopCosts costs={costs} rows={rows} zone="Europe/Berlin" query={{ gear: 'bike' }} onReview={review} />)
    expect(screen.getByText('Ersatzreifen')).toBeTruthy()
    expect(screen.getByText('Unbekanntes Teil')).toBeTruthy()
    expect(document.body).not.toHaveTextContent(/spare-ty|gone-ty/)
    expect(screen.getByText('Kette')).toBeTruthy()
    expect(screen.getAllByText('64,90 · Betrag ohne Währung')).toHaveLength(3)
    expect(screen.queryByText(/Zuordnung der Kosten unbekannt/)).toBeNull()
    expect(screen.getAllByText(/Älterer Kaufpreis ohne Währung/)).toHaveLength(1)
    fireEvent.click(screen.getAllByRole('button', { name: 'Währung und Zuordnung ergänzen' })[0])
    expect(screen.getByRole('dialog')).toBeTruthy()
  })

  it('keeps the amount of a booking whose receipt was deleted and names the receipt as deleted', () => {
    const booked: CostPosting = {
      id: 'p-deleted',
      kind: 'service',
      state: 'booked',
      target,
      payerGearId: 'bike',
      at,
      amount: '60',
      currency: 'EUR',
      receiptIds: ['invoice-60'],
    }
    const costs = { ...base, postings: [booked], receipts: [{ ...receipt, deleted: true }] }
    show(<WorkshopCosts costs={costs} rows={rows} zone="Europe/Berlin" query={{}} onReview={review} />)
    expect(screen.getAllByText('60,00 €').length).toBeGreaterThan(0)
    expect(screen.getAllByText('Beleg gelöscht').length).toBeGreaterThan(0)
    // Nothing to download, book or attach for a receipt that no longer exists.
    expect(screen.queryByRole('button', { name: /Beleg invoice-/ })).toBeNull()
    expect(screen.queryByRole('button', { name: 'Als Nachweis verknüpfen' })).toBeNull()
    // Only the general split action stays; the deleted receipt offers none of its own.
    expect(screen.getAllByRole('button', { name: 'Beleg aufteilen' })).toHaveLength(1)
    cleanup()
    // The same receipt while its file exists, named by the title the server sends.
    show(
      <WorkshopCosts
        costs={{ ...costs, receipts: [{ ...receipt, title: 'Fork service invoice' }] }}
        rows={rows}
        zone="Europe/Berlin"
        query={{}}
        onReview={review}
      />,
    )
    expect(screen.queryByText('Beleg gelöscht')).toBeNull()
    expect(screen.getByRole('button', { name: 'Als Nachweis verknüpfen' })).toBeTruthy()
    expect(screen.getAllByRole('button', { name: 'Beleg aufteilen' })).toHaveLength(2)
    expect(screen.getAllByRole('button', { name: 'Fork service invoice' }).length).toBeGreaterThan(0)
    expect(screen.queryByRole('button', { name: /Beleg invoice-/ })).toBeNull()
  })

  it('offers to change the shares of a receipt that is split already', () => {
    const costs = { ...base, receipts: [{ ...receipt, split: true }, { id: 'invoice-61' }] }
    show(<WorkshopCosts costs={costs} rows={rows} zone="Europe/Berlin" query={{}} onReview={review} />)
    // Above the list, and at the receipt that is not split yet.
    expect(screen.getAllByRole('button', { name: 'Beleg aufteilen' })).toHaveLength(2)
    fireEvent.click(screen.getByRole('button', { name: 'Aufteilung ändern' }))
    expect(screen.getByRole('dialog', { name: 'Aufteilung ändern' })).toBeTruthy()
  })

  it('changes the shares of a receipt that other equipment has a part in, from the page of one item', async () => {
    const share = (id: string, amount: string, payerGearId: string): CostPosting => ({
      id,
      kind: 'service',
      state: 'booked',
      target: { kind: 'gear', id: payerGearId },
      payerGearId,
      at,
      amount,
      currency: 'EUR',
      receiptIds: [receipt.id],
    })
    const own = share('own', '20', 'bike')
    const costs = { ...base, receipts: [{ ...receipt, split: true }], postings: [own] }
    const item = { ...rows[0], target: { kind: 'gear', id: 'other' }, name: 'Gravel bike' }
    api.mockResolvedValue({ costs: { ...costs, postings: [own, share('other', '40', 'other')] }, items: [item] })
    show(<WorkshopCosts costs={costs} rows={rows} zone="Europe/Berlin" query={{ gear: 'bike' }} onReview={review} />)
    fireEvent.click(screen.getByRole('button', { name: 'Aufteilung ändern' }))
    const dialog = within(screen.getByRole('dialog', { name: 'Aufteilung ändern' }))
    expect(await dialog.findByText('Vollständig aufgeteilt')).toBeVisible()
    expect(dialog.getAllByLabelText(/^Anteil/).map(field => (field as HTMLInputElement).value)).toEqual([
      '20,00',
      '40,00',
    ])
    expect(dialog.getAllByLabelText(/^Kosten zählen zu$/)[1]).toHaveDisplayValue('Gravel bike')
  })

  it('gives a split receipt back to its only booking left', () => {
    const left: CostPosting = {
      id: 'left',
      kind: 'service',
      state: 'booked',
      target,
      payerGearId: 'bike',
      at,
      amount: '20',
      currency: 'EUR',
      receiptIds: [receipt.id],
    }
    const costs = { ...base, receipts: [{ ...receipt, split: true }], postings: [left] }
    show(
      <SplitEditor
        costs={costs}
        rows={rows}
        zone="Europe/Berlin"
        query={{}}
        receiptId={receipt.id}
        events={events}
        onReview={review}
        onClose={vi.fn()}
      />,
    )
    const help = /^Teile den Belegbetrag auf mindestens zwei/
    expect(screen.getByText(help)).toBeVisible()
    fireEvent.click(screen.getByRole('button', { name: 'Anteil entfernen' }))
    expect(screen.getByText(/^Mit nur einem Anteil ist der Beleg nicht mehr aufgeteilt/)).toBeVisible()
    expect(screen.queryByText(help)).toBeNull()
    expect(confirm()).toBeDisabled()
    assign(/^Anteil \(EUR\)$/, '60')
    fireEvent.click(confirm())
    expect(review.mock.calls[0][0]).toMatchObject([
      { data: { cost: { receipt: { ...receipt, split: false } } } },
      { data: { cost: { posting: { amount: '60', receiptIds: [receipt.id] } } } },
    ])
  })

  describe('a split receipt after a cancelled share', () => {
    const share = (id: string, amount: string): CostPosting => ({
      id,
      kind: 'service',
      state: 'booked',
      target,
      payerGearId: 'bike',
      at,
      amount,
      currency: 'EUR',
      receiptIds: [receipt.id],
    })
    const other: CostPosting = { ...share('other', '15'), receiptIds: undefined }
    const ledger = (...postings: CostPosting[]): WorkshopCostView => ({
      ...base,
      receipts: [{ ...receipt, split: true, title: 'Rechnung' }],
      receiptOperations: { [receipt.id]: 'receipt-op' },
      postings,
    })
    const page = (costs: WorkshopCostView, query = {}) => {
      account.currency = 'EUR'
      api.mockResolvedValue({ costs })
      show(
        <WorkshopCosts
          costs={costs}
          rows={rows}
          events={events}
          zone="Europe/Berlin"
          query={query}
          onReview={review}
        />,
      )
    }
    const dialog = () => within(screen.getByRole('dialog'))
    const withReceipt = async () => {
      const box = dialog().getByRole('checkbox', { name: 'Rechnung' })
      await waitFor(() => expect(box).toBeEnabled())
      fireEvent.click(box)
    }

    it('takes the booking that was recorded anew, up to the rest', async () => {
      page(ledger(share('left', '40')), { gear: 'bike' })
      fireEvent.click(screen.getByRole('button', { name: 'Buchung erfassen' }))
      await withReceipt()
      assign(/^Betrag$/, '21')
      expect(confirm()).toHaveAccessibleDescription(/^Von dem aufgeteilten Beleg sind noch 20,00\s€ offen\./)
      assign(/^Betrag$/, '20')
      fireEvent.click(confirm())
      expect(review.mock.calls[0][0]).toMatchObject([
        { data: { cost: { posting: { amount: '20', currency: 'EUR', receiptIds: [receipt.id] } } } },
      ])
    })

    it('takes no further booking once it is used up', async () => {
      page(ledger(share('small', '20'), share('large', '40')), { gear: 'bike' })
      fireEvent.click(screen.getByRole('button', { name: 'Buchung erfassen' }))
      await waitFor(() => expect(api).toHaveBeenCalled())
      expect(dialog().getByRole('checkbox', { name: 'Rechnung' })).toBeDisabled()
      expect(screen.queryByRole('button', { name: 'Als Ausgabe buchen' })).toBeNull()
    })

    it('fills the rest with another booking', async () => {
      page(ledger(share('left', '40'), other))
      fireEvent.click(screen.getByRole('button', { name: 'Aufteilung ändern' }))
      expect(screen.getByText(/^Noch aufzuteilen: 20,00/, { selector: '[role=status]' })).toBeVisible()
      assign(/^Zuordnen zu$/, 'posting:other', 1)
      assign(/^Anteil \(EUR\)$/, '20', 1)
      fireEvent.click(confirm())
      expect(review.mock.calls[0][0]).toMatchObject([
        { supersedes: 'receipt-op', data: { cost: { receipt: { id: receipt.id, amount: '60', split: true } } } },
        { data: { cost: { posting: { amount: '40' } } } },
        { data: { cost: { posting: { amount: '20', receiptIds: [receipt.id] } } } },
      ])
    })

    it('goes back to one booking when no share is left', async () => {
      page(ledger(other))
      fireEvent.click(screen.getByRole('button', { name: 'Aufteilung ändern' }))
      expect(dialog().getAllByLabelText(/^Zuordnen zu$/)).toHaveLength(2)
      fireEvent.click(dialog().getAllByRole('button', { name: 'Anteil entfernen' })[1])
      assign(/^Zuordnen zu$/, 'posting:other')
      assign(/^Anteil \(EUR\)$/, '60')
      fireEvent.click(confirm())
      expect(review.mock.calls[0][0]).toMatchObject([
        { data: { cost: { receipt: { id: receipt.id, amount: '60', split: false } } } },
        { data: { cost: { posting: { amount: '60', receiptIds: [receipt.id] } } } },
      ])
    })

    it('is booked in one piece when no share is left', async () => {
      page(ledger())
      fireEvent.click(await screen.findByRole('button', { name: 'Als Ausgabe buchen' }))
      assign(/^Ausrüstung oder Teil$/, 'gear:bike')
      fireEvent.click(confirm())
      expect(review.mock.calls[0][0]).toMatchObject([
        { supersedes: 'receipt-op', data: { cost: { receipt: { id: receipt.id, amount: '60', split: false } } } },
        { data: { cost: { posting: { kind: 'document', chargeReceiptId: receipt.id, amount: '60' } } } },
      ])
    })

    it('needs a booking with an amount', async () => {
      page(ledger(share('left', '40')), { gear: 'bike' })
      fireEvent.click(screen.getByRole('button', { name: 'Buchung erfassen' }))
      await withReceipt()
      choose('Betrag nicht bekannt')
      expect(confirm()).toHaveAccessibleDescription(/^Ein aufgeteilter Beleg passt nur zu einer Buchung mit Betrag/)
    })
  })

  it('says at the receipt when the bookings of the account could not be read', async () => {
    api.mockRejectedValue(new Error('offline'))
    const costs = { ...base, receipts: [{ ...receipt, split: true }] }
    show(<WorkshopCosts costs={costs} rows={rows} zone="Europe/Berlin" query={{}} onReview={review} />)
    expect(await screen.findByText(/^Es ließ sich nicht prüfen/, undefined, { timeout: 5000 })).toBeVisible()
  })

  it('leads to the first booking when there is nothing to split a receipt between', () => {
    show(<WorkshopCosts costs={base} rows={rows} events={[]} zone="Europe/Berlin" query={{}} onReview={review} />)
    fireEvent.click(screen.getAllByRole('button', { name: 'Beleg aufteilen' })[0])
    const dialog = within(screen.getByRole('dialog', { name: 'Beleg aufteilen' }))
    expect(dialog.getByText(/^Es gibt noch keine Buchung und keinen Wartungseintrag/)).toBeVisible()
    expect(dialog.queryByLabelText('Zuordnen zu')).toBeNull()
    expect(confirm()).toHaveAccessibleDescription('Erfasse zuerst eine Buchung.')
    fireEvent.click(dialog.getByRole('button', { name: 'Buchung erfassen' }))
    expect(screen.getByRole('dialog', { name: 'Buchung' })).toBeVisible()
  })

  it('names what a cancelled share leaves of a split receipt, at the receipt and in the preview', async () => {
    const share = (id: string, amount: string, payerGearId: string): CostPosting => ({
      id,
      kind: 'service',
      state: 'booked',
      target,
      payerGearId,
      at,
      amount,
      currency: 'EUR',
      receiptIds: [receipt.id],
    })
    const own = share('own', '20.5', 'bike')
    // The page lists only its own bookings; the share of other equipment is known from the whole account.
    const other = share('other', '39.5', 'other')
    const costs = { ...base, receipts: [{ ...receipt, split: true }], postings: [own] }
    const inAccount = (postings: CostPosting[]) => api.mockResolvedValue({ costs: { ...costs, postings } })
    const list = <WorkshopCosts costs={costs} rows={rows} zone="Europe/Berlin" query={{}} onReview={review} />

    inAccount([own, other])
    const { unmount } = show(list)
    await waitFor(() => expect(api).toHaveBeenCalled())
    await waitFor(() => expect(screen.getByText('Aufgeteilter Beleg')).toBeVisible())
    expect(screen.queryByText(/^Noch aufzuteilen/)).toBeNull()
    unmount()

    show(
      <CostImpactView impact={[{ postingId: 'own', before: own }]} operations={[]} rows={rows} zone="Europe/Berlin" />,
    )
    expect(await screen.findByText(/^Noch aufzuteilen: 20,50/)).toBeVisible()
    cleanup()

    inAccount([other])
    show(list)
    expect(await screen.findByText(/^Noch aufzuteilen: 20,50/)).toBeVisible()
  })

  it('names the receipts of a preview by the titles the preview sends', () => {
    const linked: CostPosting = {
      id: 'p-linked',
      kind: 'service',
      state: 'booked',
      target,
      payerGearId: 'bike',
      at,
      amount: '60',
      currency: 'EUR',
      receiptIds: ['invoice-60'],
    }
    show(
      <CostImpactView
        impact={[{ postingId: linked.id, before: { ...linked, receiptIds: [] }, after: linked }]}
        operations={[
          {
            id: 'op-receipt',
            requestId: 'r',
            sequence: 1,
            version: 1,
            source: 'manual',
            kind: 'cost',
            at,
            order: 1,
            target: { kind: 'account', id: '' },
            data: { cost: { receipt: { id: 'invoice-60' } } },
          },
        ]}
        rows={rows}
        zone="Europe/Berlin"
        receiptTitles={{ 'invoice-60': 'Fork service invoice' }}
      />,
    )
    expect(screen.getAllByRole('button', { name: 'Fork service invoice' })).toHaveLength(2)
    expect(screen.queryByText(/Beleg invoice-/)).toBeNull()
  })

  it('names a part the previewed change creates in its costs', () => {
    const bought: CostPosting = {
      id: 'new-purchase',
      kind: 'purchase',
      state: 'booked',
      target: { kind: 'part', id: 'new-cassette' },
      payerGearId: 'other-bike',
      at,
      amount: '60',
      currency: 'EUR',
    }
    show(
      <CostImpactView
        impact={[{ postingId: bought.id, after: bought }]}
        rows={rows}
        zone="Europe/Berlin"
        names={{ 'new-cassette': { name: 'Kassette 11-34' }, 'other-bike': { name: 'Stadtrad' } }}
      />,
    )
    expect(screen.getByText('Kassette 11-34')).toBeTruthy()
    expect(screen.getByText('Kosten zählen zu Stadtrad')).toBeTruthy()
  })

  it('highlights and focuses the posting a review case links to', () => {
    const posting = (id: string): CostPosting => ({
      id,
      kind: 'purchase',
      state: 'booked',
      target: part,
      amount: '12',
      currency: 'EUR',
    })
    const costs = { ...base, receipts: [], postings: [posting('other'), posting('legacy:gear_components:chain')] }
    show(
      <WorkshopCosts
        costs={costs}
        rows={rows}
        zone="Europe/Berlin"
        query={{ gear: 'bike' }}
        focus="legacy:gear_components:chain"
        onReview={review}
      />,
    )
    const focused = document.querySelector('[data-posting="legacy:gear_components:chain"]')
    expect(focused).toHaveAttribute('aria-current', 'true')
    expect(focused).toHaveFocus()
    expect(document.querySelector('[data-posting="other"]')).not.toHaveAttribute('aria-current')
  })

  it('lists the undated postings of a period in their own group and offers them for review', () => {
    const costs = {
      ...base,
      totals: [currencyTotal('EUR', '60')],
      postings: [
        {
          id: 'dated',
          kind: 'service',
          state: 'booked',
          target,
          payerGearId: 'bike',
          at,
          amount: '60',
          currency: 'EUR',
        },
      ] as CostPosting[],
      undated: [
        {
          id: 'loose',
          kind: 'service',
          state: 'booked',
          target,
          payerGearId: 'bike',
          amount: '40',
          currency: 'EUR',
        },
      ] as CostPosting[],
      issues: [{ code: 'unknownDate', postingId: 'loose' }] as WorkshopCostView['issues'],
    }
    show(
      <WorkshopCosts
        costs={costs}
        rows={rows}
        zone="Europe/Berlin"
        query={{ gear: 'bike', from: '2025-01-01' }}
        onReview={review}
      />,
    )
    const group = screen.getByRole('region', { name: 'Ohne Datum' })
    expect(group.querySelector('[data-posting="loose"]')).not.toBeNull()
    expect(group.querySelector('[data-posting="dated"]')).toBeNull()
    expect(group).toHaveTextContent('zählen deshalb in keinem Zeitraum mit')
    // The listed sum stays the dated one; the issue links to the undated posting.
    expect(screen.getByText('Summe').nextElementSibling).toHaveTextContent('60,00')
    expect(screen.getByRole('button', { name: 'Buchung prüfen' })).toBeInTheDocument()
  })

  it('shows no split when the postings do not add up to the reported total', () => {
    const costs = {
      ...base,
      totals: [currencyTotal('EUR', '100')],
      postings: [
        { id: 'p', kind: 'service', state: 'booked', target, payerGearId: 'bike', at, amount: '60', currency: 'EUR' },
        { id: 'undated', kind: 'service', state: 'booked', target, payerGearId: 'bike', amount: '40', currency: 'EUR' },
      ] as CostPosting[],
    }
    show(
      <WorkshopCosts
        costs={costs}
        rows={rows}
        zone="Europe/Berlin"
        query={{ gear: 'bike', from: '2025-01-01' }}
        onReview={review}
      />,
    )
    expect(within(screen.getByRole('region', { name: 'Ausgaben' })).queryAllByRole('listitem')).toHaveLength(0)
  })

  describe('period comparison', () => {
    const usage = (value: number, certainty: 'exact' | 'estimate' | 'minimum' = 'exact', minimum = value) => ({
      value,
      minimum,
      complete: certainty === 'exact',
      estimated: certainty === 'estimate',
      provisional: false,
      conflict: false,
      certainty,
      historyGap: certainty !== 'exact',
      missingReadings: 0,
    })
    const period = (
      from: string,
      through: string,
      values: Record<string, ReturnType<typeof usage>>,
      totals: ReturnType<typeof currencyTotal>[] = [],
    ) => ({
      period: { from, through },
      start: `${from}T00:00:00Z`,
      end: `${through}T00:00:00Z`,
      calendarDays: 79,
      usage: values,
      costs: {
        totals,
        postings: totals.map(({ currency }) => ({ id: currency })),
        relatedPurchases: [],
        issues: [],
      },
    })
    const asked = {
      gear: 'bike',
      from: '2025-01-01',
      through: '2025-03-20',
      secondFrom: '2024-01-01',
      secondThrough: '2024-02-29',
    }
    const answer = (
      first: Record<string, ReturnType<typeof usage>>,
      second: Record<string, ReturnType<typeof usage>>,
    ) =>
      api.mockResolvedValue({
        costs: {
          ...base,
          periods: [period('2025-01-01', '2025-03-20', first), period('2024-01-01', '2024-02-29', second)],
        },
      })
    const cells = (name: string) => [
      ...(screen.getByRole('rowheader', { name }).closest('tr')?.querySelectorAll('td') ?? []),
    ]

    it('compares two periods without touching the page range and shows the difference', async () => {
      answer({ distance_m: usage(30000) }, { distance_m: usage(50000) })
      show(
        <WorkshopComparisons
          rows={rows}
          zone="Europe/Berlin"
          query={{ gear: 'bike', from: '2025-01-01', through: '2025-03-20' }}
        />,
      )
      const apply = screen.getByRole('button', { name: 'Vergleichen' })
      fireEvent.change(screen.getAllByLabelText(/^Von$/i)[1], { target: { value: '2024-01-01' } })
      fireEvent.change(screen.getAllByLabelText(/^Bis$/i)[1], { target: { value: '2023-12-31' } })
      expect(apply).toBeDisabled()
      fireEvent.change(screen.getAllByLabelText(/^Bis$/i)[1], { target: { value: '2024-02-29' } })
      fireEvent.click(apply)
      expect(await screen.findByText('Differenz (1 − 2)')).toBeTruthy()
      const path = String(api.mock.calls.at(-1)?.[0])
      expect(path).toContain('view=compare')
      expect(path).toContain('from=2025-01-01')
      expect(path).toContain('secondFrom=2024-01-01')
      expect(path).toContain('secondThrough=2024-02-29')
      expect(cells('Distanz').at(-1)?.textContent).toMatch(/^−20(,0)?\skm$/)
    })

    it.each([
      [
        'subject',
        () =>
          fireEvent.change(screen.getByRole('combobox', { name: 'Ausrüstung oder Teil' }), {
            target: { value: 'part:chain' },
          }),
      ],
      ['date', () => fireEvent.change(screen.getAllByLabelText(/^Von$/i)[0], { target: { value: '2025-01-02' } })],
      ['calendar comparison', () => fireEvent.click(screen.getByRole('button', { name: /^Dieses Jahr bis heute/ }))],
    ])('takes the result away once another %s is chosen', async (_, edit) => {
      answer({ distance_m: usage(30000) }, { distance_m: usage(50000) })
      show(<WorkshopComparisons rows={rows} zone="Europe/Berlin" query={asked} />)
      expect(await screen.findByRole('table')).toBeTruthy()
      edit()
      expect(screen.queryByRole('table')).toBeNull()
    })

    it('gives no difference against a lower bound and shows the proven part of an estimate', async () => {
      answer(
        { distance_m: usage(30000, 'minimum'), elevation_gain_m: usage(900, 'estimate', 700) },
        { distance_m: usage(50000, 'minimum'), elevation_gain_m: usage(400) },
      )
      show(<WorkshopComparisons rows={rows} zone="Europe/Berlin" query={asked} />)
      await screen.findByRole('table')
      const [first, , difference] = cells('Distanz')
      expect(first).toHaveTextContent('≥ 30')
      expect(difference.textContent).toBe('—')
      expect(screen.getByText(/^Ohne Differenz/)).toBeTruthy()
      const [estimate, , climbed] = cells('Höhenmeter')
      expect(estimate).toHaveTextContent(/≈ 900.*Belegt sind mindestens 700/)
      expect(climbed.textContent).toMatch(/^≈ \+500/)
    })

    it('sets the costs of each currency into the same columns', async () => {
      api.mockResolvedValue({
        costs: {
          ...base,
          periods: [
            period('2025-01-01', '2025-03-20', {}, [
              { ...currencyTotal('EUR', '20.1'), perKm: '0.02' as never },
              { ...currencyTotal('CHF', '5'), complete: false },
            ]),
            period('2024-01-01', '2024-02-29', {}, [{ ...currencyTotal('EUR', '50.3'), perKm: '0.05' as never }]),
          ],
        },
      })
      show(<WorkshopComparisons rows={rows} zone="Europe/Berlin" query={asked} />)
      await screen.findByRole('table')
      const texts = (name: string) => cells(name).map(cell => cell.textContent?.replaceAll('\u00a0', ' '))
      expect(texts('Kosten (EUR)')).toEqual(['20,10 €', '50,30 €', '−30,20 €'])
      expect(texts('Pro 100 km (EUR)')).toEqual(['2,00 €', '5,00 €', '−3,00 €'])
      // Bookings in another currency only: whether francs were spent is not known.
      expect(texts('Kosten (CHF)')).toEqual(['5,00 CHFNur bekannte Beträge', '—', '—'])
    })

    it('counts a period without any booking as no costs', async () => {
      api.mockResolvedValue({
        costs: {
          ...base,
          periods: [
            period('2025-01-01', '2025-03-20', {}, [currencyTotal('EUR', '20')]),
            period('2024-01-01', '2024-02-29', {}),
          ],
        },
      })
      show(<WorkshopComparisons rows={rows} zone="Europe/Berlin" query={asked} />)
      await screen.findByRole('table')
      expect(cells('Kosten').map(cell => cell.textContent?.replaceAll('\u00a0', ' '))).toEqual([
        '20,00 €',
        '0,00 €',
        '+20,00 €',
      ])
    })

    it('writes out the chosen dates in the language of the page before comparing', () => {
      show(<WorkshopComparisons rows={rows} zone="Europe/Berlin" query={asked} />)
      expect(screen.getByText('1. Januar 2025 bis 20. März 2025')).toBeTruthy()
      fireEvent.change(screen.getAllByLabelText(/^Bis$/i)[1], { target: { value: '2024-02-28' } })
      expect(screen.getByText('1. Januar 2024 bis 28. Februar 2024')).toBeTruthy()
    })
  })

  describe('part comparison', () => {
    const reading = (value: number, certainty: 'exact' | 'minimum' = 'exact') => ({
      value,
      minimum: value,
      complete: certainty === 'exact',
      estimated: false,
      provisional: false,
      conflict: false,
      certainty,
      historyGap: certainty !== 'exact',
      missingReadings: 0,
    })
    const life = (partId: string, typeId: string, more: object = {}) => ({
      partId,
      typeId,
      status: 'active',
      completed: false,
      complete: true,
      mountedSeconds: 3600 * 5,
      positions: null,
      usage: { distance_m: reading(1000) },
      costs: { totals: [], postings: [], relatedPurchases: [], issues: [] },
      ...more,
    })
    const answer = (lives: object[], averages: object[] = [], names = {}) =>
      api.mockResolvedValue({ costs: { ...base, names, lifetimes: { rows: lives, averages } } })
    const chains = [
      life('chain', 'bike.chain', { mountedSeconds: 32_807_352, complete: false }),
      life('worn', 'bike.chain', { status: 'retired', completed: true, end: at }),
    ]
    const average = {
      typeId: 'bike.chain',
      count: 1,
      partIds: ['worn'],
      mountedSeconds: 86_400 * 100,
      usage: { distance_m: 2_000_000 },
      usageCount: { distance_m: 1 },
      costs: [{ currency: 'EUR', amount: '30' }],
    }
    const open = (query: object = { gear: 'bike' }, subjects: readonly CostRow[] = rows) =>
      show(<WorkshopComparisons rows={subjects} zone="Europe/Berlin" query={query} />)

    it('opens without a period, groups the parts by type and filters them', async () => {
      answer([...chains, life('tyre', 'bike.tire')], [average])
      open()
      expect(await screen.findByRole('heading', { name: 'Teile vergleichen' })).toBeTruthy()
      const path = String(api.mock.calls.at(-1)?.[0])
      expect(path).toContain('view=compare')
      expect(path).toContain('gear=bike')
      expect(path).not.toContain('from=')
      const select = screen.getByLabelText('Teileart') as HTMLSelectElement
      expect([...select.options].map(option => option.textContent)).toEqual(['Alle Teilearten', 'Kette', 'Reifen'])
      expect(screen.getByText(/Ø Montagedauer 100\sTg\./)).toBeTruthy()
      expect(screen.getByText(/^380\sTg\.$/)).toBeTruthy()
      fireEvent.change(select, { target: { value: 'bike.tire' } })
      expect(screen.queryByText(/Ø Montagedauer/)).toBeNull()
      expect(screen.getAllByText(/^5\sStd\.$/)).toHaveLength(1)
      // Types without a finished life share one note.
      expect(screen.getAllByText(/^In einen Durchschnitt zählen nur/)).toHaveLength(1)
    })

    it('compares front and rear tires as tires, in use first and then the latest', async () => {
      const retired = (id: string, type: string, end: string) =>
        life(id, type, { status: 'retired', completed: true, end })
      answer(
        [
          retired('oldFront', 'bike.front_tire', '2025-01-01T10:00:00Z'),
          retired('newRear', 'bike.rear_tire', '2025-06-01T10:00:00Z'),
          life('mounted', 'bike.front_tire'),
          life('stored', 'bike.tire', { status: 'stored' }),
          life('chain', 'bike.chain'),
        ],
        [
          { ...average, typeId: 'bike.front_tire', partIds: ['oldFront'] },
          { ...average, typeId: 'bike.tire', count: 2, partIds: ['oldFront', 'newRear'] },
        ],
        { oldFront: 'Alt vorn', newRear: 'Neu hinten', mounted: 'Montiert vorn', stored: 'Im Lager' },
      )
      open()
      const select = (await screen.findByLabelText('Teileart')) as HTMLSelectElement
      expect([...select.options].map(option => option.textContent)).toEqual([
        'Alle Teilearten',
        'Kette',
        'Reifen',
        'Reifen · Hinterreifen',
        'Reifen · Vorderreifen',
      ])
      const order = () =>
        [
          ...screen
            .getByText('Position', { selector: 'span' })
            .closest('div')!
            .parentElement!.querySelectorAll('ul > li'),
        ]
          .map(item => item.querySelector('p')?.textContent)
          .filter(Boolean)
      fireEvent.change(select, { target: { value: 'bike.tire' } })
      expect(order()).toEqual(['Montiert vorn', 'Im Lager', 'Neu hinten', 'Alt vorn'])
      expect(screen.getByText('Durchschnitt aus 2 abgeschlossenen Teilen')).toBeTruthy()
      fireEvent.change(select, { target: { value: 'bike.front_tire' } })
      expect(order()).toEqual(['Montiert vorn', 'Alt vorn'])
      expect(screen.getByText('Durchschnitt aus 1 abgeschlossenen Teil')).toBeTruthy()
    })

    it('puts the types with something to compare first and folds the ones with a single part', async () => {
      const group = (label: string) => screen.getByText(label, { selector: 'summary > span' }).closest('details')!
      const fold = () => screen.queryByText(/mit nur einem Teil$/)?.closest('details') ?? null
      answer([life('chain', 'bike.chain'), life('front', 'bike.tire'), life('rear', 'bike.tire')])
      open()
      const line = await screen.findByText('1 Teileart mit nur einem Teil')
      expect(fold()).not.toHaveAttribute('open')
      expect(fold()).toContainElement(group('Kette'))
      expect(group('Reifen').compareDocumentPosition(line)).toBe(Node.DOCUMENT_POSITION_FOLLOWING)
      // Choosing the type shows its one part as before.
      fireEvent.change(screen.getByLabelText('Teileart'), { target: { value: 'bike.chain' } })
      expect(fold()).toBeNull()
      expect(group('Kette')).toHaveAttribute('open')
      cleanup()
      // An average is worth comparing with, whatever the number of parts.
      answer(
        [life('worn', 'bike.chain', { status: 'retired', completed: true, end: at }), life('tyre', 'bike.tire')],
        [average],
      )
      open()
      await screen.findByText('1 Teileart mit nur einem Teil')
      expect(fold()).toContainElement(group('Reifen'))
      expect(fold()).not.toContainElement(group('Kette'))
      cleanup()
      // Nothing to compare at all: the list stays open.
      answer([life('chain', 'bike.chain'), life('tyre', 'bike.tire')])
      open()
      await screen.findByText('2 Teilearten mit nur einem Teil')
      expect(fold()).toHaveAttribute('open')
    })

    it('marks unfinished and incomplete lives and names the parts behind the average', async () => {
      answer(chains, [{ ...average, count: 2, partIds: ['worn', 'older'] }], {
        worn: 'Kette alt',
        older: 'Kette davor',
      })
      open()
      const running = (await screen.findByText('Noch nicht abgeschlossen')).closest('li') as HTMLElement
      expect(within(running).getByText('Historie unvollständig')).toBeTruthy()
      const ended = screen.getByText('Ausgemustert').closest('li') as HTMLElement
      expect(within(ended).queryByText('Noch nicht abgeschlossen')).toBeNull()
      expect(within(ended).getAllByText(/Kette alt/).length).toBeGreaterThan(0)
      expect(screen.getByText('Durchschnitt aus 2 abgeschlossenen Teilen')).toBeTruthy()
      expect(screen.getByText('Eingerechnet: Kette alt und Kette davor')).toBeTruthy()
      // One of the two knows its distance, so the average cannot relate to it.
      expect(screen.getAllByText('1 von 2 Teilen').length).toBeGreaterThan(0)
      expect(screen.getByText('Pro 100 km').nextElementSibling?.textContent).toBe('—')
    })

    it('names the positions of a part instead of showing their keys', async () => {
      answer([
        life('chain', 'bike.chain', { positions: [{ partId: 'chain', gearId: 'bike', position: 'chain', start: at }] }),
      ])
      open()
      expect(await screen.findByText('Pendlerfahrrad · Kette')).toBeTruthy()
    })

    it('compares the parts of one or all equipment across the account', async () => {
      answer(chains)
      open({}, [...rows, { target: { kind: 'gear', id: 'second' }, name: 'Rennrad' }])
      expect(await screen.findByText('Ausgemustert')).toBeTruthy()
      expect(String(api.mock.calls.at(-1)?.[0])).not.toContain('gear=')
      fireEvent.change(screen.getByRole('combobox', { name: 'Ausrüstung' }), { target: { value: 'second' } })
      await waitFor(() => expect(String(api.mock.calls.at(-1)?.[0])).toContain('gear=second'))
    })

    it('shows the position the comparison is limited to and takes it away', async () => {
      const clear = vi.fn()
      answer(chains)
      show(
        <WorkshopComparisons
          rows={rows}
          zone="Europe/Berlin"
          query={{ gear: 'bike', position: 'chain' }}
          onPositionClear={clear}
        />,
      )
      fireEvent.click(await screen.findByRole('button', { name: 'Position: Kette Filter entfernen' }))
      expect(clear).toHaveBeenCalledOnce()
    })

    it('leaves the section out for equipment without parts', async () => {
      answer([])
      open()
      await waitFor(() => expect(api).toHaveBeenCalled())
      expect(screen.queryByRole('heading', { name: 'Teile vergleichen' })).toBeNull()
    })
  })

  it('groups the comparison subjects into equipment and part types', () => {
    const subjects = [
      { target: { kind: 'part', id: 'tyre' }, name: 'Reifen vorne', typeKey: 'bike.tire' },
      { target, name: 'Pendlerfahrrad' },
      { target: part, name: 'Kette', typeKey: 'bike.chain' },
      { target: { kind: 'part', id: 'misc' }, name: 'Klingel' },
    ]
    show(<WorkshopComparisons rows={subjects} zone="Europe/Berlin" query={{}} />)
    const picker = screen.getByRole('combobox', { name: 'Ausrüstung oder Teil' })
    const groups = [...picker.querySelectorAll('optgroup')].map(group => [
      group.label,
      [...group.querySelectorAll('option')].map(option => option.textContent),
    ])
    expect(groups).toEqual([
      ['Ausrüstung', ['Pendlerfahrrad']],
      ['Kette', ['Kette']],
      ['Reifen', ['Reifen vorne']],
      ['Weitere Teile', ['Klingel']],
    ])
  })

  it('tells equipment of the same name apart in the comparison subjects', () => {
    const subjects = [
      { target, name: 'Pendler', model: 'Stadt 1' },
      { target: { kind: 'gear', id: 'second' }, name: 'Pendler', model: 'Stadt 2' },
    ]
    show(<WorkshopComparisons rows={subjects} zone="Europe/Berlin" query={{}} />)
    const picker = screen.getByRole('combobox', { name: 'Ausrüstung oder Teil' })
    expect([...picker.querySelectorAll('optgroup option')].map(option => option.textContent)).toEqual([
      'Pendler · Stadt 1',
      'Pendler · Stadt 2',
    ])
  })
})
