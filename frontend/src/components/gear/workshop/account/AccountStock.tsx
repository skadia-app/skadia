import type { ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { useWorkshop, type CostPosting, type WorkshopRow } from '@/api/workshop'
import { useCurrencyOrder } from '../costs/currencyOrder'
import { formatCostAmount } from '../costs/ledgerCommands'
import type { WorkshopPartChange } from '../partPresentation'
import { inlineLinkClass } from '../controls'
import { partDate } from '../dates'
import type { PartPlace } from '../partPlace'
import { Parts, type PartsProps } from '../Parts'
import type { useWorkshopSelection } from '../selection'
import { stockPurchaseSummary } from './stockPurchases'
import { nameOf } from '../rows'
import { LoadFailed, Loading } from '../readState'

export interface AccountStockProps {
  zone: string
  rows: readonly WorkshopRow[]
  inventoryPending?: boolean
  selection: ReturnType<typeof useWorkshopSelection>
  selectedPartId?: string | null
  onSelect: (id: string | null) => void
  place: PartPlace
  onPlaceChange: (place: PartPlace) => void
  onChange?: WorkshopPartChange
  onCare?: PartsProps['onCare']
  retryParts?: () => void
  maintenanceFor?: PartsProps['maintenanceFor']
  equipmentNames?: ReadonlyMap<string, string>
  renderImage?: (part: WorkshopRow) => ReactNode
}

/** All parts of the account with the choice where they are, and below them the purchases for the stock. */
export function AccountStock({ zone, rows, inventoryPending, selection, ...parts }: AccountStockProps) {
  return (
    <div className="space-y-4">
      <Parts
        query={{ view: 'inventory', kind: 'part' }}
        selection={selection}
        parts={inventoryPending ? undefined : rows}
        {...parts}
      />
      <StockPurchases zone={zone} rows={rows} selection={selection} onSelect={parts.onSelect} />
    </div>
  )
}

function StockPurchases({
  zone,
  rows,
  selection,
  onSelect,
}: Pick<AccountStockProps, 'zone' | 'rows' | 'selection' | 'onSelect'>) {
  const { t, i18n } = useTranslation()
  const costs = useWorkshop({ view: 'costs', section: 'items', limit: 1, ...selection.range }, selection.rangeValid)
  const order = useCurrencyOrder()
  const summary = stockPurchaseSummary(costs.data?.costs)
  const itemName = ({ target }: CostPosting) => {
    if (!target?.id || target.kind === 'account') return t('workshop.stock.purchases.unassigned')
    // The list above loads page by page; the report names the items of all its bookings.
    const fallback = target.kind === 'gear' ? 'unknownGear' : 'unknownPart'
    return costs.data?.costs?.names?.[target.id] || t(`workshop.costs.fields.${fallback}`)
  }
  const parts = new Map(rows.filter(row => row.target.kind === 'part').map(row => [row.target.id, row]))
  const total = summary.totals.length
    ? [...summary.totals]
        .sort((a, b) => order(a.currency, b.currency))
        .map(item => formatCostAmount(item.amount, item.currency, i18n.language))
        .join(' · ')
    : formatCostAmount('0', undefined, i18n.language)

  if (costs.isPending && selection.rangeValid) {
    return <Loading text={t('workshop.stock.purchases.loading')} />
  }
  if (costs.isError) {
    return <LoadFailed text={t('workshop.stock.purchases.failed')} onRetry={costs.refetch} />
  }
  // Without any stock purchase there is nothing to sum up; the parts list above says the rest.
  if (!costs.data || !summary.purchases.length) return null
  return (
    <details className="text-sm">
      <summary className="cursor-pointer rounded font-semibold focus-visible:outline-2 focus-visible:outline-accent-DEFAULT">
        {t('workshop.stock.purchases.summary', { total })}
        {!summary.complete && (
          <span className="ms-2 text-xs font-normal text-neutral-500 dark:text-neutral-400">
            {t('workshop.costs.postings.partialTotal')}
          </span>
        )}
      </summary>
      <div className="mt-2 space-y-2 rounded-xl border border-neutral-200 px-4 py-3 dark:border-neutral-800">
        <p className="text-xs text-neutral-600 dark:text-neutral-400">{t('workshop.stock.purchases.help')}</p>
        <ul className="divide-y divide-neutral-200 dark:divide-neutral-800">
          {summary.purchases.map(posting => {
            const part = posting.target?.kind === 'part' ? parts.get(posting.target.id) : undefined
            const name = part ? nameOf(part) : itemName(posting)
            return (
              <li key={posting.id} className="flex flex-wrap items-baseline gap-x-3 gap-y-0.5 py-1.5">
                <span className="w-24 shrink-0 text-xs text-neutral-500 tabular-nums dark:text-neutral-400">
                  {posting.at ? partDate(posting.at, zone, i18n.language) : t('workshop.stock.purchases.undated')}
                </span>
                {part ? (
                  <button
                    type="button"
                    className={`min-w-0 wrap-anywhere text-start font-medium ${inlineLinkClass}`}
                    onClick={() => onSelect(part.target.id)}
                  >
                    {name}
                  </button>
                ) : (
                  <span className="min-w-0 wrap-anywhere font-medium">{name}</span>
                )}
                <span className="ms-auto font-semibold tabular-nums">
                  {posting.state === 'booked' && posting.amount !== undefined
                    ? formatCostAmount(posting.amount, posting.currency, i18n.language)
                    : t(`workshop.costs.states.${posting.state}`)}
                </span>
              </li>
            )
          })}
        </ul>
      </div>
    </details>
  )
}
