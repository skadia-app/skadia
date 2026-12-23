import { useTranslation } from 'react-i18next'
import {
  useWorkshop,
  useWorkshopPages,
  type WorkshopOperation,
  type WorkshopFilters,
  type WorkshopView,
  type CostPosting,
  type ServiceEvent,
} from '@/api/workshop'
import { WORKSHOP_PAGE_LIMIT } from '@/api/workshopGuard'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { compareChangeInstants } from './changeTimeValue'
import { ReceiptLinks } from './costs/ReceiptControls'
import type { CostPayload } from './costs/types'
import { useAmountText } from './costs/PostingFacts'
import { serviceKind, servicePayload } from './history/historyModel'
import { inlineLinkClass } from './controls'
import { partInstant } from './dates'
import { useRecords } from './useRecords'
import { LoadFailed, Loading, LoadMore } from './readState'
import { operationKindLabel } from './partPresentation'

type Entry =
  | { key: string; at: string; kind: string; operation: WorkshopOperation }
  | { key: string; at: string; kind: 'service'; event: ServiceEvent; postings: CostPosting[] }

/**
 * The operations of a part, oldest first, with the maintenance taken over
 * from older records: those entries have no operation of their own until
 * they are corrected, so they would otherwise be missing here.
 */
export function PartOperations({
  query,
  zone,
  onSnapshot,
}: {
  query: WorkshopFilters
  zone: string
  onSnapshot: (at: string) => void
}) {
  const { t } = useTranslation()
  const units = useUnitFormatters()
  const amountText = useAmountText()
  const events = useWorkshopPages({ ...query, section: 'operations', limit: 50 })
  const operations = events.data?.pages.flatMap(page => page.operations) ?? []
  const receipts = events.data?.pages.flatMap(page => page.receipts ?? []) ?? []
  const service = useRecords({ ...query, section: 'events', limit: WORKSHOP_PAGE_LIMIT }, true, true)
  const legacy = (service.view?.events ?? []).filter(event => event.legacy && !event.operationId)
  const costs = useWorkshop({ view: 'costs', part: query.part }, legacy.length > 0)
  const postings = costs.data?.costs?.postings ?? []
  // Operations arrive oldest first, page by page: an older entry belongs before the last loaded operation.
  const last = operations.at(-1)?.at
  const shown = legacy.filter(event => !events.hasNextPage || (last && compareChangeInstants(event.at, last) <= 0))
  const entries: Entry[] = [
    ...operations.map(operation => ({ key: operation.id, at: operation.at, kind: operation.kind, operation })),
    ...shown.map(event => ({
      key: 'event:' + event.id,
      at: event.at,
      kind: 'service' as const,
      event,
      postings: postings.filter(posting => posting.serviceId === event.id),
    })),
  ].sort((a, b) => compareChangeInstants(a.at, b.at))
  const amount = (posting: Pick<CostPosting, 'state' | 'amount' | 'currency'>) =>
    posting.state !== 'booked' || posting.amount === undefined
      ? t(`workshop.costs.states.${posting.state}`)
      : amountText(posting)
  const loaded = events.isSuccess && (service.view || service.failed)
  return (
    <div className="space-y-2">
      <h3 className="font-semibold">{t('workshop.parts.events')}</h3>
      {(events.isPending || service.pending) && <Loading />}
      {!entries.length && loaded && (
        <p className="text-sm text-neutral-500 dark:text-neutral-400">{t('workshop.parts.noEvents')}</p>
      )}
      <ol className="divide-y divide-neutral-200 dark:divide-neutral-800">
        {entries.map(entry => {
          const service = 'event' in entry ? { event: entry.event } : servicePayload(entry.operation)
          const recorded = 'event' in entry ? 'event' : serviceKind(entry.operation)
          const note = [
            service?.task?.name ?? service?.series?.name,
            service?.event?.description,
            service?.event?.notes,
          ].filter(Boolean)
          return (
            <li key={entry.key} className="flex flex-wrap items-baseline justify-between gap-x-2 py-2 text-sm">
              <div className="min-w-0">
                <span>{recorded ? t(`workshop.care.recorded.${recorded}`) : t(operationKindLabel(entry.kind))}</span>
                {note.map(text => (
                  <p key={text} className="wrap-anywhere whitespace-pre-wrap text-neutral-600 dark:text-neutral-400">
                    {text}
                  </p>
                ))}
                {'event' in entry &&
                  entry.postings.map(posting => (
                    <p key={posting.id} className="text-neutral-600 dark:text-neutral-400">
                      {amount(posting)}
                    </p>
                  ))}
                {'operation' in entry && <CostFacts operation={entry.operation} receipts={receipts} amount={amount} />}
              </div>
              <button type="button" className={inlineLinkClass} onClick={() => onSnapshot(entry.at)}>
                {partInstant(entry.at, zone, units.options.locale)}
              </button>
            </li>
          )
        })}
      </ol>
      {service.failed && <LoadFailed onRetry={service.retry} />}
      <LoadMore query={events} />
    </div>
  )
}

/** Amount and receipts of a cost entry; a receipt deleted since is named as such. */
function CostFacts({
  operation,
  receipts,
  amount,
}: {
  operation: WorkshopOperation
  receipts: NonNullable<WorkshopView['receipts']>
  amount: (posting: Pick<CostPosting, 'state' | 'amount' | 'currency'>) => string
}) {
  if (operation.kind !== 'cost') return null
  const cost = operation.data?.cost as CostPayload | undefined
  const posting = cost?.posting
  const ids = posting?.receiptIds?.length
    ? posting.receiptIds
    : posting?.chargeReceiptId
      ? [posting.chargeReceiptId]
      : cost?.receipt
        ? [cost.receipt.id]
        : undefined
  return (
    <>
      {posting && <p className="text-neutral-600 dark:text-neutral-400">{amount(posting)}</p>}
      <ReceiptLinks ids={ids} receipts={receipts} />
    </>
  )
}
