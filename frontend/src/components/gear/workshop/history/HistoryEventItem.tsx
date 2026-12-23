import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { formatChangeInstant } from '../dates'
import { linkClass, mutedClass } from '../controls'
import { HistoryOperationFacts, OperationIcon, type FactProps } from './HistoryFacts'
import type { HistoryEvent } from './historyEvents'

// Some requests record many entries; the rest opens on request.
const shownEntries = 4

type EventProps = FactProps & {
  event: HistoryEvent
}

/** One change with what it did. */
export function HistoryEventItem({ event, ...props }: EventProps) {
  const { t, i18n } = useTranslation()
  const { operations, at } = event
  const lead = operations[0]
  const single = operations.length === 1
  const [all, setAll] = useState(false)
  const hidden = all ? 0 : Math.max(0, operations.length - shownEntries)
  const limit = all ? undefined : shownEntries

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
        {operations.slice(0, limit).map(operation => (
          <HistoryOperationFacts key={operation.id} operation={operation} brief {...props} />
        ))}
        {hidden > 0 && (
          <button type="button" className={linkClass} onClick={() => setAll(true)}>
            {t('workshop.history.event.showMore', { count: hidden })}
          </button>
        )}
      </div>
    </li>
  )
}
