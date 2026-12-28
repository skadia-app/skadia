import { useEffect, useState } from 'react'
import { useTranslation } from 'react-i18next'
import type { CostPosting, WorkshopOperation } from '@/api/workshop'
import { useGearSchema } from '@/lib/gearSchema'
import { formatMetricInput } from '@/lib/gearUsageMetrics'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { deepEqual } from '@/lib/deepEqual'
import type { AnchorDrift } from '../activityAnchors'
import { compareChangeInstants, type ChangeTimeContext } from '../changeTimeValue'
import { formatChangeInstant } from '../dates'
import { CostDecisionFields, type CostChoices } from '../costs/CostDecisions'
import { postingDecision } from '../costs/ledgerCommands'
import { setSizeOf } from '../editor/workRules'
import { CareForm, fieldClass, inputClass, mutedClass, secondaryClass } from '../controls'
import { CorrectionFields, resolvedCorrection, startCorrection, type CorrectionDraft } from './CorrectionFields'
import { HistoryOperationFacts, historyTargetName, OperationTarget, OperationTitle } from './HistoryFacts'
import {
  cancelHistory,
  chronological,
  correctHistory,
  costPayload,
  historyEditability,
  mountedParts,
  operationServices,
  relatedHistory,
  relatedPostings,
  removedAssemblyServices,
  removedCare,
  replacementFollower,
  servicePayload,
} from './historyModel'
import { shareAboveOpening } from './shareAboveOpening'
import type { HistoryChange, HistoryEdit, WorkshopHistoryProps } from './types'
import { withoutTasks } from '../maintenance/careDependents'
import { deletableEvent } from '../maintenance/commands'
import { useDependentCare } from '../maintenance/useDependentCare'
import { operationKindLabel } from '../partPresentation'
import { WorkshopDialog } from '../WorkshopDialog'
import { operationForEdit } from '../operationEdit'
import { targetKey } from '../rows'

type RelatedEdit = { mode: 'correct'; draft: CorrectionDraft } | { mode: 'cancel' }

interface Props
  extends Pick<
    WorkshopHistoryProps,
    | 'rows'
    | 'zone'
    | 'costs'
    | 'activities'
    | 'orderOperations'
    | 'operationBatches'
    | 'serviceEvents'
    | 'hasMore'
    | 'onLoadMore'
    | 'targetLabel'
    | 'positionLabel'
    | 'onTargetSelect'
    | 'onActivitySelect'
    | 'activityLabel'
    | 'measurementSeries'
    | 'renderPostingCorrection'
    | 'onReview'
    | 'editorReadState'
    | 'editorReady'
    | 'onNeedCancellationContext'
    | 'careRecords'
    | 'taskNames'
  > {
  editor: HistoryEdit
  operations: readonly WorkshopOperation[]
  drifts: readonly AnchorDrift[]
  onClose: () => void
}

export function CorrectionDialog({ editor, operations: shownOperations, drifts, onClose, ...props }: Props) {
  const { t, i18n } = useTranslation()
  const schema = useGearSchema()
  const units = useUnitFormatters()
  const { mode } = editor
  const [opened] = useState(() => editor.operation)
  const editableVersion = (item: WorkshopOperation) => ({
    ...operationForEdit(item),
    requestId: props.operationBatches?.[item.id] ?? item.requestId,
  })
  const operation = editableVersion(opened)
  // The selected entry is sufficient to open its form. Unfiltered reads add context for related entries and costs.
  const recorded = props.orderOperations ?? shownOperations
  const operations = recorded.map(editableVersion)
  const latest = props.orderOperations?.find(item => item.id === opened.id)
  const changedSinceOpening = latest && effectiveVersionChanged(opened, latest)
  const driftOf = (item: WorkshopOperation) => drifts.find(drift => drift.operationId === item.id)
  const drift = driftOf(operation)
  const [draft, setDraft] = useState(() => startCorrection(operation, drift, editor.useCurrentAnchor))
  const [selected, setSelected] = useState<Record<string, RelatedEdit | undefined>>({})
  const [choices, setChoices] = useState<CostChoices>({})
  const changed = new Set([operation.id, ...Object.keys(selected).filter(key => selected[key])])
  const context: ChangeTimeContext = {
    zone: props.zone,
    activities: props.activities,
    operations: operations.filter(item => !changed.has(item.id)),
  }
  const setSizes = (partId: string) => {
    const row = props.rows.find(item => item.target.kind === 'part' && item.target.id === partId)
    return row?.typeKey ? setSizeOf(schema, { ...row, typeKey: row.typeKey }) : undefined
  }
  const resolve = (item: WorkshopOperation, draft: CorrectionDraft, now?: Date) =>
    resolvedCorrection(item, draft, context, setSizes, now, driftOf(item))
  const correction = mode === 'correct' ? resolve(operation, draft) : undefined
  const time = correction?.problem === undefined ? correction?.time : undefined
  const [openedAt] = useState(() => new Date().toISOString())
  // Tasks and series depend on nothing, so their removal is known before what depends on them.
  const removed = removedCare(
    [
      ...(mode === 'cancel' ? [operation] : []),
      ...operations.filter(item => item.id !== operation.id && selected[item.id]?.mode === 'cancel'),
    ],
    props.careRecords,
  )
  const removesCare = removed.tasks.length + removed.series.length > 0
  const dependent = useDependentCare({
    removed,
    records: removesCare ? props.careRecords : undefined,
    at: openedAt,
    except: operation.id,
  })
  const removedWork = dependent.settled?.removedWork ?? []
  const selectedOperations = operations.filter(item => selected[item.id] && !dependent.operationIds.has(item.id))
  const sources = [operation, ...selectedOperations]
  const related = [
    ...new Map(
      sources
        .flatMap(source => relatedHistory(source, operations, props.costs))
        .filter(item => item.operation.id !== operation.id && !dependent.operationIds.has(item.operation.id))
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
  const knownCosts = props.costs
  const correctedAssembly = [
    ...(mode === 'correct' ? [{ item: operation, draft }] : []),
    ...selectedOperations.flatMap(item => {
      const edit = selected[item.id]
      return edit?.mode === 'correct' ? [{ item, draft: edit.draft }] : []
    }),
  ]
  const removedAssembly = correctedAssembly.flatMap(({ item, draft }) =>
    removedAssemblyServices(item, withoutTasks(draft.data, removed), props.serviceEvents),
  )
  const needsCosts =
    removedWork.length > 0 ||
    removedAssembly.length > 0 ||
    cancelled.some(
      item =>
        !!servicePayload(item)?.event ||
        item.data?.actions?.some(action => action.postingIds?.length || action.taskIds?.length) ||
        !!costPayload(item)?.posting ||
        operations.some(candidate => candidate.requestId === item.requestId && !!costPayload(candidate)?.posting),
    )
  const needsTaskNames = [operation, ...related.map(item => item.operation)].some(
    item =>
      !!servicePayload(item)?.event?.taskIds?.length || item.data?.actions?.some(action => action.taskIds?.length),
  )
  const requestContext = props.onNeedCancellationContext
  useEffect(() => {
    requestContext?.(needsCosts, removesCare, needsTaskNames)
  }, [needsCosts, removesCare, needsTaskNames, requestContext])

  const ownPosting = (item: WorkshopOperation) =>
    knownCosts?.postings?.find(posting => knownCosts.operations?.[posting.id] === item.id)
  const removedServices = new Map([
    ...cancelled.flatMap(item => [...operationServices(item, props.serviceEvents)]),
    ...removedWork.map(event => [event.id, !deletableEvent(event)] as const),
    ...removedAssembly.map(id => [id, true] as const),
  ])
  const reversedDirectly = new Set(
    cancelled.flatMap(item => {
      const posting = costPayload(item)?.posting && ownPosting(item)
      return posting ? [posting.id] : []
    }),
  )
  const linked = knownCosts
    ? [
        ...new Map(
          [
            ...cancelled.flatMap(item => relatedPostings(item, knownCosts, props.serviceEvents, operations)),
            ...(knownCosts.postings ?? []).filter(({ serviceId }) => !!serviceId && removedServices.has(serviceId)),
          ].map(posting => [posting.id, posting]),
        ).values(),
      ].filter(posting => !reversedDirectly.has(posting.id))
    : []
  const accountedFor = new Set(linked.map(posting => knownCosts?.operations?.[posting.id]))
  const cannotKeep = ({ serviceId }: CostPosting) => !!serviceId && removedServices.get(serviceId) === true
  const resolutionNeeded = linked.some(
    posting => !choices[posting.id] || (choices[posting.id] === 'keep' && cannotKeep(posting)),
  )
  const editable = historyEditability(operation)
  // A corrected reading needs its series, so cancelling that here leaves nothing to correct.
  const readingSeries = mode === 'correct' ? servicePayload(operation)?.point?.seriesId : undefined
  const lostSeries = removed.series.find(series => series.id === readingSeries)
  function problem() {
    if (editable === 'recorded') return t('workshop.history.correction.readOnly')
    if (changedSinceOpening) return t('workshop.changes.preview.errors.outdated')
    if (mode === 'correct' && editable !== 'editable') return t('workshop.history.correction.specialized')
    if (props.editorReady === false) return t('workshop.history.correction.loading')
    if (needsCosts && !knownCosts) return t('workshop.history.correction.loadingCosts')
    if (cancelled.some(item => !!costPayload(item)?.posting && !ownPosting(item)))
      return t('workshop.history.route.missing')
    if (removesCare && !dependent.settled) return t('workshop.history.correction.loading')
    if (dependent.settled?.fixed.length) return t('workshop.care.dependents.fixed')
    if (lostSeries) return t('workshop.history.correction.seriesCancelled', { name: lostSeries.name })
    if (correction?.problem) return t(correction.problem)
    for (const item of related) {
      const current = selected[item.operation.id]
      if (accountedFor.has(item.operation.id) || current?.mode !== 'correct') continue
      const wrong = resolve(item.operation, current.draft).problem
      if (wrong) return t(wrong)
    }
    // The preview resolves which openings and shares still apply across a merge.
    const merged = new Set(
      [editor.operation, ...recorded].flatMap(item => (item.editTarget ? [targetKey(item.editTarget)] : [])),
    )
    const misfit = shareAboveOpening(
      operations.filter(item => !merged.has(targetKey(item.target))),
      item => {
        if (item.id === operation.id) return mode === 'cancel' ? undefined : draft.data
        const edit = selected[item.id]
        return edit ? (edit.mode === 'cancel' ? undefined : edit.draft.data) : item.data
      },
      changed,
    )
    if (misfit)
      return misfit.share.id === operation.id
        ? t('workshop.care.problems.share')
        : t('workshop.history.correction.shareAboveOpening', {
            entry: t(operationKindLabel('share')),
            value: formatMetricInput(misfit.metric, misfit.value, units.options),
            date: formatChangeInstant(misfit.since ?? '', i18n.language, props.zone),
          })
    if (resolutionNeeded) return t('workshop.care.problems.bookings')
  }

  // Following a moved activity changes nothing but the time.
  const postingEditor =
    mode === 'correct' &&
    !editor.useCurrentAnchor &&
    !changedSinceOpening &&
    editable === 'editable' &&
    costPayload(operation)?.posting
      ? props.renderPostingCorrection?.({
          operation,
          onReview: changes => props.onReview(changes, onClose),
          onClose,
        })
      : undefined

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
        const current = accountedFor.has(item.operation.id) ? undefined : selected[item.operation.id]
        return current ? [{ operation: item.operation, current }] : []
      }),
    ].sort((a, b) => chronological(a.operation, b.operation))
    for (const { operation, current } of selectedOps) {
      if (current.mode === 'cancel') {
        const posting = costPayload(operation)?.posting && ownPosting(operation)
        const change = posting
          ? postingDecision(posting, 'reverse', now.toISOString())
          : cancelHistory(operation, now.toISOString(), props.serviceEvents)
        if (!change) return
        changes.push(change)
      } else {
        const resolved = resolve(operation, current.draft, now)
        if (resolved.problem !== undefined) return
        changes.push(correctHistory(operation, resolved.time, withoutTasks(resolved.data, removed)))
      }
    }
    changes.push(...(dependent.settled?.changes ?? []))
    for (const posting of linked) {
      const choice = choices[posting.id]
      if (!choice) return
      if (choice === 'reverse' || (posting.serviceId && removedServices.has(posting.serviceId))) {
        changes.push(postingDecision(posting, choice, now.toISOString()))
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
      {postingEditor ?? (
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
              drift={drift}
              setSizes={setSizes}
              entries={operations}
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
                  const current =
                    accountedFor.has(item.operation.id) && selected[item.operation.id]?.mode === 'correct'
                      ? undefined
                      : selected[item.operation.id]
                  const editability = historyEditability(item.operation)
                  const locked = editability === 'recorded' || accountedFor.has(item.operation.id)
                  const itemDrift = driftOf(item.operation)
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
                        <p className={mutedClass}>
                          {t(
                            accountedFor.has(item.operation.id)
                              ? 'workshop.history.correction.decideCostBelow'
                              : 'workshop.history.correction.readOnly',
                          )}
                        </p>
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
                                    ? { mode: 'correct', draft: startCorrection(item.operation, itemDrift) }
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
                          drift={itemDrift}
                          setSizes={setSizes}
                          entries={operations}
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
          {dependent.fields}
          {props.editorReadState}
          {!!linked.length && (
            <CostDecisionFields
              postings={linked}
              choices={choices}
              onChange={(id, choice) => setChoices(previous => ({ ...previous, [id]: choice }))}
              cannotKeep={cannotKeep}
              receipts={knownCosts?.receipts}
            />
          )}
        </CareForm>
      )}
    </WorkshopDialog>
  )
}

function betweenInstants(value: string, a: string, b: string) {
  const before = compareChangeInstants(value, a)
  const after = compareChangeInstants(value, b)
  return (before >= 0 && after <= 0) || (before <= 0 && after >= 0)
}

function effectiveVersionChanged(opened: WorkshopOperation, current: WorkshopOperation) {
  if (current.final) return true
  const prior = operationForEdit(opened)
  const latest = operationForEdit(current)
  return (
    targetKey(prior.target) !== targetKey(latest.target) ||
    ((opened.editData !== undefined || current.editData !== undefined) && !deepEqual(prior.data, latest.data)) ||
    !deepEqual(prior.activeShareMetrics, latest.activeShareMetrics)
  )
}
