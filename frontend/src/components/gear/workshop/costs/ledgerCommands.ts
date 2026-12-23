import type {
  WorkshopRef,
  WorkshopTarget,
  ServiceEvent,
  CostPosting,
  CostReceipt,
  WorkshopCostView,
} from '@/api/workshop'
import { parseLegacyId } from '../legacyReference'
import type { GearDocument } from '@/api/types'
import { formatMoney, parseCurrency } from '@/lib/currency'
import type { OriginalChangeTime, ResolvedChangeTime } from '../changeTimeValue'
import { toUnits, unitsToAmount } from './costBreakdown'
import type { CostCancellation, CostChange, CostEntry, CostPayload, CostRow } from './types'
import { targetKey } from '../rows'

export const stockTarget: WorkshopRef = { kind: 'account' }
export const stockPayer = ':stock'

export function costTargetKey(target?: WorkshopTarget) {
  return target?.id && target.kind ? targetKey(target) : ':account'
}

const grouped =
  /^\d{1,3}(?:(?:\.\d{3})+,\d+|(?:,\d{3})+\.\d+|(?:\.\d{3}){2,}|(?:,\d{3}){2,}|(?:[\s'’]\d{3})+(?:[.,]\d+)?)$/

/** Takes away separators that can only group thousands: "2.000,50" and "2,000.50" both mean 2000.5. */
function withoutGroups(text: string) {
  if (!grouped.test(text)) return text
  const decimal =
    text.match(/[\s'’]/) || new Set(text.match(/[.,]/g)).size > 1 ? text.match(/[.,]\d+$/)?.[0] : undefined
  const whole = decimal ? text.slice(0, -decimal.length) : text
  return whole.replace(/\D/g, '') + (decimal ?? '')
}

export function parseAmount(raw: string): string | undefined {
  const match = withoutGroups(raw.trim()).match(/^(\d{1,38})(?:[.,](\d{1,18}))?$/)
  if (!match) return undefined
  const whole = match[1].replace(/^0+(?=\d)/, '')
  const fraction = match[2]?.replace(/0+$/, '')
  return fraction ? `${whole}.${fraction}` : whole
}

/** What the shares leave of an amount, in exact units: negative when they exceed it. Shares without an amount count nothing. */
export function remainingUnits(amount: string, shares: readonly string[]) {
  const whole = toUnits(parseAmount(amount))
  if (whole === undefined) return undefined
  return shares.reduce((rest, share) => rest - (toUnits(parseAmount(share)) ?? 0n), whole)
}

/** Whether the shares, at least so many, add up to the whole amount. */
export function exactSplit(amount: string, shares: readonly string[], least = 2) {
  return (
    shares.length >= least &&
    shares.every(share => parseAmount(share) !== undefined) &&
    remainingUnits(amount, shares) === 0n
  )
}

/** The bookings with an amount that belong to a receipt. */
export function bookedShares(receiptId: string, postings: readonly CostPosting[]) {
  return postings.filter(posting => posting.state === 'booked' && posting.receiptIds?.includes(receiptId))
}

/** What the bookings of a split receipt leave of its amount; nothing for other receipts and once it is used up. */
export function openRest(receipt: CostReceipt | undefined, postings: readonly CostPosting[]) {
  if (!receipt?.split || !receipt.amount) return undefined
  const rest = remainingUnits(
    receipt.amount,
    bookedShares(receipt.id, postings).map(posting => posting.amount ?? ''),
  )
  return rest !== undefined && rest > 0n ? unitsToAmount(rest) : undefined
}

interface Money {
  amount?: string
  currency?: string
}

/** What a receipt states: the ledger's record first, else what was noted with its file. */
export function receiptMoney(receipt?: Money, document?: GearDocument): Money {
  // Files stored without an amount can carry a currency nobody chose.
  const noted = document?.document_amount == null ? undefined : document
  return {
    amount: receipt?.amount || (noted && String(noted.document_amount)),
    currency: receipt?.currency || noted?.document_currency,
  }
}

/**
 * Starting values of the money fields. The account's currency is offered only for an amount still to be entered;
 * a recorded amount without a currency waits for an explicit choice.
 */
export function offeredMoney(known: Money, accountCurrency?: string) {
  return { amount: known.amount ?? '', currency: known.currency || (known.amount ? '' : (accountCurrency ?? '')) }
}

export function formatCostAmount(amount: string | undefined | null, code: string | undefined, lang: string) {
  const value = typeof amount === 'string' && /^\d+(?:\.\d+)?$/.test(amount) ? amount : undefined
  if (value === undefined) return '—'
  const currency = code && parseCurrency(code)
  const format = new Intl.NumberFormat(lang, currency ? { style: 'currency', currency } : undefined)
  const minDigits = format.resolvedOptions().minimumFractionDigits ?? 0
  const [whole, fraction = ''] = value.split('.')
  const digits = fraction.padEnd(minDigits, '0')
  const digitFormat = new Intl.NumberFormat(lang, { useGrouping: false })
  const separator = new Intl.NumberFormat(lang).formatToParts(0.1).find(part => part.type === 'decimal')?.value ?? '.'
  const localized = [...digits].map(digit => digitFormat.format(Number(digit))).join('')
  const parts = format.formatToParts(BigInt(whole))
  if (parts.some(part => part.type === 'fraction')) {
    return parts.map(part => (part.type === 'fraction' ? localized : part.value)).join('')
  }
  const lastInteger = parts.map(part => part.type).lastIndexOf('integer')
  return parts
    .map((part, index) => (index === lastInteger && digits ? part.value + separator + localized : part.value))
    .join('')
}

/** Amount without a known currency: two decimals and no currency sign, so it cannot pass for a priced amount. */
export function formatBareAmount(amount: string | undefined | null, lang: string) {
  const value = typeof amount === 'string' && /^\d+(?:\.\d+)?$/.test(amount) ? Number(amount) : undefined
  if (value === undefined) return '—'
  return formatMoney(value, undefined, lang)
}

/** Cost per unit of use, rounded for comparison: two decimals, or three significant digits below one cent. */
export function formatRatio(value: number | undefined, code: string | undefined, lang: string) {
  if (value === undefined || !Number.isFinite(value)) return '—'
  const currency = code ? parseCurrency(code) : undefined
  const digits: Intl.NumberFormatOptions =
    value > 0 && value < 0.01 ? { maximumSignificantDigits: 3 } : { minimumFractionDigits: 2, maximumFractionDigits: 2 }
  return new Intl.NumberFormat(lang, currency ? { style: 'currency', currency, ...digits } : digits).format(value)
}

export function costCommand(
  target: WorkshopRef,
  time: string | Extract<ResolvedChangeTime, { ok: true }>,
  cost: CostPayload,
  supersedes?: string,
): CostChange {
  const { at, anchor, beforeId } =
    typeof time === 'string' ? { at: time, anchor: undefined, beforeId: undefined } : time
  return { kind: 'cost', target, at, beforeId, data: { cost, anchor }, supersedes }
}

export function costTarget(posting: CostPosting) {
  return posting.target?.id ? posting.target : stockTarget
}

/** Whose costs an expense most likely is: the equipment itself, or the one a part is mounted on; empty when open. */
export function suggestedPayer(target: WorkshopTarget | undefined, rows: readonly CostRow[]) {
  if (target?.kind === 'gear') return target.id
  return rows.find(row => target && targetKey(row.target) === targetKey(target))?.today?.gearId ?? ''
}

export function payerEntry(value: string) {
  return value === stockPayer ? { storage: true } : { payerGearId: value || undefined }
}

export function serviceReference(event: Pick<ServiceEvent, 'legacy' | 'id'>) {
  return event.legacy ? { legacyServiceId: event.id } : { serviceId: event.id }
}

export function createReceipt(receipt: CostReceipt, at: string, costs?: WorkshopCostView | null) {
  const { id, amount, currency, split } = receipt
  return costCommand(stockTarget, at, { receipt: { id, amount, currency, split } }, costs?.receiptOperations?.[id])
}

export function registerReceiptLinks(ids: readonly string[], at: string, costs?: WorkshopCostView | null) {
  const known = new Set(costs?.receipts?.map(receipt => receipt.id))
  return [...new Set(ids)].filter(id => !known.has(id)).map(id => createReceipt({ id }, at))
}

/** The time a posting was recorded with, if it has one. */
export function postingTime(posting?: CostPosting, costs?: WorkshopCostView | null): OriginalChangeTime | undefined {
  if (!posting?.at) return undefined
  const anchor = costs?.anchors?.[posting.id]
  return {
    at: posting.at,
    anchor: anchor && { activityId: anchor.activityId, boundary: anchor.boundary },
    drifted: anchor?.drifted,
  }
}

export function editPosting(
  costs: WorkshopCostView,
  original: CostPosting,
  entry: Partial<CostEntry>,
  time: CostChange['at'] | Extract<ResolvedChangeTime, { ok: true }>,
) {
  const {
    kind,
    state,
    payerGearId,
    storage,
    amount,
    currency,
    serviceId,
    fundingPostingId,
    chargeReceiptId,
    receiptIds,
  } = original
  return costCommand(
    costTarget(original),
    time,
    {
      posting: {
        kind,
        state: state === 'ambiguous' ? 'unknownPrice' : state,
        payerGearId,
        storage,
        amount,
        currency,
        ...(serviceId ? serviceReference({ id: serviceId, legacy: costs.legacyServices?.includes(serviceId) }) : {}),
        fundingPostingId,
        chargeReceiptId,
        receiptIds,
        ...entry,
        legacy: parseLegacyId(original.id),
      },
    },
    costs.operations?.[original.id],
  )
}

export function postingDecision(posting: CostPosting, action: CostCancellation, at: string) {
  return costCommand(costTarget(posting), at, { decision: { postingId: posting.id, action } })
}
