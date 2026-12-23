import type { CostPosting, CostReport } from '@/api/workshop'
import { categoryTotal, isPartialSum, sumPostings, unitsToAmount } from '../costs/costBreakdown'

export interface StockPurchaseSummary {
  /** Exact sums of the booked stock purchases per currency, sorted by code. */
  totals: { currency: string; amount: string }[]
  /** False when a dated stock purchase has no usable price or currency. */
  complete: boolean
  /** Stock purchases of the report, newest first; undated ones last. */
  purchases: CostPosting[]
}

/**
 * Stock purchases are purchases paid from the stock rather than by equipment.
 * They keep that payer after mounting, so the sum covers all of them. A bounded
 * report lists undated purchases apart from its postings and leaves them out of
 * its totals; the sum does the same and lists them last. Unknown prices and
 * currencies mark the sum incomplete.
 */
export function stockPurchaseSummary(report: CostReport | undefined): StockPurchaseSummary {
  const stock = (posting: CostPosting) => posting.kind === 'purchase' && posting.storage && posting.state !== 'included'
  const purchases = (report?.postings ?? []).filter(stock)
  const undated = (report?.undated ?? []).filter(stock)
  const sums = [...sumPostings(purchases, false)]
  return {
    totals: sums
      .sort(([a], [b]) => a.localeCompare(b))
      .map(([currency, entry]) => ({ currency, amount: unitsToAmount(categoryTotal(entry)) })),
    complete: !isPartialSum(purchases, false),
    purchases: [...purchases, ...undated].sort(
      (a, b) => (b.at ?? '').localeCompare(a.at ?? '') || a.id.localeCompare(b.id),
    ),
  }
}
