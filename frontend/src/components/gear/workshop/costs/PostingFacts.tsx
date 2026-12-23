import { useTranslation } from 'react-i18next'
import type { GearDocument } from '@/api/types'
import type { CostPosting, CostReceipt } from '@/api/workshop'
import { parseCurrency } from '@/lib/currency'
import { mutedClass } from '../controls'
import { partDate } from '../dates'
import { nameOf } from '../rows'
import { useCostName } from './costNames'
import { formatBareAmount, formatCostAmount } from './ledgerCommands'
import { usePostingItem } from './PostingEditor'
import { ReceiptLinks } from './ReceiptControls'
import type { CostRow } from './types'

/** A booked amount whose currency is missing or invalid, typically a price taken over from older records. */
export function withoutCurrency(posting: Pick<CostPosting, 'amount' | 'currency'>) {
  return posting.amount !== undefined && !(posting.currency && parseCurrency(posting.currency))
}

/** The amount of a booking in the notation of the language; without a currency it says so. */
export function useAmountText() {
  const { t, i18n } = useTranslation()
  return (posting: Pick<CostPosting, 'amount' | 'currency'>) =>
    withoutCurrency(posting)
      ? t('workshop.costs.postings.bareAmount', { amount: formatBareAmount(posting.amount, i18n.language) })
      : formatCostAmount(posting.amount, posting.currency, i18n.language)
}

/** What a posting says in words: its item, what it counts towards, its date and its amount or state. */
export function usePostingFacts(posting: CostPosting, rows: readonly CostRow[], zone: string) {
  const { t, i18n } = useTranslation()
  const costName = useCostName()
  const amountText = useAmountText()
  const itemName = usePostingItem(rows)
  const payer = rows.find(row => row.target.kind === 'gear' && row.target.id === posting.payerGearId)
  const bare = withoutCurrency(posting)
  const payerLabel = payer
    ? nameOf(payer)
    : posting.storage
      ? t('workshop.costs.fields.stock')
      : posting.payerGearId
        ? costName('gear', posting.payerGearId)
        : undefined
  return {
    name: itemName(posting),
    // An older price without currency has no payer either; its list explains both once.
    payer: payerLabel ?? (bare ? undefined : t('workshop.costs.issues.unknownPayer')),
    date: posting.at && partDate(posting.at, zone, i18n.language),
    amount:
      posting.state === 'booked' && posting.amount !== undefined
        ? amountText(posting)
        : t(`workshop.costs.states.${posting.state}`),
  }
}

/** The facts of one posting below each other, for comparing it before and after a change. */
export function PostingFacts({
  posting,
  rows,
  zone,
  documents,
  receipts,
}: {
  posting: CostPosting
  rows: readonly CostRow[]
  zone: string
  documents?: readonly GearDocument[]
  /** Names of the receipts and which of them were deleted. */
  receipts?: readonly Pick<CostReceipt, 'id' | 'title' | 'deleted'>[] | null
}) {
  const { t } = useTranslation()
  const { name, payer, date, amount } = usePostingFacts(posting, rows, zone)
  return (
    <div className="min-w-0 space-y-1 text-sm [overflow-wrap:anywhere]">
      <p className={mutedClass}>
        {posting.at ? <time dateTime={posting.at}>{date}</time> : t('workshop.costs.issues.unknownDate')}
        {' · '}
        {t(`workshop.costs.kinds.${posting.kind}`)}
      </p>
      {name && <p className="font-medium">{name}</p>}
      {payer && <p>{t('workshop.costs.postings.paidBy', { payer })}</p>}
      <p className="font-semibold">{amount}</p>
      {posting.fundingPostingId && <p className={mutedClass}>{t('workshop.costs.fields.fundingHelp')}</p>}
      <ReceiptLinks ids={posting.receiptIds} documents={documents} receipts={receipts} />
    </div>
  )
}
