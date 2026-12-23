import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen } from '@testing-library/react'
import type { ComponentProps, ReactNode } from 'react'
import { beforeEach, expect, it, vi } from 'vitest'
import type { CostPosting, WorkshopCostView } from '@/api/workshop'
import { i18n } from '@/i18n/i18n'
import { AttachEvidence } from './CostDecisions'
import { PostingEditor } from './PostingEditor'
import { SplitEditor } from './SplitEditor'
import type { CostRow } from './types'

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => ({ locale: 'de', units: 'metric' }),
  useCurrentUserId: () => 'owner',
  useAccountCurrency: () => 'EUR',
}))
vi.mock('@/api/client', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/client')>()),
  apiClient: vi.fn(async () => ({ costs: null })),
}))
vi.mock('@/api/gear', () => ({
  fetchGear: vi.fn(async () => []),
  fetchGearDocuments: vi.fn(async () => []),
  listComponentDocuments: vi.fn(async () => []),
}))

const target = { kind: 'gear', id: 'bike' } as const
const rows: CostRow[] = [
  { target, name: 'Pendlerfahrrad' },
  { target: { kind: 'part', id: 'chain' }, name: 'Kette' },
]
const at = '2025-03-19T10:00:00Z'
const zone = 'Europe/Berlin'
const booking: CostPosting = {
  id: 'booking',
  target,
  at,
  kind: 'service',
  state: 'booked',
  payerGearId: 'bike',
  amount: '12.5',
  currency: 'EUR',
}
const base: WorkshopCostView = {
  totals: [],
  postings: [booking],
  relatedPurchases: [],
  issues: [],
  receipts: [],
  operations: {},
  receiptOperations: {},
}
const review = vi.fn()

function show(element: ReactNode) {
  return render(<QueryClientProvider client={new QueryClient()}>{element}</QueryClientProvider>)
}
const confirm = () => screen.getByRole('button', { name: 'Änderungen prüfen' })
const assign = (label: string | RegExp, value: string, index = 0) =>
  fireEvent.change(screen.getAllByLabelText(label)[index], { target: { value } })

beforeEach(async () => {
  review.mockClear()
  await i18n.changeLanguage('de')
})

it('keeps the reference to a service entry that was taken over when a receipt is attached', () => {
  const ledger = { ...base, postings: [{ ...booking, serviceId: 'waxed' }], legacyServices: ['waxed'] }
  show(
    <AttachEvidence receiptId="invoice" ledger={ledger} rows={rows} zone={zone} onReview={review} onClose={vi.fn()} />,
  )
  assign('Buchung', 'booking')
  fireEvent.click(confirm())
  const { posting } = review.mock.calls[0][0].at(-1).data.cost
  expect(posting).toMatchObject({ legacyServiceId: 'waxed', receiptIds: ['invoice'] })
  expect(posting).not.toHaveProperty('serviceId')
})

const editor = (props: Partial<ComponentProps<typeof PostingEditor>>) =>
  show(<PostingEditor costs={base} rows={rows} zone={zone} query={{}} onReview={review} onClose={vi.fn()} {...props} />)

it('asks for the date of a booking that never had one instead of dating it today', () => {
  editor({ posting: { ...booking, at: undefined } })
  expect(screen.getByText('Diese Buchung hat bisher kein Datum. Gib an, von wann sie ist.')).toBeInTheDocument()
  expect(confirm()).toBeDisabled()
  expect(confirm()).toHaveAccessibleDescription('Gib ein gültiges Datum und eine gültige Uhrzeit ein.')
  assign('Datum', '2021-05-04')
  fireEvent.click(confirm())
  expect(review.mock.calls[0][0].at(-1).at).toBe('2021-05-03T22:00:00.000Z')
})

it('keeps the time of a dated booking', () => {
  editor({ posting: booking })
  fireEvent.click(confirm())
  expect(review.mock.calls[0][0].at(-1).at).toBe(at)
})

it('says what a new booking still needs', () => {
  editor({ query: { part: 'chain' }, receiptId: 'invoice', documents: [] })
  const reason = (text: string) => expect(confirm()).toHaveAccessibleDescription(text)
  assign('Ausrüstung oder Teil', ':account')
  assign('Buchungsart', 'purchase')
  reason('Gib einen Betrag wie 12,50 ein.')
  assign('Ausrüstung oder Teil', 'part:chain')
  assign('Betrag', '12,5')
  reason('Wähle aus, wozu die Kosten zählen.')
  assign('Kosten zählen zu', 'bike')
  expect(confirm()).toBeEnabled()
})

it('says why a receipt cannot be charged a second time', () => {
  const costs = {
    ...base,
    postings: [{ ...booking, receiptIds: ['invoice'] }],
    receipts: [{ id: 'invoice', amount: '12.5', currency: 'EUR' }],
  }
  editor({ costs, query: { gear: 'bike' }, receiptId: 'invoice' })
  expect(confirm()).toHaveAccessibleDescription(/^Dieser Beleg gehört schon zu einer anderen Buchung\./)
})

it('shows amounts in the notation of the language', () => {
  editor({ posting: booking })
  expect(screen.getByLabelText('Betrag')).toHaveValue('12,50')
  assign('Betrag', '2.000,50')
  fireEvent.click(confirm())
  expect(review.mock.calls[0][0].at(-1).data.cost.posting.amount).toBe('2000.5')
})

it('keeps showing the bookings of a split receipt when its currency changes and names the share', () => {
  const costs = {
    ...base,
    receipts: [{ id: 'invoice', amount: '20', currency: 'USD' }],
    postings: [
      { ...booking, receiptIds: ['invoice'] },
      { ...booking, id: 'charge', kind: 'document' as const, amount: '7.5', chargeReceiptId: 'invoice' },
    ],
  }
  show(
    <SplitEditor
      costs={costs}
      rows={rows}
      zone={zone}
      query={{}}
      receiptId="invoice"
      events={[]}
      onReview={review}
      onClose={vi.fn()}
    />,
  )
  const [first, second] = screen.getAllByLabelText<HTMLSelectElement>('Zuordnen zu')
  expect(first.value).toBe('posting:booking')
  expect(second.value).toBe('posting:charge')
  expect(screen.getAllByLabelText(/^Anteil \(USD\)$/)[0]).toHaveValue('12,50')
  expect(confirm()).toHaveAccessibleDescription('Anteil 1: Die Währung der Buchung passt nicht zur Währung des Belegs.')
})

it('says why a receipt cannot be attached to a booking', () => {
  const ledger = { ...base, postings: [{ ...booking, receiptIds: ['invoice'] }] }
  show(
    <AttachEvidence receiptId="invoice" ledger={ledger} rows={rows} zone={zone} onReview={review} onClose={vi.fn()} />,
  )
  expect(confirm()).toHaveAccessibleDescription('Wähle eine Buchung aus.')
  assign('Buchung', 'booking')
  expect(confirm()).toHaveAccessibleDescription('Der Beleg gehört schon zu dieser Buchung.')
})

it('asks what a receipt was paid for when nothing is chosen yet', () => {
  editor({ receiptId: 'invoice' })
  expect(confirm()).toHaveAccessibleDescription('Wähle eine Ausrüstung oder ein Teil aus.')
})

it('suggests the equipment a part is mounted on as the one its costs count towards', () => {
  const mounted = { ...rows[1], today: { state: 'mounted', gearId: 'bike' } as CostRow['today'] }
  const stored = { target: { kind: 'part', id: 'tire' }, name: 'Reifen' }
  editor({ rows: [rows[0], mounted, stored] })
  const payer = screen.getByLabelText('Kosten zählen zu')
  assign('Ausrüstung oder Teil', 'part:chain')
  expect(payer).toHaveValue('bike')
  assign('Ausrüstung oder Teil', 'part:tire')
  expect(payer).toHaveValue('')
})
