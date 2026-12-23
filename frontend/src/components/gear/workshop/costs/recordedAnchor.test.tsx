import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen } from '@testing-library/react'
import type { ReactNode } from 'react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { CostPosting, WorkshopCostView } from '@/api/workshop'
import { AttachEvidence } from './CostDecisions'
import { PostingEditor } from './PostingEditor'
import { SplitEditor } from './SplitEditor'

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => ({ locale: 'de', units: 'metric' }),
  useCurrentUserId: () => 'owner',
  useAccountCurrency: () => 'EUR',
}))
vi.mock('@/api/gear', () => ({
  fetchGear: vi.fn(async () => []),
  fetchGearDocuments: vi.fn(async () => []),
  listComponentDocuments: vi.fn(async () => []),
}))

const target = { kind: 'gear', id: 'bike' }
const rows = [{ target, name: 'Pendlerfahrrad' }]
const at = '2025-03-19T10:00:00Z'
const anchor = { activityId: 'ride-1', boundary: 'end' } as const
const posting = (id: string, fields?: Partial<CostPosting>): CostPosting => ({
  id,
  kind: 'purchase',
  state: 'booked',
  target,
  payerGearId: target.id,
  at,
  amount: '30',
  currency: 'EUR',
  ...fields,
})
const ledger = (drifted?: boolean): WorkshopCostView => ({
  totals: [],
  postings: [posting('chain', { receiptIds: ['bill'] }), posting('labour', { receiptIds: ['bill'] }), posting('plain')],
  relatedPurchases: [],
  issues: [],
  receipts: [
    { id: 'bill', amount: '60', currency: 'EUR' },
    { id: 'slip', amount: '30', currency: 'EUR' },
  ],
  operations: { chain: 'chain-op', labour: 'labour-op', plain: 'plain-op' },
  receiptOperations: { bill: 'bill-op', slip: 'slip-op' },
  anchors: { chain: { ...anchor, drifted } },
})
const review = vi.fn()

beforeEach(() => review.mockClear())

function show(element: ReactNode) {
  return render(<QueryClientProvider client={new QueryClient()}>{element}</QueryClientProvider>)
}

function submit() {
  fireEvent.click(screen.getByRole('button', { name: 'Änderungen prüfen' }))
  return review.mock.calls[0][0]
}

describe('postings recorded at an activity', () => {
  it.each([
    [undefined, anchor],
    [true, undefined],
  ])('lets a corrected amount keep the activity unless it has been moved (moved: %s)', (drifted, kept) => {
    const costs = ledger(drifted)
    show(
      <PostingEditor
        rows={rows}
        costs={costs}
        posting={costs.postings![0]}
        zone="Europe/Berlin"
        query={{}}
        onReview={review}
        onClose={vi.fn()}
      />,
    )
    fireEvent.change(screen.getByRole('textbox', { name: /^Betrag/ }), { target: { value: '32' } })
    expect(!!screen.queryByText(/veralteten Aktivitätsbezug/)).toBe(!!drifted)
    const change = submit().at(-1)
    expect(change).toMatchObject({ at, supersedes: 'chain-op', data: { cost: { posting: { amount: '32' } } } })
    expect(change.data.anchor).toEqual(kept)
  })

  it('keeps the activity when a receipt is split', () => {
    const costs = ledger()
    show(
      <SplitEditor
        costs={costs}
        rows={rows}
        zone="Europe/Berlin"
        query={{}}
        receiptId="bill"
        onReview={review}
        onClose={vi.fn()}
      />,
    )
    const [, chain, labour] = submit()
    expect(chain).toMatchObject({ at, supersedes: 'chain-op' })
    expect(chain.data.anchor).toEqual(anchor)
    expect(labour.data.anchor).toBeUndefined()
  })

  it('keeps the activity when a receipt is linked', () => {
    show(
      <AttachEvidence
        receiptId="slip"
        ledger={ledger()}
        rows={rows}
        zone="Europe/Berlin"
        onReview={review}
        onClose={vi.fn()}
      />,
    )
    fireEvent.change(screen.getByRole('combobox'), { target: { value: 'chain' } })
    const [change] = submit()
    expect(change).toMatchObject({ at, data: { anchor, cost: { posting: { receiptIds: ['slip'] } } } })
  })
})
