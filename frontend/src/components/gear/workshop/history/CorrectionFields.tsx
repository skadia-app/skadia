import { DictationTextarea } from '@/components/dictation/DictationTextarea'
import { useId } from 'react'
import { useTranslation } from 'react-i18next'
import type { WorkshopAssemblyAction, WorkshopEffects, WorkshopOperation } from '@/api/workshop'
import {
  counterMetrics,
  type CounterMetric,
  isWholeMetric,
  metricInput,
  usageMetricLabels,
} from '@/lib/gearUsageMetrics'
import { useUser } from '@/providers/UserProvider'
import { NumberField } from '../NumberField'
import { ChangeTime, type ChangeTimeValue } from '../ChangeTime'
import {
  compareChangeInstants,
  resolveChangeTime,
  type ChangeTimeContext,
  type ResolvedChangeTime,
} from '../changeTimeValue'
import { fieldClass, inputClass, mutedClass } from '../controls'
import { historyTargetName, type FactProps } from './HistoryFacts'
import { Choice } from '../editor/fields'
import { workProblem } from '../editor/workRules'
import { UnitField } from '../equipment/EquipmentOpeningFields'
import { validBalance } from '../openingShare'
import { activitiesWithDrift, type AnchorDrift } from '../activityAnchors'
import { isActiveShareMetric } from '../operationEdit'
import { servicePayload } from './historyModel'
import { targetKey } from '../rows'
import { MoveCorrections, type MoveProblems } from './MoveCorrections'
import { statusLabel } from '../partPresentation'
import { CompletedTaskFields } from '../maintenance/CompletedTaskFields'
import type { WorkshopHistoryProps } from './types'

export interface CorrectionDraft {
  time: ChangeTimeValue
  data: WorkshopEffects
  quantities: Record<number, string>
  /** What is typed for the recorded usage; a metric nobody touched is missing. */
  balances: Partial<Record<CounterMetric, string>>
  pointValue?: string
  /** What keeps corrected parts from their places. */
  moveProblems?: MoveProblems
  keepAnchor: boolean
}

export function startCorrection(
  operation: WorkshopOperation,
  drift?: AnchorDrift,
  useCurrent?: boolean,
): CorrectionDraft {
  const data = operation.data ?? {}
  return {
    time:
      useCurrent && drift?.current
        ? {
            mode: drift.boundary === 'start' ? 'before' : 'after',
            activityId: drift.activityId,
          }
        : { mode: 'original' },
    data,
    quantities: Object.fromEntries(
      (data.actions ?? []).flatMap((action, index) => {
        const amount =
          action.kind === 'partialReplacement'
            ? action.count
            : action.kind === 'initialFill' || action.kind === 'refill'
              ? action.volume
              : undefined
        return amount === undefined ? [] : [[index, String(amount)]]
      }),
    ),
    pointValue:
      servicePayload(operation)?.point?.value === undefined
        ? undefined
        : String(servicePayload(operation)?.point?.value),
    balances: {},
    keepAnchor: !drift && !!data.anchor,
  }
}

function correctionTimeContext(
  operation: WorkshopOperation,
  { keepAnchor }: CorrectionDraft,
  base: ChangeTimeContext,
  drift?: AnchorDrift,
  /** Names the moved activity when it is not among the ones to choose from. */
  title = '',
): ChangeTimeContext {
  return {
    zone: base.zone,
    activities: activitiesWithDrift(base.activities, drift, title),
    operations: base.operations?.filter(item => item.id !== operation.id),
    original: { at: operation.at, anchor: keepAnchor ? operation.data?.anchor : undefined, drifted: !!drift },
  }
}

/** The size of a set by its part id, when it is recorded. */
export type SetSizes = (partId: string) => number | undefined

function withAmount(action: WorkshopAssemblyAction, amount: string | undefined): WorkshopAssemblyAction {
  if (amount === undefined) return action
  const value = amount.trim() ? Number(amount) : Number.NaN
  return action.kind === 'partialReplacement' ? { ...action, count: value } : { ...action, volume: value }
}

/** Why a corrected amount cannot stand. An amount left as recorded is not questioned, nor is a set of unknown size. */
function amountProblem(action: WorkshopAssemblyAction, amount: string | undefined, setSize: number | undefined) {
  const next = withAmount(action, amount)
  if (next.count === action.count && next.volume === action.volume) return undefined
  const problem = workProblem({ ...next, confirmedUnknownSize: true }, { setSize })
  return problem && `workshop.editor.errors.${problem === 'replaceSet' ? 'count' : problem}`
}

type Correction =
  { time: Extract<ResolvedChangeTime, { ok: true }>; data: WorkshopEffects; problem?: undefined } | { problem: string }

function completedTasks(
  ids: readonly string[],
  names: WorkshopHistoryProps['taskNames'],
  t: ReturnType<typeof useTranslation>['t'],
) {
  return ids.map((id, index) => ({
    id,
    name: names?.[id] ?? t('workshop.history.correction.completedTask', { number: index + 1 }),
  }))
}

/** The corrected time and effects, or the text key of what still keeps the correction from standing. */
export function resolvedCorrection(
  operation: WorkshopOperation,
  draft: CorrectionDraft,
  base: ChangeTimeContext,
  setSizes: SetSizes,
  now?: Date,
  drift?: AnchorDrift,
): Correction {
  const resolved = resolveChangeTime(draft.time, correctionTimeContext(operation, draft, base, drift), now)
  if (!resolved.ok) return { problem: 'workshop.editor.errors.time' }
  if (operation.data?.moves?.length && !draft.data.moves?.length)
    return { problem: 'workshop.history.correction.noPart' }
  const misplaced = draft.data.moves?.map(move => draft.moveProblems?.[move.partId]).find(Boolean)
  if (misplaced) return { problem: misplaced }
  for (const [index, action] of (draft.data.actions ?? []).entries()) {
    const problem = amountProblem(action, draft.quantities[index], setSizes(action.partId))
    if (problem) return { problem }
  }
  if (Object.entries(draft.data.balances ?? {}).some(([metric, value]) => !validBalance(metric, value)))
    return { problem: 'workshop.equipment.errors.openingValues' }
  if (draft.pointValue !== undefined && (!draft.pointValue.trim() || !Number.isFinite(Number(draft.pointValue))))
    return { problem: 'workshop.care.problems.reading' }
  const actions = draft.data.actions?.map((action, index) => withAmount(action, draft.quantities[index]))
  const data: WorkshopEffects = { ...draft.data, actions }
  const service = servicePayload({ ...operation, data })
  if (
    service?.event &&
    !service.event.taskIds?.length &&
    !service.event.description?.trim() &&
    !service.event.notes?.trim() &&
    service.event.distanceM === undefined
  )
    return { problem: 'workshop.care.problems.work' }
  if (service?.point && draft.pointValue !== undefined) {
    data.service = { ...service, point: { ...service.point, value: Number(draft.pointValue) } }
  }
  return { time: resolved, data }
}

export function CorrectionFields({
  operation,
  draft,
  update,
  context,
  drift,
  setSizes,
  entries,
  ...props
}: FactProps &
  Pick<WorkshopHistoryProps, 'taskNames'> & {
    operation: WorkshopOperation
    draft: CorrectionDraft
    update: (value: CorrectionDraft) => void
    context: ChangeTimeContext
    drift?: AnchorDrift
    setSizes: SetSizes
    entries: readonly WorkshopOperation[]
  }) {
  const { t } = useTranslation()
  const noteId = useId()
  const moved = drift && (props.activityLabel?.(drift.activityId) || t('workshop.history.activity.untitled'))
  const timeContext = correctionTimeContext(operation, draft, context, drift, moved)
  const resolved = resolveChangeTime(draft.time, timeContext)
  const service = servicePayload({ ...operation, data: draft.data })
  const completed = servicePayload(operation)?.event?.taskIds ?? []
  const statusOptions =
    operation.target.kind === 'gear' ? ['active', 'stored', 'retired'] : ['new', 'stored', 'retired', 'consumed']
  const updateData = (value: WorkshopEffects) => update({ ...draft, data: value })
  const choosesActivity = draft.time.mode === 'before' || draft.time.mode === 'after'
  const exact = resolved.ok && compareChangeInstants(operation.at, resolved.at) === 0

  return (
    <div className="space-y-3">
      <ChangeTime value={draft.time} onChange={time => update({ ...draft, time })} allowDateOnly {...timeContext} />
      {exact && !draft.time.beforeId && <p className={mutedClass}>{t('workshop.history.correction.orderPreserved')}</p>}
      {operation.data?.anchor && exact && !drift && !choosesActivity && (
        <label className="flex items-start gap-2 text-sm">
          <input
            type="checkbox"
            className="mt-1 accent-accent-DEFAULT"
            checked={draft.keepAnchor}
            onChange={event => update({ ...draft, keepAnchor: event.target.checked })}
          />
          {t('workshop.history.correction.keepAnchor')}
        </label>
      )}
      {operation.kind === 'status' && (
        <label className={fieldClass}>
          {t('workshop.history.correction.state')}
          <select
            className={inputClass}
            value={draft.data.state}
            onChange={event => updateData({ ...draft.data, state: event.target.value })}
          >
            {statusOptions.map(state => (
              <option key={state} value={state}>
                {t(statusLabel(state))}
              </option>
            ))}
          </select>
        </label>
      )}
      {(operation.kind === 'move' || operation.kind === 'status') && (
        <label className={fieldClass}>
          {t('workshop.history.correction.reason')}
          <input
            className={inputClass}
            value={draft.data.reason ?? ''}
            onChange={event => updateData({ ...draft.data, reason: event.target.value })}
          />
        </label>
      )}
      <BalanceCorrections operation={operation} entries={entries} draft={draft} update={update} />
      {!!operation.data?.moves?.length && (
        <MoveCorrections
          operation={operation}
          moves={draft.data.moves ?? []}
          at={resolved.ok ? resolved.at : ''}
          {...props}
          problems={draft.moveProblems}
          onChange={moves => update({ ...draft, data: { ...draft.data, moves } })}
          onProblems={moveProblems => update({ ...draft, moveProblems })}
        />
      )}
      {draft.data.actions?.map((action, index) => (
        <ActionCorrection
          key={`${action.partId}:${action.kind}:${index}`}
          action={action}
          completed={operation.data?.actions?.[index]?.taskIds ?? []}
          {...props}
          amount={draft.quantities[index]}
          setSize={setSizes(action.partId)}
          onAmount={value => update({ ...draft, quantities: { ...draft.quantities, [index]: value } })}
          onChange={value =>
            updateData({
              ...draft.data,
              actions: draft.data.actions?.map((item, offset) => (offset === index ? value : item)),
            })
          }
        />
      ))}
      {draft.pointValue !== undefined && (
        <label className={fieldClass}>
          {t('workshop.history.correction.measurement')}
          <NumberField
            className={inputClass}
            signed
            required
            value={draft.pointValue}
            onChange={pointValue => update({ ...draft, pointValue })}
          />
        </label>
      )}
      {service?.event && (
        <>
          <CompletedTaskFields
            tasks={completedTasks(completed, props.taskNames, t)}
            selected={service.event.taskIds ?? []}
            onChange={taskIds =>
              updateData({ ...draft.data, service: { ...service, event: { ...service.event, taskIds } } })
            }
          />
          <label className={fieldClass}>
            {t('workshop.history.correction.description')}
            <input
              className={inputClass}
              value={service.event.description ?? ''}
              onChange={event =>
                updateData({
                  ...draft.data,
                  service: { ...service, event: { ...service.event, description: event.target.value } },
                })
              }
            />
          </label>
          <div className={fieldClass}>
            <label htmlFor={noteId}>{t('workshop.history.correction.note')}</label>
            <DictationTextarea
              id={noteId}
              className={inputClass}
              rows={2}
              value={service.event.notes ?? ''}
              onChange={event =>
                updateData({
                  ...draft.data,
                  service: { ...service, event: { ...service.event, notes: event.target.value } },
                })
              }
            />
          </div>
        </>
      )}
    </div>
  )
}

/** The usage an opening balance, or the share of one, states. */
function BalanceCorrections({
  operation,
  entries,
  draft,
  update,
}: {
  operation: WorkshopOperation
  entries: readonly WorkshopOperation[]
  draft: CorrectionDraft
  update: (value: CorrectionDraft) => void
}) {
  const { t } = useTranslation()
  const { units } = useUser()
  const recorded = operation.data?.balances
  const active = (entry: WorkshopOperation, metric: CounterMetric) =>
    entry.kind !== 'share' || isActiveShareMetric(entry, metric)
  const metrics = counterMetrics.filter(metric => recorded?.[metric] !== undefined && active(operation, metric))
  if (!recorded || !metrics.length) return null
  const counterparts = entries.filter(
    entry =>
      (entry.kind === 'opening' || entry.kind === 'share') &&
      targetKey(entry.target) === targetKey(operation.target) &&
      compareChangeInstants(entry.at, operation.at) === 0,
  )
  return (
    <>
      <div className="grid gap-x-6 gap-y-3 sm:grid-cols-2">
        {metrics.map(metric => {
          const original = recorded[metric]
          const input = metricInput(metric, units)
          // Values that the field shows alike: the opening balance takes the largest share, so that all of them fit.
          const alike = counterparts
            .filter(entry => active(entry, metric))
            .map(entry => entry.data?.balances?.[metric])
            .filter(value => value !== undefined)
            .sort((a, b) => (operation.kind === 'opening' ? b - a : a - b))
          return (
            <UnitField
              key={metric}
              label={t(usageMetricLabels[metric])}
              unit={input.unit}
              whole={isWholeMetric(metric)}
              value={draft.balances[metric] ?? input.text(original ?? 0)}
              onChange={text =>
                update({
                  ...draft,
                  balances: { ...draft.balances, [metric]: text },
                  data: {
                    ...draft.data,
                    balances: {
                      ...draft.data.balances,
                      [metric]: text.trim() ? input.value(text, original, ...alike) : Number.NaN,
                    },
                  },
                })
              }
            />
          )
        })}
      </div>
      {operation.kind === 'opening' && (
        <Choice
          checked={!!draft.data.estimated}
          onChange={estimated => update({ ...draft, data: { ...draft.data, estimated } })}
        >
          {t('workshop.editor.estimated')}
        </Choice>
      )}
    </>
  )
}

function ActionCorrection({
  action,
  completed,
  amount,
  setSize,
  onAmount,
  onChange,
  rows,
  targetLabel,
  taskNames,
}: FactProps &
  Pick<WorkshopHistoryProps, 'taskNames'> & {
    action: WorkshopAssemblyAction
    completed: readonly string[]
    amount?: string
    setSize?: number
    onAmount: (quantity: string) => void
    onChange: (action: WorkshopAssemblyAction) => void
  }) {
  const { t } = useTranslation()
  const problemId = useId()
  const noteId = useId()
  const problem = amountProblem(action, amount, setSize)
  return (
    <fieldset className="grid gap-2 rounded-lg border border-neutral-200 p-2 dark:border-neutral-700">
      <legend className="px-1 text-sm font-medium">
        {t(`workshop.history.actions.${action.kind}`)} ·{' '}
        {historyTargetName({ kind: 'part', id: action.partId }, rows, targetLabel, t)}
      </legend>
      {amount !== undefined && (
        <label className={fieldClass}>
          {action.kind === 'partialReplacement'
            ? t('workshop.history.correction.count')
            : t('workshop.history.correction.volume', { unit: action.unit ?? 'ml' })}
          <NumberField
            className={inputClass}
            whole={action.kind === 'partialReplacement'}
            min={action.kind === 'partialReplacement' ? 1 : 0}
            required
            aria-invalid={!!problem}
            aria-describedby={problem && problemId}
            value={amount}
            onChange={onAmount}
          />
        </label>
      )}
      {action.kind === 'partialReplacement' && setSize !== undefined && (
        <p className={mutedClass}>{t('workshop.editor.setSize', { size: setSize })}</p>
      )}
      {problem && (
        <p id={problemId} role="alert" className="text-sm text-rose-700 dark:text-rose-300">
          {t(problem)}
        </p>
      )}
      <CompletedTaskFields
        tasks={completedTasks(completed, taskNames, t)}
        selected={action.taskIds ?? []}
        onChange={taskIds => onChange({ ...action, taskIds })}
      />
      <div className={fieldClass}>
        <label htmlFor={noteId}>{t('workshop.history.correction.note')}</label>
        <DictationTextarea
          id={noteId}
          className={inputClass}
          rows={2}
          value={action.note ?? ''}
          onChange={event => onChange({ ...action, note: event.target.value })}
        />
      </div>
    </fieldset>
  )
}
