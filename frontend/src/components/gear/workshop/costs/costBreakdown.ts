import { parseCurrency } from '@/lib/currency'
import type { CostPosting, CurrencyCost } from '@/api/workshop'

export const costCategories = ['purchase', 'parts', 'service', 'other'] as const
export type CostCategory = (typeof costCategories)[number]
export type CategorySums = Record<CostCategory, bigint>

// Amounts are decimal strings with up to 18 fraction digits; integer arithmetic keeps sums exact.
const SCALE = 18

export function toUnits(amount: string | undefined) {
  if (amount === undefined || !/^\d+(?:\.\d+)?$/.test(amount)) return undefined
  const [whole, fraction = ''] = amount.split('.')
  if (fraction.length > SCALE) return undefined
  return BigInt(whole + fraction.padEnd(SCALE, '0'))
}

export function unitsToAmount(units: bigint) {
  const digits = units.toString().padStart(SCALE + 1, '0')
  const fraction = digits.slice(-SCALE).replace(/0+$/, '')
  const whole = digits.slice(0, -SCALE)
  return fraction ? `${whole}.${fraction}` : whole
}

function costCategory(posting: CostPosting): CostCategory {
  if (posting.kind === 'service') return 'service'
  if (posting.kind === 'purchase') return posting.target?.kind === 'part' ? 'parts' : 'purchase'
  return 'other'
}

/** The amount a posting adds to a sum; nothing without a booked amount in a valid currency. */
function countedAmount(posting: CostPosting) {
  const currency = posting.currency && parseCurrency(posting.currency)
  const units = toUnits(posting.amount)
  return posting.state === 'booked' && currency && units !== undefined ? { currency, units } : undefined
}

/** Whether a sum of the postings misses a price or currency. Included work costs nothing extra and misses none. */
export function isPartialSum(postings: readonly CostPosting[], bounded: boolean) {
  return postings.some(posting => posting.state !== 'included' && !(bounded && !posting.at) && !countedAmount(posting))
}

/**
 * Sums the postings the report counts in its totals: booked amounts in a valid currency, and, for a bounded
 * range, only those with a booking date.
 */
export function sumPostings(postings: readonly CostPosting[] | null | undefined, bounded: boolean) {
  const sums = new Map<string, CategorySums>()
  for (const posting of postings ?? []) {
    const counted = countedAmount(posting)
    if (!counted || (bounded && !posting.at)) continue
    const entry = sums.get(counted.currency) ?? { purchase: 0n, parts: 0n, service: 0n, other: 0n }
    entry[costCategory(posting)] += counted.units
    sums.set(counted.currency, entry)
  }
  return sums
}

export function categoryTotal(sums: CategorySums) {
  return costCategories.reduce((sum, category) => sum + sums[category], 0n)
}

/** The split of one currency total, or nothing when the postings do not add up to the reported total. */
export function breakdownOf(total: CurrencyCost, sums: ReadonlyMap<string, CategorySums>) {
  const entry = sums.get(total.currency)
  if (!entry || categoryTotal(entry) !== toUnits(total.amount) || categoryTotal(entry) === 0n) return undefined
  return entry
}
