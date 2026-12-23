import { useEffect, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import type { GearDocument } from '@/api/types'
import { useWorkshop, type CostPosting, type WorkshopRef, type WorkshopCostView } from '@/api/workshop'
import { parseCurrency } from '@/lib/currency'
import { useAccountCurrency } from '@/providers/UserProvider'
import { useGearDocuments } from '../../useDocuments'
import { mutedClass } from '../controls'
import type { CareCostContext, CareCostEntry, CareCostRemoval } from '../maintenance/types'
import {
  costCommand,
  formatCostAmount,
  parseAmount,
  payerEntry,
  postingDecision,
  registerReceiptLinks,
  serviceReference,
} from './ledgerCommands'
import { useAmountProblem } from './amountProblem'
import { CostDecisionFields, type CostChoices } from './CostDecisions'
import { FundingField, MoneyFields, PayerField } from './PostingEditor'
import { PriceChoice, type PriceState } from './PriceChoice'
import { ReceiptLinks, ReceiptPicker } from './ReceiptControls'
import type { CostCancellation, CostChange, CostEntry, CostRow, PartCostContext } from './types'
import { lookup } from '../rows'
import { LoadFailed, Loading } from '../readState'

interface AttachProps {
  rows: readonly CostRow[]
  costs?: WorkshopCostView | null
  documents?: readonly GearDocument[]
  /** Payer offered when a cost is added: an equipment id or the stock. */
  defaultPayer?: string
  /** Time zone of the account; known as soon as the bookings are. */
  zone?: string
  /** Set while the bookings could not be loaded: reads them again. */
  onRetryCosts?: () => void
}

/**
 * What the cost fields of an editor need: the bookings and documents of the equipment, or the bookings of the
 * account without one.
 */
export function useCostInputs(gearId?: string) {
  const costs = useWorkshop(gearId ? { view: 'costs', gear: gearId } : { view: 'costs' })
  const documents = useGearDocuments(gearId ?? '')
  return {
    costs: costs.data?.costs,
    zone: costs.data?.zone,
    documents: documents.data,
    onRetryCosts: costs.isError && !costs.data ? () => void costs.refetch() : undefined,
  }
}

/** Equipment a part belongs to, so its maintenance or work is charged there by default. */
function equipmentOf(target: WorkshopRef, rows: readonly CostRow[]) {
  if (target.kind === 'gear') return target.id ?? ''
  return lookup(rows, target)?.today?.gearId ?? ''
}

export function ServiceCostFields({ context, ...props }: AttachProps & { context: CareCostContext }) {
  if (context.action === 'delete') return <ServiceCostDecisions {...props} context={context} />
  return <AttachCost {...props} context={context} service={context} />
}

export function PartCostFields({ context, ...props }: AttachProps & { context: PartCostContext & { ref?: string } }) {
  return <AttachCost {...props} context={context} />
}

function ServiceCostDecisions({
  context,
  costs,
  documents,
  onRetryCosts,
}: Omit<AttachProps, 'rows'> & { context: CareCostRemoval }) {
  const [choices, setChoices] = useState<CostChoices>({})
  const removed = new Map(context.removed.map(entry => [entry.id, entry]))
  const cannotKeep = ({ serviceId }: CostPosting) => !!removed.get(serviceId ?? '')?.reverseOnly
  const postings = costs?.postings?.filter(posting => !!posting.serviceId && removed.has(posting.serviceId)) ?? []
  const valid =
    !!costs &&
    postings.every(posting => choices[posting.id] && !(choices[posting.id] === 'keep' && cannotKeep(posting)))
  usePublish(
    valid
      ? postings.map(posting => postingDecision(posting, choices[posting.id] as CostCancellation, context.at))
      : null,
    context.setChanges,
  )
  if (!costs) return <MissingCosts onRetry={onRetryCosts} />
  if (!postings.length) return null
  return (
    <CostDecisionFields
      postings={postings}
      choices={choices}
      onChange={(id, choice) => setChoices(previous => ({ ...previous, [id]: choice }))}
      cannotKeep={cannotKeep}
      documents={documents}
      receipts={costs.receipts}
    />
  )
}

function AttachCost({
  context,
  service,
  rows,
  costs,
  documents,
  defaultPayer,
  zone = 'UTC',
  onRetryCosts,
}: AttachProps & {
  context: PartCostContext & { ref?: string }
  service?: CareCostEntry
}) {
  const { t, i18n } = useTranslation()
  const target: WorkshopRef = context.target
  const [payer, setPayer] = useState('')
  const [choice, setChoice] = useState<PriceState | 'none'>('none')
  const enabled = choice !== 'none'
  const state = enabled ? choice : 'booked'
  const [amount, setAmount] = useState('')
  const amountProblem = useAmountProblem()
  const [currency, setCurrency] = useState(useAccountCurrency() ?? '')
  const [receiptIds, setReceiptIds] = useState<string[]>([])
  const [uploading, setUploading] = useState(false)
  const [funding, setFunding] = useState('')
  const postings = costs?.postings ?? []
  const linked = service && postings.filter(item => item.serviceId === service.eventRef)
  const blocked = new Set(postings.flatMap(item => (item.state === 'booked' ? (item.receiptIds ?? []) : [])))
  const valid =
    !uploading &&
    !!payer &&
    !!context.at &&
    (state !== 'booked' || (!amountProblem(amount, currency) && !!parseCurrency(currency))) &&
    (!receiptIds.length || !!costs)
  const details: CostEntry = {
    kind: service ? 'service' : 'purchase',
    state,
    ...payerEntry(payer),
    amount: state === 'booked' ? parseAmount(amount) : undefined,
    currency: state === 'booked' ? parseCurrency(currency) : undefined,
    fundingPostingId: !service && state === 'included' ? funding || undefined : undefined,
    ...(service ? serviceReference({ id: service.eventRef, legacy: service.legacyEvent }) : {}),
    receiptIds,
  }
  usePublish(
    !enabled
      ? []
      : valid
        ? [
            ...registerReceiptLinks(receiptIds, context.at, costs),
            { ...costCommand(target, context.at, { posting: details }), ref: context.ref },
          ]
        : null,
    context.setChanges,
  )
  return (
    <section
      className="space-y-3 border-t border-neutral-200 pt-3 dark:border-neutral-800"
      aria-label={t('workshop.costs.title')}
    >
      {!!linked?.length && (
        <ul className="space-y-1">
          {linked?.map(posting => (
            <li key={posting.id} className={mutedClass}>
              {posting.amount === undefined
                ? t(`workshop.costs.states.${posting.state}`)
                : formatCostAmount(posting.amount, posting.currency, i18n.language)}
              <ReceiptLinks ids={posting.receiptIds} documents={documents} receipts={costs?.receipts} />
            </li>
          ))}
        </ul>
      )}
      <PriceChoice
        optional
        value={choice}
        onChange={next => {
          setChoice(next)
          // Defaults fill only what is still empty, so a choice made before survives switching the cost off and on.
          if (next === 'none') return
          if (!payer) setPayer(defaultPayer ?? equipmentOf(target, rows))
        }}
      />
      {enabled && (
        <>
          {state === 'booked' && (
            <MoneyFields amount={amount} currency={currency} onAmount={setAmount} onCurrency={setCurrency} />
          )}
          <PayerField rows={rows} value={payer} onChange={setPayer} />
          {!service && state === 'included' && (
            <FundingField
              postings={postings.filter(item => item.kind === 'purchase' && item.state !== 'included' && item.storage)}
              rows={rows}
              zone={zone}
              value={funding}
              onChange={setFunding}
            />
          )}
          <ReceiptPicker
            target={target}
            receipts={costs?.receipts}
            documents={documents}
            selected={receiptIds}
            onChange={setReceiptIds}
            onPending={setUploading}
            blocked={state === 'booked' ? blocked : undefined}
          />
          {!costs && !!receiptIds.length && <MissingCosts onRetry={onRetryCosts} />}
        </>
      )}
    </section>
  )
}

/** Bookings an entry cannot be saved without: still loading, or failed with a way to load them again. */
function MissingCosts({ onRetry }: { onRetry?: () => void }) {
  const { t } = useTranslation()
  if (!onRetry) return <Loading text={t('workshop.costs.decisions.loading')} />
  return <LoadFailed text={t('workshop.costs.decisions.loadFailed')} onRetry={onRetry} />
}

function usePublish(changes: CostChange[] | null, change: (changes: CostChange[] | null) => void) {
  const last = useRef<string | undefined>(undefined)
  useEffect(() => {
    const snapshot = JSON.stringify(changes)
    if (snapshot === last.current) return
    last.current = snapshot
    change(changes)
  }, [changes, change])
}
