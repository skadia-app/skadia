import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import type { WorkshopOperation } from '@/api/workshop'
import { formatChangeInstant } from '../dates'
import { linkClass, mutedClass } from '../controls'
import { ExchangeList } from './ExchangeList'
import {
  HistoryEntryNumber,
  HistoryOperationFacts,
  OperationIcon,
  OperationTitle,
  OperationTarget,
  type FactProps,
} from './HistoryFacts'
import { eventFacts, exchangeTitle, joinTransfers, type HistoryEvent } from './historyEvents'
import { historyEditability, servicePayload } from './historyModel'
import type { WorkshopHistoryProps, HistoryEdit } from './types'
import { operationForEdit } from '../operationEdit'

// A change of a whole build lists many parts; the rest opens on request.
const shownEntries = 4

type EventProps = FactProps &
  Pick<WorkshopHistoryProps, 'historicalTarget' | 'onSnapshot' | 'onRetroactive' | 'onServiceCosts'> & {
    event: HistoryEvent
    focusId?: string
    onEdit: (edit: HistoryEdit) => void
    /** Opens an earlier version in the correction trail; absent without one. */
    onPrevious?: (id: string) => void
  }

/** One change with what it did. Its versions, order and corrections sit in the details. */
export function HistoryEventItem({ event, focusId, onEdit, onPrevious, ...props }: EventProps) {
  const { t, i18n } = useTranslation()
  const { operations, at } = event
  const exchanges = joinTransfers(event.exchanges)
  const lead = operationForEdit(operations[0])
  const single = operations.length === 1
  const focused = !single && operations.some(operation => operation.id === focusId)
  const [open, setOpen] = useState(focused)
  const [all, setAll] = useState(false)
  const [followed, setFollowed] = useState(focusId)
  // Open before the page moves the focus to an entry inside the details.
  if (followed !== focusId) {
    setFollowed(focusId)
    if (focused) setOpen(true)
  }
  const facts = eventFacts(event)
  const hidden = all ? 0 : Math.max(0, exchanges.length - shownEntries) + Math.max(0, facts.length - shownEntries)
  const limit = all ? undefined : shownEntries
  const { onSnapshot, onRetroactive } = props

  return (
    <li
      className="grid grid-cols-[1rem_minmax(0,1fr)] gap-x-3 gap-y-1 rounded py-3 focus-visible:outline-2 focus-visible:outline-accent-DEFAULT sm:grid-cols-[1rem_minmax(0,1fr)_auto]"
      data-event={event.key}
      data-operation={single ? lead.id : undefined}
      tabIndex={-1}
    >
      <OperationIcon operation={lead} className="mt-0.5 size-4 text-neutral-500 dark:text-neutral-400" />
      <time className={`tabular-nums sm:col-start-3 sm:row-start-1 sm:text-end ${mutedClass}`} dateTime={at}>
        {formatChangeInstant(at, i18n.language, props.zone, { dayAtMidnight: true })}
      </time>
      <div className="col-start-2 min-w-0 space-y-2 text-sm sm:row-start-1">
        {exchanges.length > 0 && (
          <div className="space-y-2">
            <p className="font-semibold">
              {lead.kind === 'move' ? t(exchangeTitle(event.exchanges)) : <OperationTitle operation={lead} />}
            </p>
            <ExchangeList exchanges={exchanges.slice(0, limit)} {...props} />
          </div>
        )}
        {facts.slice(0, limit).map(operation => (
          <HistoryOperationFacts
            key={operation.id}
            operation={operationForEdit(operation)}
            brief
            moved={event.moved.has(operation.id)}
            {...props}
          />
        ))}
        {hidden > 0 && (
          <button type="button" className={linkClass} onClick={() => setAll(true)}>
            {t('workshop.history.event.showMore', { count: hidden })}
          </button>
        )}
        <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
          {onSnapshot && (
            <button type="button" className={linkClass} onClick={() => onSnapshot(at)}>
              {t('workshop.history.actions.snapshot')}
            </button>
          )}
          {onRetroactive && (
            <button
              type="button"
              className={linkClass}
              onClick={() =>
                onRetroactive({
                  target: lead.target.kind === 'account' ? props.historicalTarget : lead.target,
                  at,
                  sourceOperation: lead,
                })
              }
            >
              {t('workshop.history.actions.retroactive')}
            </button>
          )}
        </div>
        <details open={open} onToggle={toggle => setOpen(toggle.currentTarget.open)}>
          <summary className={`w-fit ${linkClass}`}>
            {t('workshop.history.event.details', { count: operations.length })}
          </summary>
          <ul className="mt-2 space-y-3 border-s border-neutral-200 ps-3 dark:border-neutral-800">
            {operations.map(operation => (
              <li
                key={operation.id}
                className="space-y-1 rounded focus-visible:outline-2 focus-visible:outline-accent-DEFAULT"
                data-operation={single ? undefined : operation.id}
                tabIndex={single ? undefined : -1}
              >
                {!single && (
                  <p className="flex flex-wrap gap-x-2">
                    <span className="font-medium">
                      <OperationTitle operation={operationForEdit(operation)} />
                    </span>
                    <OperationTarget operation={operationForEdit(operation)} {...props} />
                  </p>
                )}
                <p className={`flex flex-wrap gap-x-2 empty:hidden ${mutedClass}`}>
                  <HistoryEntryNumber operation={operation} grouped={!single} />
                  {operation.supersedes && <span>{t('workshop.history.event.corrected')}</span>}
                </p>
                <OperationActions operation={operation} onEdit={onEdit} onPrevious={onPrevious} {...props} />
              </li>
            ))}
          </ul>
        </details>
      </div>
    </li>
  )
}

function OperationActions({
  operation,
  onEdit,
  onPrevious,
  onServiceCosts,
}: Pick<EventProps, 'onEdit' | 'onPrevious' | 'onServiceCosts'> & {
  operation: WorkshopOperation
}) {
  const { t } = useTranslation()
  const editability = historyEditability(operation)
  const { supersedes } = operation
  return (
    <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
      {editability === 'editable' && (
        <button type="button" className={linkClass} onClick={() => onEdit({ operation, mode: 'correct' })}>
          {t('workshop.history.actions.correct')}
        </button>
      )}
      {!operation.evidenceOnly &&
        (servicePayload(operationForEdit(operation))?.event || operation.kind === 'cost') &&
        onServiceCosts && (
          <button type="button" className={linkClass} onClick={() => onServiceCosts(operation)}>
            {t('workshop.costs.title')}
          </button>
        )}
      {editability !== 'recorded' && (
        <button type="button" className={linkClass} onClick={() => onEdit({ operation, mode: 'cancel' })}>
          {t('workshop.history.actions.cancelOperation')}
        </button>
      )}
      {supersedes && onPrevious && (
        <button type="button" className={linkClass} onClick={() => onPrevious(supersedes)}>
          {t('workshop.history.audit.viewOriginal')}
        </button>
      )}
    </div>
  )
}
