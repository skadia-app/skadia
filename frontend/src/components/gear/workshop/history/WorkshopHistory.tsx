import { useEffect, useRef, useState } from 'react'
import { createPortal } from 'react-dom'
import { useTranslation } from 'react-i18next'
import { useAuthSessionRevision } from '@/lib/authSession'
import { useCurrentUserId } from '@/providers/UserProvider'
import { mutedClass, secondaryClass } from '../controls'
import { CorrectionDialog } from './CorrectionDialog'
import { HistoryEventItem } from './HistoryEventItem'
import { historyEvents } from './historyEvents'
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
  const { view, hasMore, onLoadMore } = props
  const operations = props.operations ?? view.operations ?? []
  const [editor, setEditor] = useState<HistoryEdit | null>(null)
  const operationList = useRef<HTMLUListElement>(null)
  const focusedNode = useRef<HTMLElement | null>(null)
  const relations = { exchanges: view.exchanges, batches: view.batches }
  const events = historyEvents(operations, relations)

  function changeEditor(next: HistoryEdit | null) {
    setEditor(next)
    props.onEditingChange?.(next)
  }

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
      <h3 className="text-lg font-semibold">{t('workshop.history.title')}</h3>
      {events.length ? (
        <ul
          ref={operationList}
          className="divide-y divide-neutral-200 border-y border-neutral-200 dark:divide-neutral-800 dark:border-neutral-800"
        >
          {events.map(event => (
            <HistoryEventItem
              {...props}
              key={event.key}
              event={event}
              priorIdentities={view.priorIdentities}
              onEdit={changeEditor}
            />
          ))}
        </ul>
      ) : (
        <p className={mutedClass}>{t('workshop.history.event.empty')}</p>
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
