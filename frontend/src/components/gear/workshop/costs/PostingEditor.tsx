import { useId, useMemo, useState } from 'react'
import { useTranslation } from 'react-i18next'
import type { WorkshopRef, CostKind, CostPosting } from '@/api/workshop'
import { CurrencyInput } from '@/components/ui/CurrencyInput'
import { parseCurrency } from '@/lib/currency'
import { useAccountCurrency } from '@/providers/UserProvider'
import { ChangeTime, type ChangeTimeValue } from '../ChangeTime'
import { compareChangeInstants, resolveChangeTime } from '../changeTimeValue'
import { CareForm, fieldClass, inputClass, mutedClass } from '../controls'
import {
  costCommand,
  costTarget,
  costTargetKey,
  createReceipt,
  editPosting,
  formatCostAmount,
  offeredMoney,
  parseAmount,
  payerEntry,
  postingTime,
  receiptMoney,
  registerReceiptLinks,
  remainingUnits,
  serviceReference,
  stockPayer,
  stockTarget,
  suggestedPayer,
} from './ledgerCommands'
import { useCostName } from './costNames'
import { nameOf } from '../rows'
import { useRowNames } from '../equipmentNames'
import { AmountField } from './AmountField'
import { useAmountProblem } from './amountProblem'
import { PriceChoice, type PriceState } from './PriceChoice'
import { ReceiptPicker } from './ReceiptControls'
import { useSplitRest } from './splitReceipts'
import type { CostChange, CostEntry, CostRow, WorkshopCostsProps } from './types'
import { partDate } from '../dates'
import type { TimeRecords } from '../useTimeRecords'

export function PayerField({
  rows,
  value,
  onChange,
  locked,
  allowStorage = true,
}: {
  rows: readonly CostRow[]
  value: string
  onChange: (value: string) => void
  locked?: boolean
  allowStorage?: boolean
}) {
  const { t } = useTranslation()
  const costName = useCostName()
  const subjectName = useRowNames(rows)
  const gear = rows.filter(row => row.target.kind === 'gear')
  return (
    <label className={fieldClass}>
      {t('workshop.costs.fields.payer')}
      <select
        className={inputClass}
        value={value}
        onChange={event => onChange(event.target.value)}
        disabled={locked}
        required
      >
        <option value="">{t('workshop.costs.fields.choosePayer')}</option>
        {(allowStorage || value === stockPayer) && (
          <option value={stockPayer}>{t('workshop.costs.fields.stock')}</option>
        )}
        {value && value !== stockPayer && !gear.some(row => row.target.id === value) && (
          <option value={value}>{costName('gear', value)}</option>
        )}
        {gear.map(row => (
          <option key={row.target.id} value={row.target.id}>
            {subjectName(row)}
          </option>
        ))}
      </select>
    </label>
  )
}

/** The purchase that already paid for something recorded as included. */
export function FundingField({
  postings,
  rows,
  zone,
  value,
  onChange,
}: {
  postings: readonly CostPosting[]
  rows: readonly CostRow[]
  zone: string
  value: string
  onChange: (postingId: string) => void
}) {
  const { t } = useTranslation()
  const postingLabel = usePostingLabel(rows, zone)
  return (
    <label className={fieldClass}>
      {t('workshop.costs.fields.funding')}
      <select className={inputClass} value={value} onChange={event => onChange(event.target.value)}>
        <option value="">{t('workshop.costs.fields.noFunding')}</option>
        {value && !postings.some(item => item.id === value) && (
          <option value={value}>{t('workshop.costs.fields.existingFunding')}</option>
        )}
        {postings.map(item => (
          <option key={item.id} value={item.id}>
            {postingLabel(item)}
          </option>
        ))}
      </select>
      <span className={mutedClass}>{t('workshop.costs.fields.fundingHelp')}</span>
    </label>
  )
}

export function MoneyFields({
  amount,
  currency,
  onAmount,
  onCurrency,
  recorded,
  locked,
}: {
  amount: string
  currency: string
  onAmount: (value: string) => void
  onCurrency: (value: string) => void
  /** The amount as it was recorded. */
  recorded?: string
  /** Why neither can be changed here. */
  locked?: string
}) {
  const { t } = useTranslation()
  const currencyId = useId()
  const lockedId = `${currencyId}-locked`
  return (
    <div className="grid gap-3 sm:grid-cols-2">
      <label className={fieldClass}>
        {t('workshop.costs.fields.amount')}
        <AmountField
          value={amount}
          onChange={onAmount}
          currency={currency}
          recorded={recorded}
          disabled={!!locked}
          describedBy={locked && lockedId}
        />
      </label>
      <div className={`${fieldClass} content-start`}>
        <label htmlFor={currencyId}>{t('workshop.costs.fields.currency')}</label>
        <CurrencyInput id={currencyId} value={currency} onChange={onCurrency} disabled={!!locked} required compact />
      </div>
      {locked && (
        <p id={lockedId} className={`${mutedClass} sm:col-span-2`}>
          {locked}
        </p>
      )}
    </div>
  )
}

interface Props
  extends Pick<WorkshopCostsProps, 'rows' | 'costs' | 'allCosts' | 'query' | 'zone' | 'events' | 'documents'>,
    TimeRecords {
  posting?: CostPosting
  receiptId?: string
  onReview: (changes: CostChange[]) => void
  onClose: () => void
}

export function PostingEditor({
  rows,
  costs,
  allCosts,
  query,
  zone,
  events,
  documents,
  activities,
  operations,
  posting,
  receiptId,
  onReview,
  onClose,
}: Props) {
  const { t, i18n } = useTranslation()
  const subjectName = useRowNames(rows)
  const ledger = allCosts ?? costs
  const receipt = ledger?.receipts?.find(item => item.id === receiptId)
  const doc = documents?.find(item => item.id === receiptId)
  const first = rows.find(row => row.target.id === (query.part || query.gear))?.target
  const [subject, setSubject] = useState(() => (posting ? costTargetKey(posting.target) : costTargetKey(first)))
  const [kind, setKind] = useState<CostKind>(posting?.kind ?? (receiptId ? 'document' : 'purchase'))
  const [state, setState] = useState<PriceState>(
    posting?.state === 'ambiguous' ? 'unknownPrice' : (posting?.state ?? 'booked'),
  )
  const offered = offeredMoney(posting ?? receiptMoney(receipt, doc), useAccountCurrency())
  const [amount, setAmount] = useState(offered.amount)
  const [currency, setCurrency] = useState(offered.currency)
  const [currencyChosen, setCurrencyChosen] = useState(false)
  const [payer, setPayer] = useState(
    posting?.payerGearId ?? (posting?.storage || !first ? stockPayer : suggestedPayer(first, rows)),
  )
  const [uploading, setUploading] = useState(false)
  const [receiptIds, setReceiptIds] = useState(() => [
    ...new Set([...(posting?.receiptIds ?? []), ...(receiptId ? [receiptId] : [])]),
  ])
  const [charge, setCharge] = useState(posting?.chargeReceiptId ?? receiptId ?? '')
  const [funding, setFunding] = useState(posting?.fundingPostingId ?? '')
  // A booking that never had a date gets one only from the user.
  const undated = !!posting && !posting.at
  const [serviceId, setServiceId] = useState(posting?.serviceId ?? '')
  const [time, setTime] = useState<ChangeTimeValue>({
    mode: undated ? 'dateOnly' : posting ? 'original' : 'now',
  })
  const priorOperation = posting && ledger?.operations?.[posting.id]
  const target: WorkshopRef | undefined = posting
    ? costTarget(posting)
    : subject === ':account'
      ? stockTarget
      : rows.find(row => costTargetKey(row.target) === subject)?.target
  const targetEvents = (events ?? []).filter(
    event => target?.id === event.target.id && target.kind === event.target.kind,
  )
  const selectedEvent = targetEvents.find(event => event.id === serviceId)
  const targetIsStock = target?.kind === 'account'
  const payerLocked = !!posting?.payerGearId || !!posting?.storage || targetIsStock
  const original = postingTime(posting, ledger)
  const timeContext = { zone, activities, original, operations: operations?.filter(op => op.id !== priorOperation) }
  const timeResolved = resolveChangeTime(time, timeContext)
  const allPostings = ledger?.postings ?? []
  const purchases = allPostings.filter(
    item =>
      item.kind === 'purchase' &&
      item.state !== 'included' &&
      item.id !== posting?.id &&
      (!item.at || !timeResolved.ok || compareChangeInstants(item.at, timeResolved.at) <= 0),
  )
  const splitReceipts = new Set(ledger?.receipts?.filter(item => item.split).map(item => item.id))
  const restOf = useSplitRest(ledger?.receipts, posting?.id)
  const charged = useMemo(
    () =>
      new Set(
        allPostings.flatMap(item =>
          item.id !== posting?.id && item.state === 'booked' ? (item.receiptIds ?? []) : [],
        ),
      ),
    [allPostings, posting?.id],
  )
  const locked = new Set(posting?.receiptIds)
  // A split receipt takes another booking only for what a cancelled share left open.
  const blocked = new Set([...charged, ...splitReceipts].filter(id => !splitReceipts.has(id) || !restOf(id)))
  const split = !!ledger?.receipts?.some(receipt => receipt.split && posting?.receiptIds?.includes(receipt.id))
  const selectedPayer = targetIsStock ? stockPayer : payer
  const effective = kind === 'document' ? 'booked' : state
  const amountProblem = useAmountProblem()
  const normalizedAmount = parseAmount(amount)
  const normalizedCurrency = parseCurrency(currency)
  const proof = [...new Set([...receiptIds, ...(kind === 'document' && charge ? [charge] : [])])]
  const joinedSplits = proof.filter(id => splitReceipts.has(id) && !locked.has(id))
  const problem = findProblem()

  /** What is still missing, from the top of the form to its end. */
  function findProblem() {
    if (uploading) return t('workshop.costs.receipts.uploading')
    if (posting && !ledger) return t('workshop.costs.decisions.loading')
    if (!target || (targetIsStock && kind !== 'purchase')) return t('workshop.costs.problems.subject')
    if (effective === 'booked') {
      const wrong = amountProblem(amount, currency, offered.amount)
      if (wrong) return wrong
      if (!normalizedCurrency) return t('workshop.costs.problems.currency')
    }
    if (!selectedPayer) return t('workshop.costs.problems.payer')
    if (!timeResolved.ok) return t(`workshop.changes.time.errors.${timeResolved.error}`)
    if (kind === 'document') {
      if (!charge) return t('workshop.costs.problems.receipt')
      if (blocked.has(charge) && posting?.chargeReceiptId !== charge) return t('workshop.costs.problems.receiptUsed')
    }
    for (const id of joinedSplits) {
      if (effective !== 'booked') return t('workshop.costs.problems.splitUnpriced')
      const rest = restOf(id)
      if (!rest) return t('workshop.costs.problems.receiptUsed')
      const left = remainingUnits(rest.amount, [amount])
      if (rest.currency !== normalizedCurrency || left === undefined || left < 0n)
        return t('workshop.costs.problems.splitRest', {
          amount: formatCostAmount(rest.amount, rest.currency, i18n.language),
        })
    }
  }

  function chargeReceipt(id: string) {
    setCharge(id)
    const stated = receiptMoney(
      ledger?.receipts?.find(item => item.id === id),
      documents?.find(item => item.id === id),
    )
    if (!amount && stated.amount) setAmount(restOf(id)?.amount ?? stated.amount)
    // The receipt's currency replaces an offered one, never one the user picked.
    if (!currencyChosen && stated.currency) setCurrency(stated.currency)
  }

  function changeSubject(value: string) {
    const next = rows.find(row => costTargetKey(row.target) === value)
    setSubject(value)
    setPayer(value === ':account' ? stockPayer : suggestedPayer(next?.target, rows))
    setServiceId('')
    if (value === ':account') setKind('purchase')
  }

  return (
    <CareForm
      onClose={onClose}
      problem={problem}
      onSubmit={event => {
        event.preventDefault()
        const resolved = resolveChangeTime(time, timeContext)
        if (problem || !target || !resolved.ok || (posting && !ledger)) return
        const entry: CostEntry = {
          kind,
          state: effective,
          ...payerEntry(selectedPayer),
          amount: effective === 'booked' ? normalizedAmount : undefined,
          currency: effective === 'booked' ? normalizedCurrency : undefined,
          fundingPostingId: kind === 'purchase' && effective === 'included' && funding ? funding : undefined,
          chargeReceiptId: kind === 'document' ? charge : undefined,
          receiptIds: proof,
          ...(kind === 'service' && selectedEvent ? serviceReference(selectedEvent) : {}),
        }
        const changes = registerReceiptLinks(
          proof.filter(id => kind !== 'document' || id !== charge),
          resolved.at,
          ledger,
        )
        const known = ledger?.receipts?.find(item => item.id === charge)
        if (
          kind === 'document' &&
          charge &&
          !known?.split &&
          (!known || known.ambiguous || known.amount !== normalizedAmount || known.currency !== normalizedCurrency)
        ) {
          changes.push(
            createReceipt(
              { id: charge, amount: normalizedAmount, currency: normalizedCurrency, split: known?.split },
              resolved.at,
              ledger,
            ),
          )
        }
        // A booking of the whole receipt ends a split that has no share left.
        for (const id of joinedSplits) {
          const rest = restOf(id)
          if (rest?.unshared && normalizedAmount && remainingUnits(rest.amount, [normalizedAmount]) === 0n)
            changes.push(
              createReceipt({ id, amount: rest.amount, currency: rest.currency, split: false }, resolved.at, ledger),
            )
        }
        changes.push(
          posting && ledger
            ? editPosting(ledger, posting, entry, resolved)
            : costCommand(target, resolved, { posting: entry }),
        )
        onReview(changes)
      }}
    >
      {posting && !split && <p className={mutedClass}>{t('workshop.costs.fields.lockedPosting')}</p>}
      {!posting && (
        <label className={fieldClass}>
          {t('workshop.costs.fields.subject')}
          <select
            className={inputClass}
            value={subject}
            disabled={uploading}
            onChange={event => changeSubject(event.target.value)}
          >
            <option value=":account">{t('workshop.costs.fields.stockPurchase')}</option>
            {rows.map(row => (
              <option key={costTargetKey(row.target)} value={costTargetKey(row.target)}>
                {subjectName(row)}
              </option>
            ))}
          </select>
        </label>
      )}
      {!posting && targetIsStock && <p className={mutedClass}>{t('workshop.costs.fields.lockedStock')}</p>}
      <label className={fieldClass}>
        {t('workshop.costs.fields.kind')}
        <select
          className={inputClass}
          value={kind}
          disabled={!!posting || targetIsStock}
          onChange={event => setKind(event.target.value as CostKind)}
        >
          {(['purchase', 'service', 'document'] as const).map(item => (
            <option key={item} value={item}>
              {t(`workshop.costs.kinds.${item}`)}
            </option>
          ))}
        </select>
      </label>
      {kind !== 'document' && (
        <PriceChoice value={state} onChange={next => next !== 'none' && setState(next)} disabled={split} />
      )}
      {effective === 'booked' && (
        <MoneyFields
          amount={amount}
          currency={currency}
          onAmount={setAmount}
          onCurrency={code => {
            setCurrency(code)
            setCurrencyChosen(true)
          }}
          recorded={offered.amount}
          locked={
            split
              ? t('workshop.costs.fields.lockedSplit', { action: t('workshop.costs.actions.changeSplit') })
              : undefined
          }
        />
      )}
      <PayerField rows={rows} value={selectedPayer} onChange={setPayer} locked={payerLocked} />
      {split && <p className={mutedClass}>{t('workshop.costs.fields.lockedOthers')}</p>}
      {kind === 'service' && (targetEvents.length > 0 || serviceId) && (
        <label className={fieldClass}>
          {t('workshop.costs.fields.service')}
          <select
            className={inputClass}
            value={serviceId}
            disabled={!!posting}
            onChange={event => setServiceId(event.target.value)}
          >
            <option value="">{t('workshop.costs.fields.noServiceLink')}</option>
            {serviceId && !selectedEvent && (
              <option value={serviceId}>{t('workshop.costs.fields.existingService')}</option>
            )}
            {targetEvents.map(event => (
              <option key={event.id} value={event.id}>
                {serviceLabel(event, i18n.language, zone, t)}
              </option>
            ))}
          </select>
        </label>
      )}
      {effective === 'included' && kind === 'purchase' && (
        <FundingField postings={purchases} rows={rows} zone={zone} value={funding} onChange={setFunding} />
      )}
      {undated && <p className={mutedClass}>{t('workshop.costs.fields.undated')}</p>}
      <ChangeTime value={time} onChange={setTime} allowDateOnly {...timeContext} />
      {kind === 'document' ? (
        <ReceiptPicker
          single
          target={target}
          onPending={setUploading}
          receipts={ledger?.receipts}
          documents={documents}
          blocked={blocked}
          selected={charge ? [charge] : []}
          onChange={ids => chargeReceipt(ids[0] ?? '')}
        />
      ) : (
        <ReceiptPicker
          target={target}
          onPending={setUploading}
          receipts={ledger?.receipts}
          documents={documents}
          blocked={effective === 'booked' ? blocked : splitReceipts}
          locked={locked}
          selected={receiptIds}
          onChange={setReceiptIds}
        />
      )}
    </CareForm>
  )
}

type Translate = ReturnType<typeof useTranslation>['t']

export function serviceLabel(
  event: { description?: string; at: string; id: string },
  lang: string,
  zone: string,
  t: Translate,
) {
  return t('workshop.costs.fields.serviceOption', {
    name: event.description || t('workshop.costs.kinds.service'),
    date: partDate(event.at, zone, lang, true),
  })
}

/** One posting as a line of text for a selection: its item, date and amount. */
export function usePostingLabel(rows: readonly CostRow[], zone: string) {
  const { t, i18n } = useTranslation()
  const itemName = usePostingItem(rows)
  return (posting: CostPosting) =>
    t('workshop.costs.fields.postingOption', {
      name: itemName(posting) ?? t(`workshop.costs.kinds.${posting.kind}`),
      date: posting.at ? partDate(posting.at, zone, i18n.language) : t('workshop.costs.issues.unknownDate'),
      amount: formatCostAmount(posting.amount, posting.currency, i18n.language),
    })
}

/** Names what a posting was spent on; nothing for a charge without equipment or part. */
export function usePostingItem(rows: readonly CostRow[]) {
  const costName = useCostName()
  return ({ target }: CostPosting) => {
    const row = rows.find(row => costTargetKey(row.target) === costTargetKey(target))
    if (row) return nameOf(row)
    return target?.id && (target.kind === 'gear' || target.kind === 'part')
      ? costName(target.kind, target.id)
      : undefined
  }
}
