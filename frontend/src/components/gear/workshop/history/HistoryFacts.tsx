import { ArrowLeftRight, Ban, CircleDot, Coins, Ruler, Wrench } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import type {
  WorkshopAssemblyAction,
  WorkshopIdentity,
  WorkshopOperation,
  WorkshopMove,
  WorkshopRow,
  WorkshopTarget,
} from '@/api/workshop'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { useGearSchema } from '@/lib/gearSchema'
import { formatUsageMetric } from '@/lib/gearUsageMetrics'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { useUser } from '@/providers/UserProvider'
import type { ReactNode } from 'react'
import { RemoteSelection } from '../RemoteSelection'
import { identityChanges } from '../identityChanges'
import { legacyPointLabel } from '../review/legacyPoints'
import type { RotationMutation } from '../rotation/types'
import { unitLabel } from '@/lib/technicalUnits'
import { entryNumber } from '../changeTimeValue'
import { formatChangeInstant } from '../dates'
import { formatCostAmount } from '../costs/ledgerCommands'
import { ReceiptLinks } from '../costs/ReceiptControls'
import { linkClass, mutedClass } from '../controls'
import { measurementText } from '../maintenance/conditionText'
import { costPayload, operationTargets, serviceKind, servicePayload } from './historyModel'
import { targetKey, holderOf, lookup, nameOf } from '../rows'
import { BalanceFacts } from './BalanceFacts'
import type { HistoryRow, WorkshopHistoryProps } from './types'
import { useLeaveDialog } from '../WorkshopDialog'
import {
  bikeMountPositionLabel,
  partActivityHref,
  operationKindLabel,
  statusLabel,
  targetKindLabel,
} from '../partPresentation'
import { layoutOf } from '../editor/catalog'
import { hasMoveDetails } from './historyEvents'
import { Link } from 'react-router-dom'
import { fmtNumber } from '@/lib/format'

export type FactProps = Pick<
  WorkshopHistoryProps,
  | 'rows'
  | 'zone'
  | 'onTargetSelect'
  | 'targetLabel'
  | 'positionLabel'
  | 'onActivitySelect'
  | 'activityLabel'
  | 'receipts'
  | 'measurementSeries'
> & {
  /** By edit: the master data it replaced. */
  priorIdentities?: Readonly<Record<string, WorkshopIdentity>>
}

/** "→" with the word it stands for. */
export function Arrow({ label }: { label: string }) {
  return (
    <span>
      <span aria-hidden="true">→</span>
      <span className="sr-only">{label}</span>
    </span>
  )
}

export function historyTargetName(
  target: WorkshopTarget,
  rows: readonly HistoryRow[],
  label: FactProps['targetLabel'],
  t: ReturnType<typeof useTranslation>['t'],
) {
  const preferred = label?.(target)
  if (preferred) return preferred
  const row = lookup(rows, target)
  if (row) return nameOf(row)
  if (target.kind === 'gear') return t('workshop.costs.fields.unknownGear')
  if (target.kind === 'part') return t('workshop.costs.fields.unknownPart')
  return t(targetKindLabel(target.kind))
}

export function TargetLink({
  target,
  rows,
  targetLabel,
  onTargetSelect,
}: Pick<FactProps, 'rows' | 'targetLabel' | 'onTargetSelect'> & { target: WorkshopTarget }) {
  const { t } = useTranslation()
  const leave = useLeaveDialog()
  const label = historyTargetName(target, rows, targetLabel, t)
  return onTargetSelect && target.kind !== 'account' ? (
    <button
      className={`${linkClass} text-start [overflow-wrap:anywhere]`}
      type="button"
      onClick={() => leave(() => onTargetSelect(target))}
    >
      {label}
    </button>
  ) : (
    <span className="[overflow-wrap:anywhere]">{label}</span>
  )
}

/** What an operation is recorded for; one that moved several parts says how many more it concerns. */
export function OperationTarget({
  operation: { target, data, evidenceOnly, origin },
  ...props
}: Pick<FactProps, 'rows' | 'targetLabel' | 'onTargetSelect'> & { operation: WorkshopOperation }) {
  const { t } = useTranslation()
  const others = data?.moves?.filter(move => move.partId !== target.id).length ?? 0
  return (
    <>
      {!(evidenceOnly && origin) && <TargetLink target={target} {...props} />}
      {others > 0 && <span>{t('workshop.history.event.others', { count: others })}</span>}
    </>
  )
}

export function ActivityLink({
  id,
  title,
  onActivitySelect,
  activityLabel,
}: Pick<FactProps, 'onActivitySelect' | 'activityLabel'> & {
  id: string
  /** The activity's title when the caller knows it, e.g. from an evidence row. */
  title?: string
}) {
  const { t } = useTranslation()
  const leave = useLeaveDialog()
  const name = title || activityLabel?.(id) || t('workshop.history.activity.untitled')
  return onActivitySelect ? (
    <button
      type="button"
      className={`${linkClass} text-start [overflow-wrap:anywhere]`}
      onClick={() => leave(() => onActivitySelect(id))}
    >
      {name}
    </button>
  ) : (
    <Link className={`${linkClass} [overflow-wrap:anywhere]`} to={partActivityHref(id)}>
      {name}
    </Link>
  )
}

/** Icon of an operation by what it records: a mounting, work, a reading, a cost or something else. */
export function OperationIcon({ operation, className }: { operation: WorkshopOperation; className?: string }) {
  const service = servicePayload(operation)
  let Icon = CircleDot
  if (operation.kind === 'move' || operation.kind === 'status' || operation.kind === 'rotation') Icon = ArrowLeftRight
  else if (operation.kind === 'cost') Icon = Coins
  else if (operation.kind === 'cancel') Icon = Ban
  else if (operation.kind === 'work' || !!operation.data?.actions?.length) Icon = Wrench
  else if (service) Icon = service.series || service.point ? Ruler : Wrench
  return <Icon className={className} aria-hidden="true" />
}

export function OperationTitle({ operation }: { operation: WorkshopOperation }) {
  const { t } = useTranslation()
  const service = serviceKind(operation)
  if (service) return <>{t(`workshop.care.recorded.${service}`)}</>
  if (operation.data?.moves?.length && operation.data.moves.every(move => move.positionReason === 'precision'))
    return <>{t('workshop.bike.sideSpecified', { defaultValue: 'Side specified' })}</>
  return <>{t(operationKindLabel(operation.kind))}</>
}

export function HistoryEntryNumber({ operation, grouped }: { operation: WorkshopOperation; grouped?: boolean }) {
  const { t } = useTranslation()
  if (!grouped && operation.displayOrder === undefined && operation.order <= 1) return null
  return <span>{t('workshop.history.event.order', { order: entryNumber(operation) })}</span>
}

export function HistoryOperationFacts({
  operation,
  brief,
  moved,
  moves,
  ...props
}: FactProps & {
  operation: WorkshopOperation
  /** Leaves time, order and version to the caller. */
  brief?: boolean
  /** Leaves out title, target and moves, which the caller shows as old and new part. */
  moved?: boolean
  /** Shown in place of the bare list of moves. */
  moves?: ReactNode
}) {
  const { t, i18n } = useTranslation()
  const { at, target, data, supersedes, origin, evidenceOnly } = operation
  const anchor = data?.anchor
  const recordedName = data?.identity?.name
  const label = historyTargetName(target, props.rows, props.targetLabel, t)
  const point = servicePayload(operation)?.point
  const measured = point && props.measurementSeries?.[point.seriesId]
  return (
    <div className="min-w-0 space-y-2 text-sm [overflow-wrap:anywhere]">
      {!brief && (
        <div className={`flex flex-wrap gap-x-2 gap-y-1 ${mutedClass}`}>
          <time dateTime={at}>{formatChangeInstant(at, i18n.language, props.zone, { dayAtMidnight: true })}</time>
          <HistoryEntryNumber operation={operation} />
          {supersedes && operation.kind !== 'cancel' && <span>{t('workshop.history.event.corrected')}</span>}
        </div>
      )}
      {!moved && (
        <p className="flex flex-wrap items-baseline gap-x-2">
          <strong>
            <OperationTitle operation={operation} />
          </strong>
          <OperationTarget operation={operation} {...props} />
          {recordedName && !label.startsWith(recordedName) && <span>{recordedName}</span>}
        </p>
      )}
      {(origin || evidenceOnly) && (
        <p className={`flex flex-wrap gap-x-2 ${mutedClass}`}>
          {origin && <span>{t('workshop.history.event.fromMergedRecord', { name: nameOf(origin) })}</span>}
          {evidenceOnly && <span>{t('workshop.history.event.evidenceOnly')}</span>}
        </p>
      )}
      {data?.state && <p>{t(statusLabel(data.state))}</p>}
      {data?.reason && <p className="whitespace-pre-wrap">{data.reason}</p>}
      <BalanceFacts data={data} />
      {anchor && (
        <p className={mutedClass}>
          {t(anchor.boundary === 'start' ? 'workshop.history.activity.before' : 'workshop.history.activity.after')}
          {' · '}
          <ActivityLink id={anchor.activityId} {...props} />
        </p>
      )}
      {operation.kind === 'edit' && data?.identity && (
        <IdentityFact target={target} before={props.priorIdentities?.[operation.id]} after={data.identity} />
      )}
      {operation.kind === 'rotation' && <RotationFact operation={operation} {...props} />}
      {moves}
      <MoveFacts operation={operation} exchanged={!!moved || !!moves} {...props} />
      {!!data?.actions?.length && (
        <ul className="space-y-2">
          {data.actions.map((action, index) => (
            <AssemblyFact key={`${action.partId}:${action.kind}:${index}`} action={action} {...props} />
          ))}
        </ul>
      )}
      {!moved && <OtherTargets operation={operation} {...props} />}
      <ServiceFacts operation={operation} series={measured} />
      <CostFacts operation={operation} receipts={props.receipts} />
    </div>
  )
}

function OtherTargets({ operation, ...props }: FactProps & { operation: WorkshopOperation }) {
  const { t } = useTranslation()
  const { target, data } = operation
  // The moves name their parts and places themselves.
  const named = new Set(
    (data?.moves ?? []).flatMap(({ partId, parentId, gearId }) => [
      `part:${partId}`,
      `part:${parentId}`,
      `gear:${gearId}`,
    ]),
  )
  const others = operationTargets(operation).filter(
    item => targetKey(item) !== targetKey(target) && !named.has(targetKey(item)),
  )

  if (!others.length) return null
  return (
    <ul className="flex flex-wrap gap-x-3 gap-y-1" aria-label={t('workshop.history.event.affected')}>
      {others.map(item => (
        <li key={targetKey(item)}>
          <TargetLink target={item} {...props} />
        </li>
      ))}
    </ul>
  )
}

function CostFacts({ operation, receipts }: Pick<FactProps, 'receipts'> & { operation: WorkshopOperation }) {
  const { t, i18n } = useTranslation()
  const cost = costPayload(operation)
  const posting = cost?.posting
  return (
    <>
      {posting && (
        <div className="space-y-1">
          <p>
            {posting.amount !== undefined
              ? formatCostAmount(posting.amount, posting.currency, i18n.language)
              : t([`workshop.costs.states.${posting.state}`, 'gearPages.common.unknown'])}
          </p>
          {posting.storage && <p>{t('workshop.history.event.stockCost')}</p>}
          <ReceiptLinks
            receipts={receipts}
            ids={
              posting.receiptIds?.length
                ? posting.receiptIds
                : posting.chargeReceiptId
                  ? [posting.chargeReceiptId]
                  : undefined
            }
          />
        </div>
      )}
      {cost?.decision && (
        <p className={mutedClass}>
          {t(cost.decision.action === 'keep' ? 'workshop.costs.decisions.keep' : 'workshop.costs.decisions.reverse')}
        </p>
      )}
      {cost?.duplicate && <p className={mutedClass}>{t('workshop.history.event.mergedCosts')}</p>}
      {cost?.receipt && <ReceiptLinks ids={[cost.receipt.id]} receipts={receipts} />}
    </>
  )
}

function MoveFacts({
  operation: { data, target },
  exchanged,
  ...props
}: FactProps & { operation: WorkshopOperation; exchanged: boolean }) {
  const { t, i18n } = useTranslation()
  const schema = useGearSchema()
  const language = supportedLanguageFrom(i18n.language)
  const moves = exchanged ? data?.moves?.filter(hasMoveDetails) : data?.moves
  if (!moves?.length) return null
  return (
    <ul className="space-y-1">
      {moves.map(move => {
        if (exchanged && move.remoteFunctions) {
          return (
            <li key={move.partId} className="flex flex-wrap gap-x-2">
              <TargetLink target={{ kind: 'part', id: move.partId }} {...props} />
              <RemoteSelection values={move.remoteFunctions} />
            </li>
          )
        }
        const holder = holderOf(move)
        const row = lookup(props.rows, holder)
        const position = move.bikePosition
          ? bikeMountPositionLabel(move, row && layoutOf(schema, row), language, schema)
          : move.slot && (props.positionLabel?.(move.slot) ?? move.slot)
        return (
          <li key={move.partId} className="flex flex-wrap items-baseline gap-x-2">
            {(exchanged || move.partId !== target.id || moves.length > 1) && (
              <TargetLink target={{ kind: 'part', id: move.partId }} {...props} />
            )}
            {holder ? (
              <>
                <MoveLabel move={move} exchanged={exchanged} />
                <TargetLink target={holder} {...props} />
                {position && <span>{position}</span>}
                {move.remoteFunctions && <RemoteSelection values={move.remoteFunctions} />}
              </>
            ) : (
              <span>{t('workshop.history.event.detached')}</span>
            )}
          </li>
        )
      })}
    </ul>
  )
}

function MoveLabel({ move, exchanged }: { move: WorkshopMove; exchanged: boolean }) {
  const { t } = useTranslation()
  if (move.positionReason === 'pair') return <span>{t('workshop.bike.pairContinued')}</span>
  if (move.positionReason === 'precision') return exchanged ? <span>{t('workshop.bike.sideSpecified')}</span> : null
  return <span>{t('workshop.history.event.mountedAt')}</span>
}

/** What a maintenance entry says: the task, the work with its notes, the measurement series or the reading. */
export function ServiceFacts({
  operation,
  series,
}: {
  operation: WorkshopOperation
  /** The series of a reading, where its name is known. */
  series?: { name: string; unit?: string }
}) {
  const { t, i18n } = useTranslation()
  const service = servicePayload(operation)
  const numbers = (value: number) => fmtNumber(value, { maximumSignificantDigits: 12 }, i18n.language)
  return (
    <>
      {service?.task && <p>{service.task.name}</p>}
      {service?.event && (
        <div className="space-y-1">
          {service.event.description && <p>{service.event.description}</p>}
          {service.event.notes && <p className="whitespace-pre-wrap">{service.event.notes}</p>}
        </div>
      )}
      {service?.series && (
        <p>
          {t('workshop.history.event.readingSeries', {
            name: service.series.name,
            unit: unitLabel(service.series.unit, t),
          })}
        </p>
      )}
      {service?.point && (
        <p>
          {!series
            ? t('workshop.history.event.readingValue', { value: numbers(service.point.value) })
            : `${series.name} · ${series.unit === undefined ? numbers(service.point.value) : measurementText(service.point.value, series.unit, numbers, t)}`}
        </p>
      )}
    </>
  )
}

/** What an edit changed in the master data; nothing without the state before it. */
function IdentityFact({
  target,
  before,
  after,
}: {
  target: WorkshopTarget
  before?: WorkshopIdentity
  after: WorkshopIdentity
}) {
  const { t, i18n } = useTranslation()
  const schema = useGearSchema()
  const { units } = useUser()
  if (!before) return null
  const row = { target, name: after.name, typeKey: after.typeKey, identity: after } as WorkshopRow
  const fields = identityChanges(schema, row, before, after, t, supportedLanguageFrom(i18n.language), units)
  if (!fields.length) return <p className={mutedClass}>{t('workshop.history.event.unchangedValues')}</p>
  return (
    <dl className="space-y-0.5">
      {fields.map(field => (
        <div key={field.key} className="flex flex-wrap items-baseline gap-x-2">
          <dt className={mutedClass}>{field.label}</dt>
          <dd className="flex flex-wrap items-baseline gap-x-2 whitespace-pre-wrap">
            <span>{field.before ?? '—'}</span>
            <Arrow label={t('workshop.history.event.movedTo')} />
            <span>{field.after ?? '—'}</span>
          </dd>
        </div>
      ))}
    </dl>
  )
}

/** What an entry did to a rotation group and what holds since. */
function RotationFact({ operation, ...props }: FactProps & { operation: WorkshopOperation }) {
  const { t } = useTranslation()
  const units = useUnitFormatters()
  const mutation = operation.data?.rotation as RotationMutation | undefined
  if (!mutation) return null
  if (mutation.kind === 'dismiss')
    return <p>{t('workshop.review.rotation.dismissed', { point: legacyPointLabel(mutation.point.code, t) })}</p>
  const label = t(`workshop.history.event.rotation.${mutation.kind}`)
  if (mutation.kind === 'dissolve') return <p>{label}</p>
  const { name, position, interval, memberIds } = mutation.group
  const title = name || (position && (props.positionLabel?.(position) ?? position))
  return (
    <div className="space-y-0.5">
      <p>{[label, title].filter(Boolean).join(' · ')}</p>
      <p className={mutedClass}>
        {interval
          ? t('workshop.rotation.every', { limit: formatUsageMetric(interval.metric, interval.limit, units) })
          : t('workshop.rotation.noLimit')}
      </p>
      {!!memberIds?.length && (
        <p className="flex flex-wrap items-baseline gap-x-2">
          <span className={mutedClass}>{t('workshop.rotation.members')}</span>
          {memberIds.map(id => (
            <TargetLink key={id} target={{ kind: 'part', id }} {...props} />
          ))}
        </p>
      )}
    </div>
  )
}

function AssemblyFact({ action, ...props }: FactProps & { action: WorkshopAssemblyAction }) {
  const { t, i18n } = useTranslation()
  const format = (value: number) => fmtNumber(value, { maximumSignificantDigits: 12 }, i18n.language)
  return (
    <li className="space-y-1 border-s-2 border-neutral-200 ps-2 dark:border-neutral-700">
      <p className="flex flex-wrap items-baseline gap-x-2">
        <strong>{t(`workshop.history.actions.${action.kind}`)}</strong>
        <TargetLink target={{ kind: 'part', id: action.partId }} {...props} />
        {action.replacementPartId && (
          <>
            → <TargetLink target={{ kind: 'part', id: action.replacementPartId }} {...props} />
          </>
        )}
      </p>
      {(action.volume !== undefined || action.count !== undefined) && (
        <p>
          {action.volume !== undefined &&
            t('workshop.history.event.volume', { value: format(action.volume), unit: action.unit ?? 'ml' })}
          {action.count !== undefined && t('workshop.history.event.pieces', { count: action.count })}
        </p>
      )}
      {(action.side || action.position) && (
        <p className={mutedClass}>
          {[action.side, action.position]
            .filter(Boolean)
            .map(value => value && (props.positionLabel?.(value) ?? value))
            .join(' · ')}
        </p>
      )}
      {action.confirmedUnknownSize && <p className={mutedClass}>{t('workshop.history.event.unknownSize')}</p>}
      {action.note && <p className="whitespace-pre-wrap">{action.note}</p>}
    </li>
  )
}
