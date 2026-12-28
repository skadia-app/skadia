import { useId, useState, type ReactNode } from 'react'
import { createPortal } from 'react-dom'
import { useTranslation } from 'react-i18next'
import type { WorkshopOperation } from '@/api/workshop'
import { formatChangeInstant } from '../dates'
import { CareForm, linkClass, mutedClass, secondaryClass } from '../controls'
import { ActivityLink, OperationTitle, OperationTarget, type FactProps } from './HistoryFacts'
import type { AnchorDrift } from '../activityAnchors'
import { chronological, correctHistory, historyEditability } from './historyModel'
import type { HistoryChange } from './types'
import { WorkshopDialog } from '../WorkshopDialog'
import { operationForEdit } from '../operationEdit'

interface Props extends FactProps {
  drifts: readonly AnchorDrift[]
  operations: readonly WorkshopOperation[]
  onEdit: (operation: WorkshopOperation) => void
  onGroup: (changes: HistoryChange[], onCommitted: () => void) => void
  /** Opens an entry that is not among the loaded ones. */
  onOpen?: (operationId: string) => void
}

export function AnchorCorrections({ drifts, operations, onEdit, onGroup, onOpen, ...props }: Props) {
  const { t } = useTranslation()
  const [dialog, setDialog] = useState(false)
  const lookup = new Map(operations.map(operation => [operation.id, operation]))
  const candidates = drifts.flatMap(drift => {
    const operation = lookup.get(drift.operationId)
    return drift.current && operation && historyEditability(operation) === 'editable'
      ? [{ ...drift, current: drift.current, operation }]
      : []
  })
  // Without a current time the activity was deleted or lost its boundary; there is nothing to move the entry to.
  const moved = drifts.filter(drift => drift.current)
  const lost = drifts.filter(drift => !drift.current)
  const row = (drift: AnchorDrift) => (
    <DriftRow
      key={drift.operationId}
      drift={drift}
      operation={lookup.get(drift.operationId)}
      onEdit={onEdit}
      onGroup={onGroup}
      onOpen={onOpen}
      {...props}
    />
  )
  return (
    <>
      {!!moved.length && (
        <DriftGroup
          title={t('workshop.history.activity.driftTitle')}
          help={t('workshop.history.activity.driftHelp')}
          action={
            candidates.length > 1 && (
              <button className={secondaryClass} type="button" onClick={() => setDialog(true)}>
                {t('workshop.history.actions.reviewAnchors')}
              </button>
            )
          }
        >
          {moved.map(row)}
        </DriftGroup>
      )}
      {!!lost.length && (
        <DriftGroup title={t('workshop.history.activity.lostTitle')} help={t('workshop.history.activity.lostHelp')}>
          {lost.map(row)}
        </DriftGroup>
      )}
      {dialog &&
        createPortal(
          <AnchorChoice candidates={candidates} onClose={() => setDialog(false)} onGroup={onGroup} {...props} />,
          document.body,
        )}
    </>
  )
}

function DriftGroup({
  title,
  help,
  action,
  children,
}: {
  title: string
  help: string
  action?: ReactNode
  children: ReactNode
}) {
  const id = useId()
  return (
    <section
      className="space-y-2 rounded-lg border border-amber-200 px-3 py-2 dark:border-amber-800"
      aria-labelledby={id}
    >
      <h4 id={id} className="text-sm font-semibold">
        {title}
      </h4>
      <p className={mutedClass}>{help}</p>
      <ul className="divide-y divide-neutral-200 dark:divide-neutral-700">{children}</ul>
      {action}
    </section>
  )
}

function DriftRow({
  drift,
  operation,
  onEdit,
  onGroup,
  onOpen,
  ...props
}: FactProps & Pick<Props, 'onEdit' | 'onGroup' | 'onOpen'> & { drift: AnchorDrift; operation?: WorkshopOperation }) {
  const { t, i18n } = useTranslation()
  const editable = operation && historyEditability(operation) === 'editable' ? operation : undefined
  const effective = operation && operationForEdit(operation)
  return (
    <li className="flex flex-wrap items-start justify-between gap-2 py-2 text-sm">
      <div className="min-w-0 space-y-1">
        {drift.current && <ActivityLink id={drift.activityId} {...props} />}
        {effective && (
          <p>
            <OperationTitle operation={effective} /> · <OperationTarget operation={effective} {...props} />
          </p>
        )}
        <p className={mutedClass}>
          {t('workshop.history.activity.recorded', { at: formatChangeInstant(drift.at, i18n.language, props.zone) })}
        </p>
        {drift.current && (
          <p className={mutedClass}>
            {t('workshop.history.activity.current', {
              at: formatChangeInstant(drift.current, i18n.language, props.zone),
            })}
          </p>
        )}
      </div>
      <div className="flex flex-wrap gap-x-4 gap-y-1">
        {editable && !drift.current && (
          <button
            className={linkClass}
            type="button"
            onClick={() => onGroup([correctHistory(editable, { ok: true, at: editable.at })], () => undefined)}
          >
            {t('workshop.history.actions.keepTime')}
          </button>
        )}
        {editable && (
          <button className={linkClass} type="button" onClick={() => onEdit(editable)}>
            {t('workshop.history.actions.correct')}
          </button>
        )}
        {!operation && onOpen && (
          <button className={linkClass} type="button" onClick={() => onOpen(drift.operationId)}>
            {t('workshop.problems.openEntry')}
          </button>
        )}
      </div>
    </li>
  )
}

function AnchorChoice({
  candidates,
  onGroup,
  onClose,
  ...props
}: FactProps & {
  candidates: readonly (AnchorDrift & { operation: WorkshopOperation; current: string })[]
  onGroup: Props['onGroup']
  onClose: () => void
}) {
  const { t, i18n } = useTranslation()
  const [checked, setChecked] = useState<string[]>([])
  return (
    <WorkshopDialog title={t('workshop.history.actions.reviewAnchors')} onClose={onClose}>
      <CareForm
        problem={checked.length ? undefined : t('workshop.history.activity.chooseOne')}
        onClose={onClose}
        onSubmit={event => {
          event.preventDefault()
          const selected = candidates
            .filter(item => checked.includes(item.operationId))
            .sort((a, b) => chronological(a.operation, b.operation))
          if (!selected.length) return
          const batch = selected.map(item =>
            correctHistory(item.operation, {
              ok: true,
              at: item.current,
              anchor: { activityId: item.activityId, boundary: item.boundary },
            }),
          )
          onGroup(batch, onClose)
        }}
      >
        <p className={mutedClass}>{t('workshop.history.activity.chooseDrifts')}</p>
        <div className="space-y-2">
          {candidates.map(item => (
            <label key={item.operationId} className="flex items-start gap-2 text-sm">
              <input
                type="checkbox"
                className="mt-1 accent-accent-DEFAULT"
                checked={checked.includes(item.operationId)}
                onChange={event =>
                  setChecked(previous =>
                    event.target.checked
                      ? [...previous, item.operationId]
                      : previous.filter(id => id !== item.operationId),
                  )
                }
              />
              <span className="min-w-0 [overflow-wrap:anywhere]">
                <OperationTitle operation={item.operation} /> ·{' '}
                {props.activityLabel?.(item.activityId) ?? t('workshop.history.activity.untitled')} ·{' '}
                {formatChangeInstant(item.current, i18n.language, props.zone)}
              </span>
            </label>
          ))}
        </div>
      </CareForm>
    </WorkshopDialog>
  )
}
