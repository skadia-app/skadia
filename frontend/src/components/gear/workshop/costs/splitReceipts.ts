import { useWorkshop, type CostReceipt } from '@/api/workshop'
import { bookedShares, openRest } from './ledgerCommands'

export interface SplitRest {
  amount: string
  currency?: string
  /** No booking has a share any more, so the receipt can also be booked in one piece. */
  unshared: boolean
}

/**
 * Tells what is not booked of a split receipt, e.g. after one of its shares was cancelled; nothing for other receipts,
 * for used up ones and until it is known. The shares can count towards different equipment, so only the bookings of
 * the whole account tell.
 */
export function useSplitRest(receipts: readonly CostReceipt[] | null | undefined, exceptPosting?: string) {
  const account = useWorkshop({ view: 'costs' }, !!receipts?.some(receipt => receipt.split))
  const costs = account.data?.costs
  return (id: string): SplitRest | undefined => {
    const receipt = costs?.receipts?.find(item => item.id === id)
    if (!receipt) return undefined
    const postings = (costs?.postings ?? []).filter(posting => posting.id !== exceptPosting)
    const amount = openRest(receipt, postings)
    if (!amount) return undefined
    return { amount, currency: receipt.currency, unshared: !bookedShares(receipt.id, postings).length }
  }
}
