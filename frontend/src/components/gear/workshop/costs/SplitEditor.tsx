import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { parseCurrency } from '@/lib/currency'
import { useAccountCurrency } from '@/providers/UserProvider'
import { ChangeTime, type ChangeTimeValue } from '../ChangeTime'
import { keptTime, resolveChangeTime } from '../changeTimeValue'
import { CareForm, fieldClass, inputClass, linkClass, mutedClass, secondaryClass } from '../controls'
import {
  costCommand,
  createReceipt,
  editPosting,
  exactSplit,
  formatCostAmount,
  offeredMoney,
  parseAmount,
  payerEntry,
  postingTime,
  receiptMoney,
  remainingUnits,
  serviceReference,
  stockPayer,
  suggestedPayer,
} from './ledgerCommands'
import { unitsToAmount } from './costBreakdown'
import { AmountField } from './AmountField'
import { useAmountProblem } from './amountProblem'
import { MoneyFields, PayerField, serviceLabel, usePostingLabel } from './PostingEditor'
import { ReceiptPicker } from './ReceiptControls'
import type { CostChange, WorkshopCostsProps } from './types'
import type { TimeRecords } from '../useTimeRecords'
import { useLeaveDialog } from '../WorkshopDialog'
import { newUuid } from '@/lib/uuid'

interface Allocation {
  key: string
  reference: string
  payer: string
  amount: string
}

interface Props
  extends Pick<WorkshopCostsProps, 'rows' | 'costs' | 'allCosts' | 'events' | 'documents' | 'zone' | 'query'>,
    TimeRecords {
  receiptId?: string
  /** Goes on with a new booking, for an account that has nothing yet to share a receipt among. */
  onCreate?: () => void
  onReview: (changes: CostChange[]) => void
  onClose: () => void
}

export function SplitEditor({
  rows,
  costs,
  allCosts,
  events,
  documents,
  zone,
  query,
  activities,
  operations,
  receiptId,
  onCreate,
  onReview,
  onClose,
}: Props) {
  const { t, i18n } = useTranslation()
  const leave = useLeaveDialog()
  const postingLabel = usePostingLabel(rows, zone)
  const ledger = allCosts ?? costs
  const postings = ledger?.postings ?? []
  const [uploading, setUploading] = useState(false)
  const [selected, setSelected] = useState(receiptId ?? '')
  const [drafts, setDrafts] = useState<Allocation[]>(() => initialRows(selected))
  const accountCurrency = useAccountCurrency()
  const amountProblem = useAmountProblem()
  const [{ amount, currency }, setMoney] = useState(() => moneyOf(selected))
  const [time, setTime] = useState<ChangeTimeValue>({ mode: 'now' })
  const normalizedCurrency = parseCurrency(currency)
  const shares = drafts.map(item => item.amount)
  const originalLinks = new Set(linkedPostings(selected).map(item => item.id))
  // Once at most one booking is left of a split receipt, the receipt can go back to belonging to one booking alone.
  const least = originalLinks.size < 2 && ledger?.receipts?.some(item => item.id === selected && item.split) ? 1 : 2
  const dissolves = drafts.length === 1
  const canSplit = exactSplit(amount, shares, least)
  const remaining = remainingUnits(amount, shares)
  const duplicates = new Set(drafts.map(item => item.reference)).size < drafts.length
  const context = { zone, activities, operations }
  const resolved = resolveChangeTime(time, context)
  const eligiblePostings = postings.filter(
    item => item.state === 'booked' && (!normalizedCurrency || item.currency === normalizedCurrency),
  )
  const nothingToShare = !postings.some(item => item.state === 'booked') && !!events && !events.length
  const uploadTarget = rows.find(row => row.target.id === (query.part || query.gear))?.target
  const completeOriginal = [...originalLinks].every(id => drafts.some(item => item.reference === `posting:${id}`))
  const sum =
    remaining === undefined
      ? undefined
      : remaining === 0n
        ? t(canSplit ? 'workshop.costs.split.done' : 'workshop.costs.split.missingShare')
        : t(remaining > 0n ? 'workshop.costs.split.remaining' : 'workshop.costs.split.exceeded', {
            amount: formatCostAmount(
              unitsToAmount(remaining < 0n ? -remaining : remaining),
              normalizedCurrency,
              i18n.language,
            ),
          })
  const problem = findProblem()

  /** What is still missing, from the top of the form to its end. */
  function findProblem() {
    if (nothingToShare) return t('workshop.costs.split.bookFirst')
    if (uploading) return t('workshop.costs.receipts.uploading')
    if (!selected) return t('workshop.costs.problems.receipt')
    const wrong = amountProblem(amount, currency, moneyOf(selected).amount)
    if (wrong) return wrong
    if (!normalizedCurrency) return t('workshop.costs.problems.currency')
    if (!resolved.ok) return t(`workshop.changes.time.errors.${resolved.error}`)
    for (const [index, draft] of drafts.entries()) {
      const found = shareProblem(draft)
      if (found) return t('workshop.costs.problems.share', { number: index + 1, problem: found })
    }
    if (duplicates) return t('workshop.costs.problems.shareTwice')
    if (!completeOriginal) return t('workshop.costs.problems.shareMissing')
    return canSplit ? undefined : sum
  }

  function shareProblem(draft: Allocation) {
    const [kind, id] = unpack(draft.reference)
    const posting = kind === 'posting' ? postings.find(item => item.id === id) : undefined
    if (!posting && !(kind === 'event' && events?.some(event => event.id === id)))
      return t('workshop.costs.split.chooseAllocation')
    if (posting && !eligiblePostings.includes(posting)) return t('workshop.costs.problems.shareCurrency')
    if (posting && !posting.at) return t('workshop.costs.problems.shareUndated')
    const wrong = amountProblem(draft.amount, currency, posting?.amount)
    if (wrong) return wrong
    return draft.payer || posting?.payerGearId || posting?.storage ? undefined : t('workshop.costs.problems.payer')
  }

  /** The bookings the receipt already belongs to; each of them has to get a share. */
  function linkedPostings(id: string) {
    return postings.filter(
      item => item.state === 'booked' && !!id && (item.receiptIds?.includes(id) || item.chargeReceiptId === id),
    )
  }

  function moneyOf(id: string) {
    const stated = receiptMoney(
      ledger?.receipts?.find(item => item.id === id),
      documents?.find(item => item.id === id),
    )
    return offeredMoney(stated, accountCurrency)
  }

  function initialRows(id: string) {
    const result = linkedPostings(id).map(item => ({
      key: item.id,
      reference: `posting:${item.id}`,
      payer: item.storage ? stockPayer : (item.payerGearId ?? ''),
      amount: item.amount ?? '',
    }))
    while (result.length < 2) result.push(makeRow())
    return result
  }

  function update(key: string, patch: Partial<Allocation>) {
    setDrafts(items => items.map(item => (item.key === key ? { ...item, ...patch } : item)))
  }

  return (
    <CareForm
      onClose={onClose}
      problem={problem}
      onSubmit={event => {
        event.preventDefault()
        const at = resolveChangeTime(time, context)
        if (problem || !at.ok || !normalizedCurrency) return
        const changes: CostChange[] = [
          createReceipt(
            { id: selected, amount: parseAmount(amount), currency: normalizedCurrency, split: !dissolves },
            at.at,
            ledger,
          ),
        ]
        for (const draft of drafts) {
          const [kind, id] = unpack(draft.reference)
          const entry = {
            amount: parseAmount(draft.amount),
            currency: normalizedCurrency,
            receiptIds: [selected],
            ...payerEntry(draft.payer),
          }
          const posting = kind === 'posting' && eligiblePostings.find(item => item.id === id)
          const recorded = postingTime(posting || undefined, ledger)
          if (posting && ledger && recorded) {
            changes.push(editPosting(ledger, posting, entry, keptTime(recorded)))
            continue
          }
          const service = kind === 'event' && events?.find(item => item.id === id)
          if (!service) return
          changes.push(
            costCommand(service.target, at, {
              posting: { kind: 'service', state: 'booked', ...entry, ...serviceReference(service) },
            }),
          )
        }
        onReview(changes)
      }}
    >
      {!dissolves && <p className={mutedClass}>{t('workshop.costs.split.help')}</p>}
      {nothingToShare && (
        <div className="flex flex-wrap items-center gap-x-3 gap-y-2 text-sm">
          <p className="min-w-0 flex-1 basis-60">{t('workshop.costs.split.nothing')}</p>
          {onCreate && (
            <button type="button" className={secondaryClass} onClick={() => leave(onCreate)}>
              {t('workshop.costs.actions.create')}
            </button>
          )}
        </div>
      )}
      <ReceiptPicker
        single
        target={uploadTarget}
        onPending={setUploading}
        documents={documents}
        receipts={ledger?.receipts}
        selected={selected ? [selected] : []}
        onChange={ids => {
          const id = ids[0] ?? ''
          setSelected(id)
          setDrafts(initialRows(id))
          setMoney(moneyOf(id))
        }}
      />
      <MoneyFields
        amount={amount}
        currency={currency}
        recorded={moneyOf(selected).amount}
        onAmount={amount => setMoney(money => ({ ...money, amount }))}
        onCurrency={currency => setMoney(money => ({ ...money, currency }))}
      />
      <ChangeTime value={time} onChange={setTime} allowDateOnly {...context} />
      <p className="text-sm font-semibold tabular-nums" role="status">
        {sum}
      </p>
      {!nothingToShare && (
        <div className="space-y-3">
          {drafts.map((draft, index) => {
            const [kind, id] = unpack(draft.reference)
            const fixed = kind === 'posting' && originalLinks.has(id)
            const original = kind === 'posting' ? postings.find(item => item.id === id) : undefined
            const service = kind === 'event' ? events?.find(item => item.id === id) : undefined
            const charged = service && postings.some(item => item.serviceId === service.id && item.state === 'booked')
            return (
              <fieldset key={draft.key} className="space-y-2 border-b border-neutral-200 pb-2 dark:border-neutral-800">
                <legend className="mb-1 text-sm font-medium">
                  {t('workshop.costs.split.share', { number: index + 1 })}
                </legend>
                <label className={fieldClass}>
                  {t('workshop.costs.split.allocation')}
                  <select
                    className={inputClass}
                    required
                    value={draft.reference}
                    disabled={fixed}
                    onChange={event => {
                      const value = event.target.value
                      const [kind, id] = unpack(value)
                      const current = kind === 'posting' ? postings.find(item => item.id === id) : undefined
                      const target = kind === 'event' ? events?.find(item => item.id === id)?.target : current?.target
                      update(draft.key, {
                        reference: value,
                        amount: current?.amount ?? '',
                        payer: current?.storage ? stockPayer : (current?.payerGearId ?? suggestedPayer(target, rows)),
                      })
                    }}
                  >
                    <option value="">{t('workshop.costs.split.chooseAllocation')}</option>
                    <optgroup label={t('workshop.costs.split.existingPostings')}>
                      {postings
                        .filter(item => item === original || eligiblePostings.includes(item))
                        .map(item => (
                          <option
                            key={item.id}
                            value={`posting:${item.id}`}
                            disabled={
                              !item.at ||
                              drafts.some(other => other.key !== draft.key && other.reference === `posting:${item.id}`)
                            }
                          >
                            {postingLabel(item)}
                          </option>
                        ))}
                    </optgroup>
                    <optgroup label={t('workshop.costs.split.serviceEntries')}>
                      {events?.map(event => (
                        <option
                          key={event.id}
                          value={`event:${event.id}`}
                          disabled={drafts.some(
                            other => other.key !== draft.key && other.reference === `event:${event.id}`,
                          )}
                        >
                          {serviceLabel(event, i18n.language, zone, t)}
                        </option>
                      ))}
                    </optgroup>
                  </select>
                </label>
                <div className="grid gap-3 sm:grid-cols-2">
                  <label className={fieldClass}>
                    {t('workshop.costs.split.shareAmount', { currency: normalizedCurrency ?? '—' })}
                    <AmountField
                      value={draft.amount}
                      onChange={amount => update(draft.key, { amount })}
                      currency={currency}
                      recorded={original?.amount}
                    />
                  </label>
                  <PayerField
                    rows={rows}
                    value={draft.payer}
                    onChange={value => update(draft.key, { payer: value })}
                    locked={!!original?.payerGearId || !!original?.storage}
                  />
                </div>
                {fixed && <p className={mutedClass}>{t('workshop.costs.split.fixed')}</p>}
                {charged && <p className={mutedClass}>{t('workshop.costs.split.alreadyCharged')}</p>}
                {drafts.length > least && !fixed && (
                  <button
                    className={linkClass}
                    type="button"
                    data-edits
                    onClick={() => setDrafts(items => items.filter(item => item.key !== draft.key))}
                  >
                    {t('workshop.costs.actions.removeShare')}
                  </button>
                )}
              </fieldset>
            )
          })}
          {dissolves && <p className={mutedClass}>{t('workshop.costs.split.dissolves')}</p>}
          <button
            className={linkClass}
            type="button"
            data-edits
            onClick={() => setDrafts(items => [...items, makeRow()])}
          >
            {t('workshop.costs.actions.addShare')}
          </button>
        </div>
      )}
    </CareForm>
  )
}

function makeRow(): Allocation {
  return { key: newUuid(), reference: '', payer: '', amount: '' }
}

function unpack(reference: string): [string, string] {
  const separator = reference.indexOf(':')
  return [reference.slice(0, separator), reference.slice(separator + 1)]
}
