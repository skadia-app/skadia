import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import type { WorkshopOperation } from '@/api/workshop'
import { useGearSchema } from '@/lib/gearSchema'
import { compareChangeInstants, type ChangeTimeContext } from '../changeTimeValue'
import { formatChangeInstant } from '../dates'
import { setSizeOf } from '../editor/workRules'
import { CareForm, fieldClass, inputClass, mutedClass, secondaryClass } from '../controls'
import { CorrectionFields, resolvedCorrection, startCorrection, type CorrectionDraft } from './CorrectionFields'
import { HistoryOperationFacts, historyTargetName, OperationTarget, OperationTitle } from './HistoryFacts'
import {
  cancelHistory,
  chronological,
  correctHistory,
  historyEditability,
  mountedParts,
  relatedHistory,
  replacementFollower,
} from './historyModel'
import type { HistoryChange, HistoryEdit, WorkshopHistoryProps } from './types'
import { WorkshopDialog } from '../WorkshopDialog'

type RelatedEdit = { mode: 'correct'; draft: CorrectionDraft } | { mode: 'cancel' }

interface Props
  extends Pick<
    WorkshopHistoryProps,
    | 'rows'
    | 'zone'
    | 'costs'
    | 'activities'
    | 'orderOperations'
    | 'serviceEvents'
    | 'hasMore'
    | 'onLoadMore'
    | 'targetLabel'
    | 'positionLabel'
    | 'onTargetSelect'
    | 'onActivitySelect'
    | 'activityLabel'
    | 'measurementSeries'
    | 'onReview'
    | 'editorReadState'
    | 'editorReady'
  > {
  editor: HistoryEdit
  operations: readonly WorkshopOperation[]
  onClose: () => void
}

export function CorrectionDialog({ editor, operations, onClose, ...props }: Props) {
  const { t, i18n } = useTranslation()
  const schema = useGearSchema()
  const { operation, mode } = editor
  const [draft, setDraft] = useState(() => startCorrection(operation))
  const [selected, setSelected] = useState<Record<string, RelatedEdit | undefined>>({})
  const changed = new Set([operation.id, ...Object.keys(selected).filter(key => selected[key])])
  const context: ChangeTimeContext = {
    zone: props.zone,
    activities: props.activities,
    operations: (props.orderOperations ?? operations).filter(item => !changed.has(item.id)),
  }
  const setSizes = (partId: string) => {
    const row = props.rows.find(item => item.target.kind === 'part' && item.target.id === partId)
    return row?.typeKey ? setSizeOf(schema, { ...row, typeKey: row.typeKey }) : undefined
  }
  const resolve = (item: WorkshopOperation, draft: CorrectionDraft, now?: Date) =>
    resolvedCorrection(item, draft, context, setSizes, now)
  const correction = mode === 'correct' ? resolve(operation, draft) : undefined
  const time = correction?.problem === undefined ? correction?.time : undefined
  const selectedOperations = operations.filter(item => selected[item.id])
  const sources = [operation, ...selectedOperations]
  const related = [
    ...new Map(
      sources
        .flatMap(source => relatedHistory(source, operations, props.costs))
        .filter(item => item.operation.id !== operation.id)
        .map(item => [item.operation.id, item]),
    ).values(),
  ].sort((a, b) => chronological(a.operation, b.operation))
  const cancelled = [
    ...(mode === 'cancel' ? [operation] : []),
    ...selectedOperations.filter(item => selected[item.id]?.mode === 'cancel'),
  ]
  const remaining = mountedParts(cancelled)
  const followsReplacement = (candidate: WorkshopOperation) =>
    cancelled.some(item => replacementFollower(item, candidate))
  const editable = historyEditability(operation)
  function problem() {
    if (editable === 'recorded') return t('workshop.history.correction.readOnly')
    if (mode === 'correct' && editable !== 'editable') return t('workshop.history.correction.specialized')
    if (props.editorReady === false) return t('workshop.history.correction.loading')
    if (correction?.problem) return t(correction.problem)
    for (const item of related) {
      const current = selected[item.operation.id]
      if (current?.mode !== 'correct') continue
      const wrong = resolve(item.operation, current.draft).problem
      if (wrong) return t(wrong)
    }
  }

  const relatedIDs = new Set(related.map(item => item.operation.id))
  const between =
    time && compareChangeInstants(time.at, operation.at) !== 0
      ? operations
          .filter(
            item =>
              item.id !== operation.id && !relatedIDs.has(item.id) && betweenInstants(item.at, operation.at, time.at),
          )
          .sort(chronological)
      : []

  function submit() {
    if (problem()) return
    const now = new Date()
    const changes: HistoryChange[] = []
    const selectedOps = [
      { operation, current: mode === 'cancel' ? ({ mode } as const) : ({ mode, draft } as const) },
      ...related.flatMap(item => {
        const current = selected[item.operation.id]
        return current ? [{ operation: item.operation, current }] : []
      }),
    ].sort((a, b) => chronological(a.operation, b.operation))
    for (const { operation, current } of selectedOps) {
      if (current.mode === 'cancel') {
        const change = cancelHistory(operation, now.toISOString(), props.serviceEvents)
        if (!change) return
        changes.push(change)
      } else {
        const resolved = resolve(operation, current.draft, now)
        if (resolved.problem !== undefined) return
        changes.push(correctHistory(operation, resolved.time, resolved.data))
      }
    }
    props.onReview(changes, onClose)
  }

  return (
    <WorkshopDialog
      title={t(mode === 'cancel' ? 'workshop.history.correction.cancelTitle' : 'workshop.history.correction.editTitle')}
      maxWidth="max-w-2xl"
      onClose={onClose}
    >
      <div className="border-b border-neutral-200 pb-2 dark:border-neutral-700">
        <HistoryOperationFacts operation={operation} {...props} />
      </div>
      <CareForm
        destructive={mode === 'cancel'}
        problem={problem()}
        onClose={onClose}
        onSubmit={event => {
          event.preventDefault()
          submit()
        }}
      >
        {mode === 'correct' && editable === 'editable' && (
          <CorrectionFields
            operation={operation}
            draft={draft}
            update={setDraft}
            context={context}
            setSizes={setSizes}
            {...props}
          />
        )}
        {mode === 'cancel' && <p className={mutedClass}>{t('workshop.history.correction.cancelHelp')}</p>}
        {remaining.length > 0 && (
          <p className="text-sm">
            {remaining.length > 1
              ? t('workshop.history.correction.remainAll', { count: remaining.length })
              : t('workshop.history.correction.remains', {
                  name: historyTargetName({ kind: 'part', id: remaining[0] }, props.rows, props.targetLabel, t),
                })}
          </p>
        )}
        {(related.length > 0 || between.length > 0 || props.hasMore?.operations) && (
          <section className="space-y-2 border-t border-neutral-200 pt-2 dark:border-neutral-700">
            <h4 className="text-sm font-semibold">{t('workshop.history.correction.related')}</h4>
            <p className={mutedClass}>{t('workshop.history.correction.relatedHelp')}</p>
            <ul className="divide-y divide-neutral-200 dark:divide-neutral-700">
              {related.map(item => {
                const follower = followsReplacement(item.operation)
                const current = selected[item.operation.id]
                const editability = historyEditability(item.operation)
                const locked = editability === 'recorded'
                return (
                  <li key={item.operation.id} className="space-y-2 py-2">
                    <p className="flex flex-wrap gap-x-2 text-sm">
                      <strong>
                        <OperationTitle operation={item.operation} />
                      </strong>
                      <OperationTarget operation={item.operation} {...props} />
                    </p>
                    <p className={mutedClass}>
                      {formatChangeInstant(item.operation.at, i18n.language, props.zone)} ·{' '}
                      {t(`workshop.history.correction.relationships.${item.relationship}`)}
                    </p>
                    {follower && <p className={mutedClass}>{t('workshop.history.correction.replacementFollower')}</p>}
                    {locked ? (
                      <p className={mutedClass}>{t('workshop.history.correction.readOnly')}</p>
                    ) : (
                      <label className={fieldClass}>
                        {t('workshop.history.correction.disposition')}
                        <select
                          className={inputClass}
                          value={current?.mode ?? ''}
                          onChange={event => {
                            const choice = event.target.value
                            setSelected(previous => ({
                              ...previous,
                              [item.operation.id]:
                                choice === 'correct'
                                  ? { mode: 'correct', draft: startCorrection(item.operation) }
                                  : choice === 'cancel'
                                    ? { mode: 'cancel' }
                                    : undefined,
                            }))
                          }}
                        >
                          <option value="">{t('workshop.history.correction.keep')}</option>
                          {editability === 'editable' && (
                            <option value="correct">{t('workshop.history.actions.correct')}</option>
                          )}
                          <option value="cancel">{t('workshop.history.actions.cancelOperation')}</option>
                        </select>
                      </label>
                    )}
                    {!locked && current?.mode === 'correct' && (
                      <CorrectionFields
                        operation={item.operation}
                        draft={current.draft}
                        update={draft =>
                          setSelected(previous => ({
                            ...previous,
                            [item.operation.id]: { mode: 'correct', draft },
                          }))
                        }
                        context={context}
                        setSizes={setSizes}
                        {...props}
                      />
                    )}
                  </li>
                )
              })}
              {between.map(item => (
                <li key={item.id} className="space-y-1 py-2 text-sm">
                  <p className="flex flex-wrap gap-x-2">
                    <strong>
                      <OperationTitle operation={item} />
                    </strong>
                    <OperationTarget operation={item} {...props} />
                  </p>
                  <p className={mutedClass}>
                    {formatChangeInstant(item.at, i18n.language, props.zone)} ·{' '}
                    {t('workshop.history.correction.intervening')}
                  </p>
                </li>
              ))}
            </ul>
            {props.hasMore?.operations && props.onLoadMore && (
              <button className={secondaryClass} type="button" onClick={() => props.onLoadMore?.('operations')}>
                {t('workshop.history.actions.more')}
              </button>
            )}
          </section>
        )}
        {props.editorReadState}
      </CareForm>
    </WorkshopDialog>
  )
}

function betweenInstants(value: string, a: string, b: string) {
  const before = compareChangeInstants(value, a)
  const after = compareChangeInstants(value, b)
  return (before >= 0 && after <= 0) || (before <= 0 && after >= 0)
}
