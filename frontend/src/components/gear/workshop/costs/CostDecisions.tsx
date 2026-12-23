import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import type { GearDocument } from '@/api/types'
import { parseCurrency } from '@/lib/currency'
import { compareChangeInstants, keptTime } from '../changeTimeValue'
import type { CostPosting, CostReceipt, WorkshopCostView } from '@/api/workshop'
import { CareForm, fieldClass, inputClass, mutedClass } from '../controls'
import {
  costCommand,
  costTarget,
  costTargetKey,
  createReceipt,
  editPosting,
  formatCostAmount,
  postingDecision,
  postingTime,
} from './ledgerCommands'
import { usePostingLabel } from './PostingEditor'
import { ReceiptLinks } from './ReceiptControls'
import type { CostCancellation, CostChange, CostRow } from './types'

interface Actions {
  onReview: (changes: CostChange[]) => void
  onClose: () => void
}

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

export function ReversePosting({
  posting,
  documents,
  onReview,
  onClose,
  receipts,
}: Actions & {
  posting: CostPosting
  documents?: readonly GearDocument[]
  receipts?: readonly CostReceipt[] | null
}) {
  const { t } = useTranslation()
  return (
    <CareForm
      destructive
      onClose={onClose}
      onSubmit={event => {
        event.preventDefault()
        onReview([postingDecision(posting, 'reverse', new Date().toISOString())])
      }}
    >
      <p className={mutedClass}>{t('workshop.costs.decisions.reverseHelp')}</p>
      <ReceiptLinks ids={posting.receiptIds} documents={documents} receipts={receipts} />
    </CareForm>
  )
}

export function exactDuplicate(a: CostPosting, b: CostPosting) {
  return (
    a.id !== b.id &&
    a.kind === b.kind &&
    a.state === b.state &&
    costTargetKey(a.target) === costTargetKey(b.target) &&
    a.payerGearId === b.payerGearId &&
    !!a.storage === !!b.storage &&
    a.amount === b.amount &&
    a.currency === b.currency &&
    a.fundingPostingId === b.fundingPostingId &&
    (!a.serviceId || !b.serviceId || a.serviceId === b.serviceId) &&
    (!!a.at && !!b.at ? compareChangeInstants(a.at, b.at) === 0 : a.at === b.at)
  )
}

export function MergeDuplicate({
  posting,
  postings,
  rows,
  zone,
  onReview,
  onClose,
}: Actions & {
  posting: CostPosting
  postings: readonly CostPosting[]
  rows: readonly CostRow[]
  zone: string
}) {
  const { t } = useTranslation()
  const postingLabel = usePostingLabel(rows, zone)
  const [id, setId] = useState('')
  const possible = postings.filter(item => exactDuplicate(posting, item))
  return (
    <CareForm
      problem={possible.some(item => item.id === id) ? undefined : t('workshop.costs.problems.posting')}
      onClose={onClose}
      onSubmit={event => {
        event.preventDefault()
        if (possible.some(item => item.id === id)) {
          onReview([
            costCommand(costTarget(posting), new Date().toISOString(), {
              duplicate: { canonicalId: posting.id, duplicateId: id },
            }),
          ])
        }
      }}
    >
      <p className={mutedClass}>{t('workshop.costs.decisions.duplicateHelp')}</p>
      <label className={fieldClass}>
        {t('workshop.costs.decisions.duplicate')}
        <select className={inputClass} required value={id} onChange={event => setId(event.target.value)}>
          <option value="">{t('workshop.costs.fields.choosePosting')}</option>
          {possible.map(item => (
            <option key={item.id} value={item.id}>
              {postingLabel(item)}
            </option>
          ))}
        </select>
      </label>
    </CareForm>
  )
}

export function AttachEvidence({
  receiptId,
  ledger,
  rows,
  zone,
  documents,
  onReview,
  onClose,
}: Actions & {
  receiptId: string
  ledger: WorkshopCostView
  rows: readonly CostRow[]
  zone: string
  documents?: readonly GearDocument[]
}) {
  const { t } = useTranslation()
  const postingLabel = usePostingLabel(rows, zone)
  const [id, setId] = useState('')
  const receipt = ledger.receipts?.find(item => item.id === receiptId)
  const postings = ledger.postings ?? []
  const activeCharges = postings.filter(item => item.state === 'booked' && item.receiptIds?.includes(receiptId))
  const candidates = postings.filter(
    item =>
      !!item.at &&
      item.state !== 'ambiguous' &&
      (item.state !== 'booked' ||
        (!!item.at &&
          !!item.currency &&
          !!(item.payerGearId || item.storage) &&
          (activeCharges.length === 0 || (activeCharges.length === 1 && activeCharges[0].id === item.id)))),
  )
  const selected = candidates.find(item => item.id === id)
  const alreadyLinked = selected?.receiptIds?.includes(receiptId)
  const currency = parseCurrency(receipt?.currency ?? '')
  const canClassify = !receipt?.amount || !!currency
  const needsSplit = !!receipt?.split || (!!receipt?.ambiguous && activeCharges.length > 1)
  const problem = needsSplit
    ? t('workshop.costs.receipts.requiresSplit')
    : !selected
      ? t('workshop.costs.problems.posting')
      : alreadyLinked && !(receipt?.ambiguous && canClassify)
        ? t(receipt?.ambiguous ? 'workshop.costs.problems.receiptCurrency' : 'workshop.costs.problems.linked')
        : undefined

  return (
    <CareForm
      problem={problem}
      onClose={onClose}
      onSubmit={event => {
        event.preventDefault()
        if (problem || !selected) return
        const now = new Date().toISOString()
        const recorded = postingTime(selected, ledger)
        const changes: CostChange[] = []
        if (!receipt || (receipt.ambiguous && canClassify)) {
          changes.push(createReceipt({ id: receiptId, amount: receipt?.amount, currency }, now, ledger))
        }
        if (!alreadyLinked) {
          changes.push(editPosting(ledger, selected, { receiptIds: [receiptId] }, recorded ? keptTime(recorded) : now))
        }
        onReview(changes)
      }}
    >
      <ReceiptLinks ids={[receiptId]} documents={documents} />
      <p className={mutedClass}>{t('workshop.costs.receipts.evidenceOnly')}</p>
      <label className={fieldClass}>
        {t('workshop.costs.fields.posting')}
        <select className={inputClass} required value={id} onChange={event => setId(event.target.value)}>
          <option value="">{t('workshop.costs.fields.choosePosting')}</option>
          {candidates.map(item => (
            <option key={item.id} value={item.id}>
              {postingLabel(item)}
            </option>
          ))}
        </select>
      </label>
      {activeCharges.length > 1 && !needsSplit && (
        <p className={mutedClass}>{t('workshop.costs.receipts.requiresSplit')}</p>
      )}
    </CareForm>
  )
}
