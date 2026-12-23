import { useContext, useEffect, useRef, useState, type ComponentProps, type ReactNode } from 'react'
import { Ellipsis, Pencil } from 'lucide-react'
import { createPortal } from 'react-dom'
import { useTranslation } from 'react-i18next'
import {
  useWorkshop,
  type WorkshopTarget,
  type CostKind,
  type CostPosting,
  type CurrencyCost,
  type WorkshopCostView,
} from '@/api/workshop'
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'
import { useAuthSessionRevision } from '@/lib/authSession'
import { useCurrentUserId } from '@/providers/UserProvider'
import { compareChangeInstants } from '../changeTimeValue'
import { CostNames } from './costNames'
import { inputClass, linkClass, mutedClass, primaryClass, secondaryClass } from '../controls'
import { AttachEvidence, exactDuplicate, MergeDuplicate, ReversePosting } from './CostDecisions'
import {
  breakdownOf,
  categoryTotal,
  type CostCategory,
  costCategories,
  isPartialSum,
  sumPostings,
  unitsToAmount,
} from './costBreakdown'
import { useCurrencyOrder } from './currencyOrder'
import { formatCostAmount } from './ledgerCommands'
import { PostingEditor } from './PostingEditor'
import { type PostingFacts, usePostingFacts, withoutCurrency } from './PostingFacts'
import { deletedReceipts, ReceiptLinks } from './ReceiptControls'
import { ReceiptRest } from './ReceiptRest'
import { SplitEditor } from './SplitEditor'
import { useSplitRest } from './splitReceipts'
import { useUsageRatio } from './usageRatio'
import type { CostChange, WorkshopCostsProps } from './types'
import { WorkshopDialog } from '../WorkshopDialog'
import { LoadFailed, Loading } from '../readState'
import { uniqueRows } from '../rows'
import { useTimeRecords } from '../useTimeRecords'

type Editor =
  | { kind: 'posting'; posting?: CostPosting; receiptId?: string }
  | { kind: 'split'; receiptId?: string }
  | { kind: 'evidence'; receiptId: string }
  | { kind: 'reverse'; posting: CostPosting }
  | { kind: 'duplicate'; posting: CostPosting }

export function WorkshopCosts(props: WorkshopCostsProps) {
  const user = useCurrentUserId()
  const session = useAuthSessionRevision()
  const known = useContext(CostNames)
  const names = new Map([
    ...known,
    ...Object.entries(props.allCosts?.names ?? {}),
    ...Object.entries(props.costs?.names ?? {}),
  ])
  return (
    <CostNames value={names}>
      <CostsPanel key={`${user}:${session}`} {...props} />
    </CostNames>
  )
}

function CostsPanel(props: WorkshopCostsProps) {
  const { t, i18n } = useTranslation()
  const [filter, setFilter] = useState<CostKind | 'all'>('all')
  const [editor, setEditor] = useState<Editor | null>(null)
  const { costs, rows, documents, query, zone, onTargetSelect, allCosts } = props
  const postings = costs?.postings ?? []
  const undated = costs?.undated ?? []
  const listed = [...postings, ...undated]
  const ledger = allCosts ?? costs
  const related = (costs?.relatedPurchases ?? []).filter(posting => !listed.some(item => item.id === posting.id))
  const relevantIds = new Set([...listed, ...related].flatMap(item => item.receiptIds ?? []))
  for (const issue of costs?.issues ?? []) if (issue.receiptId) relevantIds.add(issue.receiptId)
  for (const document of documents ?? []) {
    if ((!query.gear && !query.part) || document.gear_id === query.gear || document.component_id === query.part) {
      if (document.doc_type === 'receipt' || document.doc_type === 'invoice') relevantIds.add(document.id)
    }
  }
  if (!query.gear && !query.part) for (const receipt of costs?.receipts ?? []) relevantIds.add(receipt.id)
  const receipts = [...relevantIds].sort()
  const visible = postings.filter(item => filter === 'all' || item.kind === filter).sort(byBookingDate)
  const visibleUndated = undated.filter(item => filter === 'all' || item.kind === filter).sort(byBookingDate)
  const deleted = deletedReceipts(ledger?.receipts)
  const restOf = useSplitRest(ledger?.receipts)
  const listProps = { rows, documents, zone, onTargetSelect, receipts: ledger?.receipts }
  const tableProps = { listProps, ledger: ledger?.postings ?? [], onEdit: setEditor, ownerId: query.gear }
  const postingList = useRef<HTMLElement>(null)
  const focused =
    props.focus && [...visible, ...visibleUndated].some(item => item.id === props.focus) ? props.focus : undefined

  useEffect(() => {
    if (!focused) return
    const item = [...(postingList.current?.querySelectorAll<HTMLElement>('[data-posting]') ?? [])].find(
      node => node.dataset.posting === focused,
    )
    item?.focus({ preventScroll: true })
    item?.scrollIntoView?.({ block: 'center' })
  }, [focused])

  return (
    <section className="space-y-5">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <h3 className="text-lg font-semibold">{t('workshop.costs.title')}</h3>
        <div className="flex flex-wrap gap-2">
          <button type="button" className={secondaryClass} onClick={() => setEditor({ kind: 'split' })}>
            {t('workshop.costs.actions.split')}
          </button>
          <button type="button" className={primaryClass} onClick={() => setEditor({ kind: 'posting' })}>
            {t('workshop.costs.actions.create')}
          </button>
        </div>
      </div>
      {costs ? (
        <CostOverview costs={costs} bounded={!!(query.from || query.through)} />
      ) : (
        props.pending && <Loading text={t('workshop.costs.loading')} rows={5} />
      )}
      {!!costs?.issues?.length && (
        <details className="rounded-lg border border-amber-200 px-3 py-2 text-sm dark:border-amber-800">
          <summary className="cursor-pointer rounded font-medium focus-visible:outline-2 focus-visible:outline-accent-DEFAULT">
            {t('workshop.costs.issues.count', { count: costs.issues.length })}
          </summary>
          <ul className="mt-2 space-y-2">
            {costs.issues.map(issue => {
              const posting = listed.find(item => item.id === issue.postingId)
              return (
                <li
                  key={`${issue.code}:${issue.postingId ?? issue.receiptId}`}
                  className="flex flex-wrap items-center gap-2"
                >
                  <span>{t(`workshop.costs.issues.${issue.code}`)}</span>
                  {posting && (
                    <button type="button" className={linkClass} onClick={() => setEditor({ kind: 'posting', posting })}>
                      {t('workshop.costs.actions.reviewPosting')}
                    </button>
                  )}
                  {issue.receiptId && (
                    <ReceiptLinks ids={[issue.receiptId]} documents={documents} receipts={ledger?.receipts} />
                  )}
                </li>
              )
            })}
          </ul>
        </details>
      )}
      {costs && (
        <section ref={postingList} className="space-y-3">
          <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-2">
            <h4 className="text-sm font-semibold">{t('workshop.costs.postings.title')}</h4>
            <label className="flex items-center gap-2 text-sm text-neutral-600 dark:text-neutral-400">
              <span className="whitespace-nowrap">{t('workshop.costs.fields.kind')}</span>
              <select
                className={`${inputClass} w-auto`}
                value={filter}
                onChange={event => setFilter(event.target.value as CostKind | 'all')}
              >
                <option value="all">{t('workshop.costs.fields.allPostings')}</option>
                {(['purchase', 'service', 'document'] as const).map(item => (
                  <option key={item} value={item}>
                    {t(`workshop.costs.kinds.${item}`)}
                  </option>
                ))}
              </select>
            </label>
          </div>
          {visible.length ? (
            <PostingTable postings={visible} focused={focused} {...tableProps}>
              <PostingSum postings={visible} bounded={!!(query.from || query.through)} />
            </PostingTable>
          ) : (
            <p className={mutedClass}>{t('workshop.costs.postings.empty')}</p>
          )}
          <p className="text-xs text-neutral-600 dark:text-neutral-400">{t('workshop.costs.postings.dateRule')}</p>
          {!!visibleUndated.length && (
            <section className="space-y-2" aria-label={t('workshop.costs.postings.undated.title')}>
              <h4 className="text-sm font-semibold">{t('workshop.costs.postings.undated.title')}</h4>
              <p className={mutedClass}>{t('workshop.costs.postings.undated.help')}</p>
              <PostingTable postings={visibleUndated} focused={focused} {...tableProps} />
            </section>
          )}
        </section>
      )}
      {!!related.length && (
        <section className="space-y-2">
          <h4 className="text-sm font-semibold">{t('workshop.costs.postings.related')}</h4>
          <p className={mutedClass}>{t('workshop.costs.postings.relatedHelp')}</p>
          {related.some(withoutCurrency) && <p className={mutedClass}>{t('workshop.costs.postings.legacyAmount')}</p>}
          <PostingTable postings={[...related].sort(byBookingDate)} related {...tableProps} />
        </section>
      )}
      {!!costs && !!receipts.length && (
        <section className="space-y-2">
          <h4 className="text-sm font-semibold">{t('workshop.costs.receipts.title')}</h4>
          <ul className="divide-y divide-neutral-200 dark:divide-neutral-800">
            {receipts.map(id => {
              const receipt = ledger?.receipts?.find(item => item.id === id)
              const attached = ledger?.postings?.filter(posting => posting.receiptIds?.includes(id)) ?? []
              const charged = receipt?.split
                ? !restOf(id)?.unshared
                : attached.some(posting => posting.state === 'booked')
              return (
                <li key={id} className="flex flex-wrap items-start justify-between gap-3 py-2">
                  <div className="min-w-0 space-y-1">
                    <ReceiptLinks ids={[id]} documents={documents} receipts={ledger?.receipts} />
                    {receipt?.amount && (
                      <p className={mutedClass}>{formatCostAmount(receipt.amount, receipt.currency, i18n.language)}</p>
                    )}
                    {receipt?.ambiguous && <p className={mutedClass}>{t('workshop.costs.issues.ambiguousReceipt')}</p>}
                    {receipt?.split && (
                      <>
                        <p className={mutedClass}>{t('workshop.costs.receipts.split')}</p>
                        <ReceiptRest id={id} />
                      </>
                    )}
                  </div>
                  <div className="flex flex-wrap gap-2">
                    {ledger && !receipt?.split && !receipt?.deleted && (
                      <button
                        type="button"
                        className={linkClass}
                        onClick={() => setEditor({ kind: 'evidence', receiptId: id })}
                      >
                        {t('workshop.costs.actions.evidence')}
                      </button>
                    )}
                    {!charged && !receipt?.deleted && (
                      <button
                        type="button"
                        className={linkClass}
                        onClick={() => setEditor({ kind: 'posting', receiptId: id })}
                      >
                        {t('workshop.costs.actions.bookReceipt')}
                      </button>
                    )}
                    {!deleted.has(id) && (
                      <button
                        type="button"
                        className={linkClass}
                        onClick={() => setEditor({ kind: 'split', receiptId: id })}
                      >
                        {t(`workshop.costs.actions.${receipt?.split ? 'changeSplit' : 'split'}`)}
                      </button>
                    )}
                  </div>
                </li>
              )
            })}
          </ul>
        </section>
      )}
      {editor &&
        createPortal(
          <CostDialog
            key={editor.kind}
            editor={editor}
            props={props}
            onCreate={() => setEditor({ kind: 'posting' })}
            onClose={() => setEditor(null)}
          />,
          document.body,
        )}
    </section>
  )
}

const postingLine =
  'grid grid-cols-[minmax(0,1fr)_auto_auto] items-start gap-x-3 @2xl:grid-cols-[7rem_minmax(0,1fr)_minmax(0,14rem)_minmax(6rem,auto)_4rem]'
const iconClass =
  'inline-flex size-8 cursor-pointer items-center justify-center rounded-lg text-neutral-600 hover:bg-neutral-100 hover:text-neutral-900 focus-visible:outline-2 focus-visible:outline-accent-DEFAULT dark:text-neutral-400 dark:hover:bg-neutral-800 dark:hover:text-neutral-100'

interface PostingListProps extends Omit<Parameters<typeof PostingFacts>[0], 'posting'> {
  onTargetSelect?: (target: WorkshopTarget) => void
}

/**
 * Postings with one line each: date, item, kind and amount in aligned columns where there is room; in a
 * narrow box date and kind share the second line. Children follow the last line, e.g. the sum.
 */
function PostingTable({
  postings,
  focused,
  related = false,
  ownerId,
  listProps,
  ledger,
  onEdit,
  children,
}: {
  postings: readonly CostPosting[]
  focused?: string
  /** Purchases booked elsewhere: they are only shown, unless their currency is missing. */
  related?: boolean
  /** The equipment of the page; only postings that count towards something else name it. */
  ownerId?: string
  listProps: PostingListProps
  ledger: readonly CostPosting[]
  onEdit: (editor: Editor) => void
  children?: ReactNode
}) {
  const { t } = useTranslation()
  return (
    <div className="@container">
      <div className="rounded-xl border border-neutral-200 dark:border-neutral-800">
        <div
          className={`${postingLine} hidden rounded-t-xl border-b border-neutral-200 bg-neutral-50 px-4 py-2 text-xs text-neutral-600 @2xl:grid dark:border-neutral-800 dark:bg-neutral-800/40 dark:text-neutral-400`}
          aria-hidden="true"
        >
          <span>{t('workshop.costs.table.date')}</span>
          <span>{t('workshop.costs.table.item')}</span>
          <span>{t('workshop.costs.table.kind')}</span>
          <span className="text-end">{t('workshop.costs.table.amount')}</span>
          <span />
        </div>
        <ul className="divide-y divide-neutral-200 dark:divide-neutral-800">
          {postings.map(posting => (
            <PostingRow
              key={posting.id}
              posting={posting}
              focused={posting.id === focused}
              related={related}
              ownerId={ownerId}
              listProps={listProps}
              duplicate={!related && ledger.some(item => exactDuplicate(posting, item))}
              onEdit={onEdit}
            />
          ))}
        </ul>
        {children}
      </div>
    </div>
  )
}

function PostingRow({
  posting,
  focused,
  related,
  ownerId,
  listProps,
  duplicate,
  onEdit,
}: {
  posting: CostPosting
  focused: boolean
  related: boolean
  ownerId?: string
  listProps: PostingListProps
  duplicate: boolean
  onEdit: (editor: Editor) => void
}) {
  const { t } = useTranslation()
  const { rows, zone, documents, receipts, onTargetSelect } = listProps
  const facts = usePostingFacts(posting, rows, zone)
  const kind = t(`workshop.costs.kinds.${posting.kind}`)
  const date = posting.at ? <time dateTime={posting.at}>{facts.date}</time> : t('workshop.costs.issues.unknownDate')
  // Without an owner, as in the account's list, every posting names what it counts towards.
  const elsewhere = facts.payer !== undefined && (!ownerId || posting.payerGearId !== ownerId)
  const name = facts.name ?? kind
  return (
    <li
      data-posting={posting.id}
      tabIndex={focused ? -1 : undefined}
      aria-current={focused ? 'true' : undefined}
      className={`${postingLine} px-4 py-2.5 text-sm focus-visible:outline-2 focus-visible:outline-accent-DEFAULT ${focused ? 'bg-accent-DEFAULT/10 dark:bg-accent-DEFAULT/15' : ''}`}
    >
      <span
        className={`hidden text-neutral-600 tabular-nums @2xl:block dark:text-neutral-400 ${posting.at ? 'whitespace-nowrap' : ''}`}
      >
        {date}
      </span>
      <div className="min-w-0 space-y-0.5 wrap-anywhere">
        {facts.name && onTargetSelect && posting.target?.kind === 'part' ? (
          <button
            className={`${linkClass} text-start font-medium`}
            type="button"
            onClick={() => posting.target && onTargetSelect(posting.target)}
          >
            {facts.name}
          </button>
        ) : (
          <p className="font-medium">{name}</p>
        )}
        <p className="text-xs text-neutral-600 @2xl:hidden dark:text-neutral-400">
          {date} · {kind}
        </p>
        {elsewhere && (
          <p className="text-xs text-neutral-600 dark:text-neutral-400">
            {t('workshop.costs.postings.paidBy', { payer: facts.payer })}
          </p>
        )}
        {posting.fundingPostingId && (
          <p className="text-xs text-neutral-600 dark:text-neutral-400">{t('workshop.costs.fields.fundingHelp')}</p>
        )}
        <ReceiptLinks ids={posting.receiptIds} documents={documents} receipts={receipts} />
        {related && withoutCurrency(posting) && (
          <button type="button" className={linkClass} onClick={() => onEdit({ kind: 'posting', posting })}>
            {t('workshop.costs.actions.completePosting')}
          </button>
        )}
      </div>
      <span className="hidden text-neutral-600 @2xl:block dark:text-neutral-400">{kind}</span>
      <p className="max-w-40 text-end font-semibold tabular-nums">{facts.amount}</p>
      <div className="-my-1.5 flex justify-end">
        {!related && (
          <>
            <button
              type="button"
              className={`${iconClass} @max-2xl:hidden`}
              aria-label={t('workshop.costs.actions.editNamed', { name })}
              title={t('gearPages.actions.edit')}
              onClick={() => onEdit({ kind: 'posting', posting })}
            >
              <Pencil className="size-4" aria-hidden="true" />
            </button>
            <DropdownMenu>
              <DropdownMenuTrigger asChild>
                <button
                  type="button"
                  className={iconClass}
                  aria-label={t('workshop.costs.actions.moreNamed', { name })}
                >
                  <Ellipsis className="size-4" aria-hidden="true" />
                </button>
              </DropdownMenuTrigger>
              <DropdownMenuContent align="end">
                <DropdownMenuItem onSelect={() => onEdit({ kind: 'posting', posting })}>
                  {t('gearPages.actions.edit')}
                </DropdownMenuItem>
                {duplicate && (
                  <DropdownMenuItem onSelect={() => onEdit({ kind: 'duplicate', posting })}>
                    {t('workshop.costs.actions.merge')}
                  </DropdownMenuItem>
                )}
                <DropdownMenuItem onSelect={() => onEdit({ kind: 'reverse', posting })}>
                  {t('workshop.costs.decisions.reverse')}
                </DropdownMenuItem>
              </DropdownMenuContent>
            </DropdownMenu>
          </>
        )}
      </div>
    </li>
  )
}

/**
 * Shares of one receipt can count towards several items, so they are edited
 * with the bookings of the whole account, also on the page of one item.
 */
function AccountSplit(props: ComponentProps<typeof SplitEditor>) {
  const { t } = useTranslation()
  const { gear, part } = props.query
  const known = useContext(CostNames)
  const account = useWorkshop({ view: 'costs' }, !!(gear || part))
  if (!gear && !part) return <SplitEditor {...props} />
  if (!account.data)
    return account.isError ? <LoadFailed onRetry={account.refetch} /> : <Loading text={t('workshop.costs.loading')} />
  const names = Object.entries(account.data.costs?.names ?? {})
  return (
    <CostNames value={new Map([...names, ...known])}>
      <SplitEditor {...props} allCosts={account.data.costs} rows={uniqueRows(props.rows, account.data.items)} />
    </CostNames>
  )
}

function CostDialog({
  editor,
  props,
  onCreate,
  onClose,
}: {
  editor: Editor
  props: WorkshopCostsProps
  onCreate: () => void
  onClose: () => void
}) {
  const { t } = useTranslation()
  const ledger = props.allCosts ?? props.costs
  const onReview = (changes: CostChange[]) => props.onReview(changes, onClose)
  const actions = { onReview, onClose }
  const changesSplit =
    editor.kind === 'split' && !!ledger?.receipts?.some(item => item.id === editor.receiptId && item.split)
  const { gear, part } = props.query
  const { records } = useTimeRecords(
    part ? { kind: 'part', id: part } : gear ? { kind: 'gear', id: gear } : undefined,
    gear,
    editor.kind === 'posting' || editor.kind === 'split',
  )

  return (
    <WorkshopDialog
      title={t(changesSplit ? 'workshop.costs.actions.changeSplit' : `workshop.costs.editor.${editor.kind}`)}
      onClose={onClose}
    >
      {editor.kind === 'posting' && (
        <PostingEditor {...props} {...records} {...actions} posting={editor.posting} receiptId={editor.receiptId} />
      )}
      {editor.kind === 'split' && (
        <AccountSplit {...props} {...records} {...actions} receiptId={editor.receiptId} onCreate={onCreate} />
      )}
      {editor.kind === 'evidence' && ledger && (
        <AttachEvidence {...props} {...actions} ledger={ledger} receiptId={editor.receiptId} />
      )}
      {editor.kind === 'reverse' && (
        <ReversePosting {...props} {...actions} posting={editor.posting} receipts={ledger?.receipts} />
      )}
      {editor.kind === 'duplicate' && (
        <MergeDuplicate {...props} {...actions} posting={editor.posting} postings={ledger?.postings ?? []} />
      )}
    </WorkshopDialog>
  )
}

function byBookingDate(a: CostPosting, b: CostPosting) {
  if (a.at && b.at) return compareChangeInstants(b.at, a.at) || a.id.localeCompare(b.id)
  return Number(!!b.at) - Number(!!a.at)
}

const categoryColor: Record<CostCategory, string> = {
  purchase: 'bg-accent-DEFAULT',
  parts: 'bg-teal-600',
  service: 'bg-amber-500',
  other: 'bg-neutral-400',
}

/** Total per currency with its split into purchase, parts and service, next to the cost per use. */
function CostOverview({ costs, bounded }: { costs?: WorkshopCostView | null; bounded: boolean }) {
  const { t, i18n } = useTranslation()
  const order = useCurrencyOrder()
  if (!costs?.totals?.length) return <p className={mutedClass}>{t('workshop.costs.postings.noTotals')}</p>
  const sums = sumPostings(costs.postings, bounded)
  const totals = [...costs.totals].sort((a, b) => order(a.currency, b.currency))
  return (
    <div className="space-y-3">
      {totals.map(total => {
        const split = breakdownOf(total, sums)
        const used = split ? costCategories.filter(category => split[category] > 0n) : []
        const whole = split && categoryTotal(split)
        return (
          <div key={total.currency} className="grid gap-3 md:grid-cols-2">
            <section
              className="space-y-3 rounded-xl border border-neutral-200 p-4 dark:border-neutral-800"
              aria-label={t('workshop.costs.overview.spending')}
            >
              <h4 className="text-sm font-semibold text-neutral-600 dark:text-neutral-400">
                {t('workshop.costs.overview.spending')}
              </h4>
              <p className="text-2xl font-semibold tabular-nums">
                {formatCostAmount(total.amount, total.currency, i18n.language)}
              </p>
              {!total.complete && <p className={mutedClass}>{t('workshop.costs.postings.partialTotal')}</p>}
              {/* With a single kind of cost a bar and a second amount would only repeat the total. */}
              {used.length === 1 && <p className={mutedClass}>{t(`workshop.costs.overview.categories.${used[0]}`)}</p>}
              {split && whole && used.length > 1 && (
                <>
                  <div
                    className="flex h-2.5 overflow-hidden rounded-full bg-neutral-200 dark:bg-neutral-700"
                    aria-hidden="true"
                  >
                    {used.map(category => (
                      <div
                        key={category}
                        className={categoryColor[category]}
                        style={{ width: `${(Number((split[category] * 10000n) / whole) / 100).toFixed(2)}%` }}
                      />
                    ))}
                  </div>
                  <ul className="space-y-1 text-sm">
                    {used.map(category => (
                      <li key={category} className="flex items-center justify-between gap-3">
                        <span className="flex items-center gap-2">
                          <span
                            className={`inline-block size-2.5 shrink-0 rounded-full ${categoryColor[category]}`}
                            aria-hidden="true"
                          />
                          {t(`workshop.costs.overview.categories.${category}`)}
                        </span>
                        <span className="font-medium tabular-nums">
                          {formatCostAmount(unitsToAmount(split[category]), total.currency, i18n.language)}
                        </span>
                      </li>
                    ))}
                  </ul>
                </>
              )}
            </section>
            <section
              className="space-y-3 rounded-xl border border-neutral-200 p-4 dark:border-neutral-800"
              aria-label={t('workshop.costs.overview.usage')}
            >
              <h4 className="text-sm font-semibold text-neutral-600 dark:text-neutral-400">
                {t('workshop.costs.overview.usage')}
              </h4>
              <UsageRatios total={total} className="space-y-2 text-sm" />
            </section>
          </div>
        )
      })}
    </div>
  )
}

/** Sum of the listed postings per currency, so a filtered list can be checked against the receipts. */
function PostingSum({ postings, bounded }: { postings: readonly CostPosting[]; bounded: boolean }) {
  const { t, i18n } = useTranslation()
  const order = useCurrencyOrder()
  const sums = [...sumPostings(postings, bounded)].sort(([a], [b]) => order(a, b))
  if (!sums.length) return null
  const partial = isPartialSum(postings, bounded)
  return (
    <dl className="space-y-1 rounded-b-xl border-t border-neutral-200 bg-neutral-50 px-4 py-2.5 text-sm font-semibold dark:border-neutral-800 dark:bg-neutral-800/40">
      {sums.map(([currency, entry]) => (
        <div key={currency} className="flex justify-between gap-3 pe-11 @2xl:pe-19">
          <dt>
            {sums.length > 1 ? t('workshop.costs.postings.sumIn', { currency }) : t('workshop.costs.postings.sum')}
            {partial && (
              <span className="ms-2 text-xs font-normal text-neutral-600 dark:text-neutral-400">
                {t('workshop.costs.postings.partialTotal')}
              </span>
            )}
          </dt>
          <dd className="tabular-nums">
            {formatCostAmount(unitsToAmount(categoryTotal(entry)), currency, i18n.language)}
          </dd>
        </div>
      ))}
    </dl>
  )
}

/** Cost per distance and per hour of one currency total, rounded for comparison. */
function UsageRatios({ total, className }: { total: CurrencyCost; className: string }) {
  const ratioOf = useUsageRatio()
  const ratios = (['perKm', 'perMovingHour'] as const).map(key => ratioOf(key, total[key], total.currency))
  return (
    <dl className={className}>
      {ratios.map(ratio => (
        <div key={ratio.label} className="flex flex-wrap justify-between gap-x-3">
          <dt>{ratio.label}</dt>
          <dd className="font-medium tabular-nums">{ratio.text}</dd>
        </div>
      ))}
    </dl>
  )
}
