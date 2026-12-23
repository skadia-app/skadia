import { useEffect, useRef, useState } from 'react'
import { Wrench } from 'lucide-react'
import { createPortal } from 'react-dom'
import { useTranslation } from 'react-i18next'
import type { ServiceEvent } from '@/api/workshop'
import { useAuthSessionRevision } from '@/lib/authSession'
import { compareChangeInstants } from '../changeTimeValue'
import { formatChangeInstant } from '../dates'
import { useCurrentUserId } from '@/providers/UserProvider'
import { fieldClass, inputClass, linkClass, mutedClass, secondaryClass } from '../controls'
import { CorrectionDialog } from './CorrectionDialog'
import { TargetLink } from './HistoryFacts'
import { HistoryEventItem } from './HistoryEventItem'
import {
  historyEvents,
  historyFilters,
  loadedSince,
  matchesFilter,
  type HistoryEvent,
  type HistoryFilter,
} from './historyEvents'
import type { WorkshopHistoryProps, HistoryEdit } from './types'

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
  const { view, historicalTarget, onRetroactive, hasMore, onLoadMore } = props
  const operations = props.operations ?? view.operations ?? []
  const [filter, setFilter] = useState<HistoryFilter>('all')
  const [editor, setEditor] = useState<HistoryEdit | null>(null)
  const operationList = useRef<HTMLUListElement>(null)
  const focusedNode = useRef<HTMLElement | null>(null)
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

  function changeEditor(next: HistoryEdit | null) {
    setEditor(next)
    props.onEditingChange?.(next)
  }

  useEffect(() => {
    if (props.focusId) setFilter('all')
  }, [props.focusId])

  useEffect(() => {
    const id = props.focusId
    const list = operationList.current
    if (!id || !list) return
    const target = Array.from(list.querySelectorAll<HTMLElement>('[data-operation]')).find(
      node => node.dataset.operation === id,
    )
    if (target && target !== focusedNode.current) {
      focusedNode.current = target
      target.focus({ preventScroll: true })
      target.scrollIntoView?.({ block: 'nearest' })
    }
  }, [props.focusId, operations])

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
      {entries.length ? (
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
              />
            ),
          )}
        </ul>
      ) : (
        <p className={mutedClass}>
          {t(hasMore?.operations ? 'workshop.history.event.noLoadedMatches' : 'workshop.history.event.empty')}
        </p>
      )}
      {hasMore?.operations && onLoadMore && (
        <button
          type="button"
          className={secondaryClass}
          disabled={props.loadingMore?.operations}
          onClick={() => onLoadMore('operations')}
        >
          {t(props.loadingMore?.operations ? 'workshop.parts.loading' : 'workshop.history.actions.more')}
        </button>
      )}
      {editor &&
        createPortal(
          <CorrectionDialog {...props} editor={editor} operations={operations} onClose={() => changeEditor(null)} />,
          document.body,
        )}
    </section>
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
