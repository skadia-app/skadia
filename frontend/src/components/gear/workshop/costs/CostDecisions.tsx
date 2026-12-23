import { useTranslation } from 'react-i18next'
import type { GearDocument } from '@/api/types'
import type { CostPosting, CostReceipt } from '@/api/workshop'
import { fieldClass, inputClass, mutedClass } from '../controls'
import { formatCostAmount } from './ledgerCommands'
import { ReceiptLinks } from './ReceiptControls'
import type { CostCancellation } from './types'

/** What happens to each booking when the entry it belongs to is removed; open choices are missing. */
export type CostChoices = Readonly<Record<string, CostCancellation | undefined>>

export function CostDecisionFields({
  postings,
  choices,
  onChange,
  cannotKeep,
  documents,
  receipts,
}: {
  postings: readonly CostPosting[]
  choices: CostChoices
  onChange: (postingId: string, choice: CostCancellation | undefined) => void
  /** Bookings for work that only the removed entry created. */
  cannotKeep?: (posting: CostPosting) => boolean
  documents?: readonly GearDocument[]
  receipts?: readonly CostReceipt[] | null
}) {
  const { t, i18n } = useTranslation()
  return (
    <fieldset className="space-y-2">
      <legend className="mb-1 text-sm font-medium">{t('workshop.costs.decisions.title')}</legend>
      <p className={mutedClass}>{t('workshop.costs.decisions.receiptsPreserved')}</p>
      {postings.map(posting => (
        <div key={posting.id} className="space-y-1">
          <label className={fieldClass}>
            {posting.amount === undefined
              ? t(`workshop.costs.states.${posting.state}`)
              : formatCostAmount(posting.amount, posting.currency, i18n.language)}
            <select
              className={inputClass}
              required
              value={choices[posting.id] ?? ''}
              onChange={event =>
                onChange(posting.id, (event.target.value || undefined) as CostCancellation | undefined)
              }
            >
              <option value="">{t('workshop.costs.decisions.choose')}</option>
              <option value="keep" disabled={cannotKeep?.(posting)}>
                {t('workshop.costs.decisions.keep')}
              </option>
              <option value="reverse">{t('workshop.costs.decisions.reverse')}</option>
            </select>
          </label>
          {cannotKeep?.(posting) && <p className={mutedClass}>{t('workshop.costs.decisions.assemblyCost')}</p>}
          <ReceiptLinks ids={posting.receiptIds} documents={documents} receipts={receipts} />
        </div>
      ))}
    </fieldset>
  )
}
