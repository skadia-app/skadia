import { useTranslation } from 'react-i18next'
import type { GearDocument } from '@/api/types'
import type { CostImpact, CostReceipt, WorkshopOperation, WorkshopPreview } from '@/api/workshop'
import { mutedClass } from '../controls'
import { CostNames } from './costNames'
import { formatCostAmount } from './ledgerCommands'
import { PostingFacts } from './PostingFacts'
import { ReceiptLinks } from './ReceiptControls'
import { ReceiptRest } from './ReceiptRest'
import { nameOf } from '../rows'
import type { CostRow } from './types'

export function CostImpactView({
  impact,
  operations,
  rows,
  zone,
  documents,
  receiptTitles,
  names,
}: {
  impact?: readonly CostImpact[] | null
  operations?: readonly WorkshopOperation[] | null
  rows: readonly CostRow[]
  zone: string
  documents?: readonly GearDocument[]
  /** Names of the receipts the preview refers to, by id. */
  receiptTitles?: Readonly<Record<string, string>>
  /** Names of the equipment and parts the bookings refer to, by id; also of those the change creates. */
  names?: WorkshopPreview['names']
}) {
  const { t, i18n } = useTranslation()
  const named = Object.entries(receiptTitles ?? {}).map(([id, title]) => ({ id, title }))
  const receipts = (operations ?? []).flatMap(operation => {
    const cost = operation.data?.cost
    if (operation.kind !== 'cost' || !cost || typeof cost !== 'object' || !('receipt' in cost) || !cost.receipt)
      return []
    return [cost.receipt as CostReceipt]
  })
  if (!impact?.length && !receipts.length) return null
  const touched = new Set(
    impact?.flatMap(({ before, after }) => [before, after].flatMap(item => item?.receiptIds ?? [])),
  )
  return (
    <CostNames value={new Map(Object.entries(names ?? {}).map(([id, item]) => [id, nameOf(item)]))}>
      <section className="space-y-2">
        <h3 className="text-sm font-medium">{t('workshop.costs.impact.title')}</h3>
        {receipts.length > 0 && (
          <ul className="space-y-2">
            {receipts.map(receipt => (
              <li key={receipt.id} className="text-sm">
                <ReceiptLinks ids={[receipt.id]} documents={documents} receipts={named} />
                {receipt.split && (
                  <p>
                    {t('workshop.costs.receipts.split')} ·{' '}
                    {formatCostAmount(receipt.amount, receipt.currency, i18n.language)}
                  </p>
                )}
              </li>
            ))}
          </ul>
        )}
        {[...touched].map(id => (
          <ReceiptRest key={id} id={id} changed={receipts.find(receipt => receipt.id === id)} impact={impact ?? []}>
            <ReceiptLinks ids={[id]} documents={documents} receipts={named} />
          </ReceiptRest>
        ))}
        {impact?.map(change => (
          <dl
            key={change.postingId}
            className="grid gap-3 border-t border-neutral-200 py-2 dark:border-neutral-800 sm:grid-cols-2"
          >
            <div className="space-y-1">
              <dt className={mutedClass}>{t('workshop.changes.preview.before')}</dt>
              <dd>
                {change.before ? (
                  <PostingFacts
                    posting={change.before}
                    rows={rows}
                    zone={zone}
                    documents={documents}
                    receipts={named}
                  />
                ) : (
                  '—'
                )}
              </dd>
            </div>
            <div className="space-y-1">
              <dt className={mutedClass}>{t('workshop.changes.preview.after')}</dt>
              <dd>
                {change.after ? (
                  <PostingFacts posting={change.after} rows={rows} zone={zone} documents={documents} receipts={named} />
                ) : (
                  t('workshop.changes.preview.removed')
                )}
              </dd>
            </div>
          </dl>
        ))}
      </section>
    </CostNames>
  )
}
