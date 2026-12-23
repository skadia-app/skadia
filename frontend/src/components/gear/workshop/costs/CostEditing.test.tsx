import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen } from '@testing-library/react'
import type { ReactNode } from 'react'
import { beforeEach, expect, it, vi } from 'vitest'
import type { CostPosting, WorkshopCostView } from '@/api/workshop'
import { i18n } from '@/i18n/i18n'
import { AttachEvidence } from './CostDecisions'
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

it('says why a receipt cannot be attached to a booking', () => {
  const ledger = { ...base, postings: [{ ...booking, receiptIds: ['invoice'] }] }
  show(
    <AttachEvidence receiptId="invoice" ledger={ledger} rows={rows} zone={zone} onReview={review} onClose={vi.fn()} />,
  )
  expect(confirm()).toHaveAccessibleDescription('Wähle eine Buchung aus.')
  assign('Buchung', 'booking')
  expect(confirm()).toHaveAccessibleDescription('Der Beleg gehört schon zu dieser Buchung.')
})
