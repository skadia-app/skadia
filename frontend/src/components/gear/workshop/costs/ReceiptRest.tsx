import type { ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { useWorkshop, type CostImpact, type CostReceipt } from '@/api/workshop'
import { mutedClass } from '../controls'
import { LoadFailed } from '../readState'
import { formatCostAmount, openRest } from './ledgerCommands'

/**
 * Says how much of a split receipt is not booked, e.g. after one of its shares was cancelled. The shares can count
 * towards different equipment, so only the bookings of the whole account tell.
 */
export function ReceiptRest({
  id,
  changed,
  impact,
  children,
}: {
  id: string
  /** The receipt as a change under review leaves it. */
  changed?: CostReceipt
  /** What a change under review does to the bookings. */
  impact?: readonly CostImpact[]
  /** Names the receipt where nothing else does. */
  children?: ReactNode
}) {
  const { t, i18n } = useTranslation()
  const account = useWorkshop({ view: 'costs' })
  const costs = account.data?.costs
  if (!costs) {
    if (!account.isError) return null
    return (
      <div className="text-sm">
        {children}
        <LoadFailed text={t('workshop.costs.split.restFailed')} onRetry={account.refetch} />
      </div>
    )
  }
  const receipt = changed ?? costs.receipts?.find(item => item.id === id)
  const replaced = new Set(impact?.map(change => change.postingId))
  const rest = openRest(receipt, [
    ...(costs.postings ?? []).filter(posting => !replaced.has(posting.id)),
    ...(impact ?? []).flatMap(change => change.after ?? []),
  ])
  if (!rest) return null
  return (
    <div className="text-sm">
      {children}
      <p className={mutedClass}>
        {t('workshop.costs.split.remaining', { amount: formatCostAmount(rest, receipt?.currency, i18n.language) })}
      </p>
    </div>
  )
}
