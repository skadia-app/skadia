import { useEffect, useRef, useState } from 'react'
import { Wrench } from 'lucide-react'
import { createPortal } from 'react-dom'
import { useTranslation } from 'react-i18next'
import type { WorkshopInterval, WorkshopOperation, ServiceEvent } from '@/api/workshop'
import { useAuthSessionRevision } from '@/lib/authSession'
import { compareChangeInstants } from '../changeTimeValue'
import { formatChangeInstant } from '../dates'
import { useCurrentUserId } from '@/providers/UserProvider'
import { fieldClass, inputClass, linkClass, mutedClass, secondaryClass } from '../controls'
import { AnchorCorrections } from './AnchorCorrections'
import { CorrectionDialog } from './CorrectionDialog'
import { ExchangeList } from './ExchangeList'
import { HistoryOperationFacts, OperationTitle, TargetLink, type FactProps } from './HistoryFacts'
import { HistoryEventItem } from './HistoryEventItem'
import {
  historyEvents,
  historyFilters,
  joinTransfers,
  loadedSince,
  matchesFilter,
  type HistoryEvent,
  type HistoryFilter,
} from './historyEvents'
import { anchorDrifts } from '../activityAnchors'
import { timelineSections, type TimelineSection } from '../timelineLanes'
import { sameInterval } from './historyModel'
import { EvidenceList, IntervalDetail, IntervalList } from './IntervalHistory'
import { legacyActionLabel, legacyPointHelp, legacyPointLabel } from '../review/legacyPoints'
import { usageMetricLabels } from '@/lib/gearUsageMetrics'
import type { HistoryIntervalContext, HistorySection, WorkshopHistoryProps, HistoryEdit } from './types'

const tabs: HistorySection[] = ['intervals', 'operations', 'evidence', 'audit']
// Review points settled on a page of their own; the others are settled in the review.
const elsewhere = new Set(['booking', 'positions', 'service'])

export function WorkshopHistory(props: WorkshopHistoryProps) {
  const account = useCurrentUserId()
  const session = useAuthSessionRevision()
  const target = props.historicalTarget ?? props.view.part?.target ?? props.view.gear?.target
  return (
    <HistoryPanel key={`${account}:${session}:${target?.kind}:${target?.id}`} {...props} historicalTarget={target} />
  )
}

function HistoryPanel(props: WorkshopHistoryProps) {
  const { t } = useTranslation()
  const {
    view,
    historicalTarget,
    onTargetSelect,
    onRetroactive,
    renderTimeline,
    renderEvidence,
    onIntervalSelect,
    hasMore,
    onLoadMore,
    onReview,
  } = props
  const operations = props.operations ?? view.operations ?? []
  const audit = props.audit ?? view.audit ?? []
  const intervals = props.intervals ?? view.intervals ?? []
  const evidence = props.evidence ?? view.evidence ?? []
  const legacyConflicts = props.legacyConflicts ?? view.legacyConflicts ?? []
  const drifts = anchorDrifts(props.anchorIssues ?? view.anchorIssues ?? [])
  const [tab, changeTab] = useState<HistorySection>(
    props.section ?? (intervals.length || renderTimeline ? 'intervals' : 'operations'),
  )
  const activeSection = props.section ?? tab
  const [filter, setFilter] = useState<HistoryFilter>('all')
  const [editor, setEditor] = useState<HistoryEdit | null>(null)
  const [selection, setSelection] = useState<HistoryIntervalContext>()
  const [previousId, setPreviousId] = useState<string>()
  const detail = useRef<HTMLDivElement>(null)
  const auditList = useRef<HTMLUListElement>(null)
  const operationList = useRef<HTMLUListElement>(null)
  const focusedNode = useRef<HTMLElement | null>(null)
  const intervalTrigger = useRef<HTMLElement | null>(null)
  const selected = intervals.find(interval => sameInterval(interval, selection?.interval))
  const whole = selection?.whole ?? false
  const endReason =
    selected?.end &&
    operations.find(
      item =>
        item.data?.reason &&
        compareChangeInstants(item.at, selected.end ?? '') === 0 &&
        (item.data.moves?.some(move => move.partId === selected.partId) ||
          (item.kind === 'status' && item.target.kind === 'part' && item.target.id === selected.partId)),
    )?.data?.reason
  const auditIds = new Set(audit.map(item => item.id))
  const knownOps = new Map([...operations, ...audit].map(item => [item.id, item]))
  const showAudit = props.audit !== undefined || view.audit !== undefined || !!hasMore?.audit
  const relations = { exchanges: view.exchanges, batches: view.batches }
  const events = historyEvents(operations, relations).filter(event =>
    event.operations.some(operation => matchesFilter(operation, filter)),
  )
  // Maintenance taken over from older records has no operation until it is
  // corrected. It belongs to the operations nonetheless. Operations load
  // newest first: with more pages to come, only entries down to the oldest
  // loaded operation have their place in the list yet.
  const since = loadedSince(operations, props.focusId)
  const carried = filter === 'all' || filter === 'wear' ? (props.legacyServices ?? []) : []
  const services = carried.filter(
    event => !hasMore?.operations || (!!since && compareChangeInstants(event.at, since) >= 0),
  )
  const entries: (
    | { key: string; at: string; event: HistoryEvent }
    | { key: string; at: string; service: ServiceEvent }
  )[] = [
    ...events.map(event => ({ key: event.key, at: event.at, event })),
    ...services.map(service => ({ key: 'event:' + service.id, at: service.at, service })),
  ]
  // A stable sort keeps the events' own order at equal instants.
  entries.sort((a, b) => compareChangeInstants(b.at, a.at))

  function setSection(section: HistorySection) {
    changeTab(section)
    setSelection(undefined)
    props.onSectionChange?.(section)
  }

  function selectInterval(interval: WorkshopInterval) {
    intervalTrigger.current = document.activeElement instanceof HTMLElement ? document.activeElement : null
    const context = { interval, whole: false }
    setSelection(context)
    onIntervalSelect?.(context)
  }

  function changeWhole(whole: boolean) {
    if (!selected) return
    const context = { interval: selected, whole }
    setSelection(context)
    onIntervalSelect?.(context)
  }

  function closeInterval() {
    props.onIntervalClose?.()
    setSelection(undefined)
    intervalTrigger.current?.focus()
  }

  useEffect(() => {
    if (!selection || !detail.current) return
    detail.current.focus({ preventScroll: true })
    detail.current.scrollIntoView?.({ block: 'nearest' })
  }, [selection])

  function changeEditor(next: HistoryEdit | null) {
    setEditor(next)
    props.onEditingChange?.(next)
  }

  function showPrevious(id: string) {
    setPreviousId(id)
    if (props.onAuditFocus) props.onAuditFocus(id)
    else setSection('audit')
  }

  useEffect(() => {
    if (props.focusId) setFilter('all')
  }, [props.focusId])

  useEffect(() => {
    const id = activeSection === 'audit' ? (props.focusId ?? previousId) : props.focusId
    const list = activeSection === 'audit' ? auditList.current : operationList.current
    if (!id || !list || (activeSection !== 'audit' && activeSection !== 'operations')) return
    const target = Array.from(list.querySelectorAll<HTMLElement>('[data-operation]')).find(
      node => node.dataset.operation === id,
    )
    if (target && target !== focusedNode.current) {
      focusedNode.current = target
      target.focus({ preventScroll: true })
      target.scrollIntoView?.({ block: 'nearest' })
    }
  }, [activeSection, previousId, props.focusId, audit, operations])

  const intervalList = (shown: readonly TimelineSection[]) => (
    <IntervalList
      {...props}
      takenOverAt={view.takenOverAt}
      intervals={shown}
      selected={selected}
      onSelect={selectInterval}
    />
  )
  const lists = {
    intervals: () => (
      <>
        {/* The timeline switches between its chart and this list; without one the list stands alone. */}
        {renderTimeline
          ? renderTimeline({ intervals, selected, onSelect: selectInterval, renderList: intervalList })
          : intervals.length > 0 &&
            intervalList(
              intervals.flatMap(row =>
                timelineSections(row, props.snapshot ?? view.asOf ?? view.now, view.takenOverAt),
              ),
            )}
        {!intervals.length && <p className={mutedClass}>{t('workshop.history.interval.empty')}</p>}
        {selected && (
          <div
            className="rounded focus-visible:outline-2 focus-visible:outline-accent-DEFAULT"
            ref={detail}
            tabIndex={-1}
          >
            <IntervalDetail
              {...props}
              takenOverAt={view.takenOverAt}
              interval={selected}
              whole={whole}
              endReason={endReason || undefined}
              totals={whole ? (view.intervalTotals ?? {}) : selected.totals}
              evidence={evidence}
              more={hasMore?.evidence}
              loadingMore={props.loadingMore?.evidence}
              onMore={onLoadMore ? () => onLoadMore('evidence') : undefined}
              onWhole={onIntervalSelect && changeWhole}
              onClose={closeInterval}
              detailState={props.detailState}
              detailAfter={props.detailAfter}
              revision={view.revision}
              onReview={onReview}
            />
          </div>
        )}
      </>
    ),
    operations: () =>
      entries.length ? (
        <ul
          ref={operationList}
          className="divide-y divide-neutral-200 border-y border-neutral-200 dark:divide-neutral-800 dark:border-neutral-800"
        >
          {entries.map(entry =>
            'service' in entry ? (
              <CarriedService key={entry.key} event={entry.service} {...props} />
            ) : (
              <HistoryEventItem
                key={entry.key}
                {...props}
                event={entry.event}
                priorIdentities={view.priorIdentities}
                onEdit={changeEditor}
                onPrevious={showAudit ? showPrevious : undefined}
              />
            ),
          )}
        </ul>
      ) : (
        <p className={mutedClass}>
          {t(hasMore?.operations ? 'workshop.history.event.noLoadedMatches' : 'workshop.history.event.empty')}
        </p>
      ),
    evidence: () =>
      renderEvidence?.() ?? <EvidenceList {...props} evidence={evidence} loadingMore={props.loadingMore?.evidence} />,
    audit: () =>
      audit.length ? (
        <>
          <p className={mutedClass}>{t('workshop.history.audit.order')}</p>
          <ul
            ref={auditList}
            className="divide-y divide-neutral-200 border-y border-neutral-200 dark:divide-neutral-800 dark:border-neutral-800"
          >
            {[...audit]
              .sort((a, b) => b.sequence - a.sequence)
              .map(item => {
                const previous =
                  view.cancelled?.[item.id] ?? (item.supersedes ? knownOps.get(item.supersedes) : undefined)
                return (
                  <AuditEntry
                    key={item.id}
                    {...props}
                    operation={item}
                    previous={previous}
                    priorIdentities={view.priorIdentities}
                    onPrevious={previous && auditIds.has(previous.id) ? () => showPrevious(previous.id) : undefined}
                  />
                )
              })}
          </ul>
        </>
      ) : (
        <p className={mutedClass}>{t('workshop.history.audit.empty')}</p>
      ),
  }

  return (
    <section className="space-y-4">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <h3 className="text-lg font-semibold">{t('workshop.history.title')}</h3>
        {onRetroactive && (view.asOf || view.now) && (
          <button
            type="button"
            className={secondaryClass}
            onClick={() => {
              onRetroactive({ target: historicalTarget, at: view.asOf === view.now ? undefined : view.asOf })
            }}
          >
            {t('workshop.history.actions.retroactive')}
          </button>
        )}
      </div>
      <nav
        className="inline-flex max-w-full flex-wrap gap-1 rounded-lg bg-neutral-100 p-1 dark:bg-neutral-800"
        aria-label={t('workshop.history.title')}
      >
        {tabs
          .filter(section => section !== 'audit' || showAudit)
          .map(section => (
            <button
              key={section}
              type="button"
              aria-current={activeSection === section ? 'page' : undefined}
              className={`cursor-pointer rounded-md px-3 py-1.5 text-sm font-medium focus-visible:outline-2 focus-visible:outline-accent-DEFAULT ${activeSection === section ? 'bg-white text-accent-DEFAULT shadow-sm dark:bg-neutral-950' : 'text-neutral-700 hover:bg-white/60 dark:text-neutral-300 dark:hover:bg-neutral-700/60'}`}
              onClick={() => setSection(section)}
            >
              {t(`workshop.history.tabs.${section}`)}
            </button>
          ))}
      </nav>
      {!!drifts.length && (
        <AnchorCorrections
          {...props}
          drifts={drifts}
          operations={operations}
          onEdit={operation => changeEditor({ operation, mode: 'correct', useCurrentAnchor: true })}
          onGroup={onReview}
          onOpen={props.onOperationFocus}
        />
      )}
      {activeSection === 'operations' && (
        <label className={`${fieldClass} max-w-xs`}>
          {t('workshop.history.event.filter')}
          <select
            className={inputClass}
            value={filter}
            onChange={event => setFilter(event.target.value as HistoryFilter)}
          >
            {historyFilters.map(item => (
              <option value={item} key={item}>
                {t(`workshop.history.filters.${item}`)}
              </option>
            ))}
          </select>
        </label>
      )}
      {props.sectionLead}
      {props.sectionPlaceholder || lists[activeSection]()}
      {props.sectionState}
      {hasMore?.[activeSection] && onLoadMore && (
        <button
          type="button"
          className={secondaryClass}
          disabled={props.loadingMore?.[activeSection]}
          onClick={() => onLoadMore(activeSection)}
        >
          {t(props.loadingMore?.[activeSection] ? 'workshop.parts.loading' : 'workshop.history.actions.more')}
        </button>
      )}
      {!!legacyConflicts.length && activeSection === 'intervals' && (
        <details className="rounded-lg border border-amber-200 px-3 py-2 text-sm dark:border-amber-800">
          <summary className="cursor-pointer rounded font-medium focus-visible:outline-2 focus-visible:outline-accent-DEFAULT">
            {t('workshop.history.interval.unknownCount', { count: legacyConflicts.length })}
          </summary>
          <ul className="mt-2 divide-y divide-amber-100 dark:divide-amber-900">
            {legacyConflicts.map((item, index) => {
              const help = legacyPointHelp(item.code, t)
              return (
                <li key={`${item.target.id}:${item.code}:${item.record.id}:${index}`} className="space-y-1 py-2">
                  <p className="flex flex-wrap gap-x-2">
                    <TargetLink
                      target={item.target}
                      rows={props.rows}
                      targetLabel={props.targetLabel}
                      onTargetSelect={onTargetSelect}
                    />
                    <span className="font-medium">{legacyPointLabel(item.code, t)}</span>
                    {item.metric && usageMetricLabels[item.metric] && (
                      <span className={mutedClass}>{t(usageMetricLabels[item.metric])}</span>
                    )}
                  </p>
                  {help && <p className="text-xs text-neutral-600 dark:text-neutral-400">{help}</p>}
                  {props.onLegacyConflict && (
                    <button type="button" className={linkClass} onClick={() => props.onLegacyConflict?.(item)}>
                      {elsewhere.has(item.action)
                        ? legacyActionLabel(item, t)
                        : t('workshop.history.interval.resolveInReview')}
                    </button>
                  )}
                </li>
              )
            })}
          </ul>
        </details>
      )}
      {editor &&
        createPortal(
          <CorrectionDialog
            {...props}
            operationBatches={props.operationBatches ?? view.batches}
            editor={editor}
            operations={operations}
            drifts={anchorDrifts(props.anchorIssues ?? view.anchorIssues, props.correctionAnchorIssues)}
            onClose={() => changeEditor(null)}
          />,
          document.body,
        )}
    </section>
  )
}

/** One recorded version in the correction trail: what it did, or for a cancellation what it took back. */
function AuditEntry({
  operation,
  previous,
  onPrevious,
  ...props
}: WorkshopHistoryProps &
  Pick<FactProps, 'priorIdentities'> & {
    operation: WorkshopOperation
    previous?: WorkshopOperation
    onPrevious?: () => void
  }) {
  const { t } = useTranslation()
  const cancelled = operation.kind === 'cancel'
  const exchanges = props.view.exchanges?.[operation.id]
  return (
    <li
      tabIndex={-1}
      data-operation={operation.id}
      className="space-y-2 rounded py-3 focus-visible:outline-2 focus-visible:outline-accent-DEFAULT"
    >
      <p className={mutedClass}>
        {t('workshop.history.audit.entry', { number: operation.sequence })} ·{' '}
        {t(cancelled ? 'workshop.history.audit.cancelled' : 'workshop.history.audit.recordedVersion')}
      </p>
      <HistoryOperationFacts
        operation={operation}
        {...props}
        moves={!!exchanges?.length && <ExchangeList exchanges={joinTransfers(exchanges)} {...props} />}
      />
      {cancelled && previous && (
        <div className="space-y-1 border-s-2 border-neutral-200 ps-3 dark:border-neutral-700">
          <p className={mutedClass}>{t('workshop.history.audit.tookBack')}</p>
          <HistoryOperationFacts operation={previous} brief {...props} />
        </div>
      )}
      {previous && (!cancelled || onPrevious) && (
        <p className={mutedClass}>
          {!cancelled && (
            <>
              {t('workshop.history.audit.relatesTo')} · <OperationTitle operation={previous} />
            </>
          )}
          {!cancelled && onPrevious && ' · '}
          {onPrevious && (
            <button type="button" className={linkClass} onClick={onPrevious}>
              {t('workshop.history.audit.viewOriginal')}
            </button>
          )}
        </p>
      )}
    </li>
  )
}

/** A maintenance entry taken over from older records, shown among the operations. */
function CarriedService({ event, ...props }: WorkshopHistoryProps & { event: ServiceEvent }) {
  const { t, i18n } = useTranslation()
  const notes = [event.description, event.notes].filter(Boolean)
  return (
    <li className="flex items-start gap-3 py-3" data-service={event.id}>
      <Wrench className="mt-0.5 size-4 shrink-0 text-neutral-500 dark:text-neutral-400" aria-hidden="true" />
      <div className="min-w-0 flex-1 space-y-1">
        <p className="font-medium">{t('workshop.care.recorded.event')}</p>
        <TargetLink
          target={event.target}
          rows={props.rows}
          targetLabel={props.targetLabel}
          onTargetSelect={props.onTargetSelect}
        />
        {notes.map(text => (
          <p key={text} className={`wrap-anywhere whitespace-pre-wrap ${mutedClass}`}>
            {text}
          </p>
        ))}
        {props.onSnapshot && (
          <button type="button" className={linkClass} onClick={() => props.onSnapshot?.(event.at)}>
            {t('workshop.history.actions.snapshot')}
          </button>
        )}
      </div>
      <time className={`shrink-0 text-end tabular-nums ${mutedClass}`} dateTime={event.at}>
        {formatChangeInstant(event.at, i18n.language, props.zone)}
      </time>
    </li>
  )
}
