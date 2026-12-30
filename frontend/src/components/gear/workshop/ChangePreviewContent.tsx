import { useState } from 'react'
import type { TFunction } from 'i18next'
import { useTranslation } from 'react-i18next'
import type {
  WorkshopImpact,
  WorkshopIssue,
  WorkshopMove,
  WorkshopOperation,
  WorkshopPreview,
  WorkshopRow,
  WorkshopTarget,
} from '@/api/workshop'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import type { SupportedLanguage } from '@/i18n/languages'
import { type EffectiveGearSchema, useGearSchema } from '@/lib/gearSchema'
import { gearSchemaLabel } from '@/lib/gearSchemaHelpers'
import { counterMetrics, usageMetricLabels } from '@/lib/gearUsageMetrics'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { MergeComparison, type MergeNames } from '../merge/MergeComparison'
import { compareChangeInstants } from './changeTimeValue'
import { formatChangeInstant } from './dates'
import { formatWorkshopTotal } from './format'
import { BalanceFacts } from './history/BalanceFacts'
import { ServiceFacts } from './history/HistoryFacts'
import { serviceKind, servicePayload } from './history/historyModel'
import { previewIssues } from './previewIssues'
import { previewLabel } from './previewNames'
import { collidingMounting } from './IssueChoice'
import { holderOf, targetKey } from './rows'
import {
  bikeMountPositionLabel,
  partActivityHref,
  operationKindLabel,
  statusLabel,
  targetKindLabel,
} from './partPresentation'
import { operationForEdit } from './operationEdit'
import { fmtNumber } from '@/lib/format'
import { bikeIssueCode } from './issueMessages'
import { previewBikeIssue } from './previewBikeIssue'
import { layoutOf } from './editor/catalog'

interface PreviewContentProps {
  preview: WorkshopPreview
  zone: string
  /** Names of both records when the change merges them. */
  mergeNames?: MergeNames
  targetLabel?: (target: WorkshopTarget) => string | undefined
  rows?: readonly WorkshopRow[]
}

export function ChangePreviewContent({ preview, zone, mergeNames, targetLabel, rows }: PreviewContentProps) {
  const { t, i18n } = useTranslation()
  const schema = useGearSchema()
  const language = supportedLanguageFrom(i18n.language)
  const rowByTarget = new Map(rows?.map(row => [targetKey(row.target), row]))
  const { shown: issues, reviewed } = previewIssues(preview)
  const volume = (value: number) => fmtNumber(value, { maximumSignificantDigits: 12 }, i18n.language)
  // The comparison states what happens to both merged records; only effects on others stay in the lists.
  const merge = mergeNames && preview.merge
  const merged = merge ? [merge.source.target.id, merge.primary.target.id] : []
  const impacts = (preview.impact ?? []).filter(impact => !merged.includes(impact.target.id))
  const operations = [...(preview.operations ?? [])].sort(
    (a, b) => compareChangeInstants(a.at, b.at) || a.order - b.order,
  )
  // Equipment and parts created in this preview are not known to the page yet; their create carries the name.
  const created = new Set(
    operations
      .filter(op => op.kind === 'create' && op.data?.identity?.name && op.target.id)
      .map(op => targetKey(op.target)),
  )
  const isNew = (id: string) => created.has(targetKey({ kind: 'part', id }))
  // A new part is named once: with its mounting where it is mounted right away, else with its own entry.
  const mountedNew = new Set(operations.flatMap(op => op.data?.moves?.map(move => move.partId) ?? []).filter(isNew))
  // The effects on costs show a new booking with everything it says.
  const booked = new Set(preview.costImpact?.map(change => change.postingId))
  const shownOperations = operations.filter(op => {
    if (op.kind === 'create') return !mountedNew.has(op.target?.id)
    return !booked.has(op.id) || !!op.data?.anchor
  })
  const named = (op: WorkshopOperation) =>
    !op.data?.moves?.some(move => move.partId === op.target.id) &&
    !(op.kind !== 'create' && created.size === 1 && created.has(targetKey(op.target)))
  // A receipt the change registers is named by its document rather than by the account it belongs to.
  const receiptName = (op: WorkshopOperation) => {
    const id = receiptOf(op)
    return id && (preview.receiptTitles?.[id] ?? t('workshop.costs.receipts.unnamed'))
  }
  const label = previewLabel(preview, targetLabel)
  const resolveTarget = (target: WorkshopTarget) => label(target) ?? t(targetKindLabel(target.kind))

  return (
    <>
      {issues.length ? (
        <ul className="space-y-2" aria-label={t('workshop.changes.preview.issues')}>
          {issues.map(issue => (
            <Issue
              key={issue.key}
              issue={issue}
              target={resolveTarget(issue.target)}
              targetLabel={label}
              zone={zone}
              titles={preview.activityTitles}
            />
          ))}
        </ul>
      ) : null}
      {reviewed && (
        <p className="text-sm text-neutral-600 dark:text-neutral-400">
          {t('workshop.changes.preview.existingIssues', { review: t('workshop.review.title') })}
        </p>
      )}
      {merge && <MergeComparison summary={merge} names={mergeNames} zone={zone} />}
      {!merge && !!shownOperations.length && (
        <section>
          <h3 className="mb-1 text-sm font-medium">{t('workshop.changes.preview.operations')}</h3>
          <ol className="divide-y divide-neutral-200 border-y border-neutral-200 dark:divide-neutral-800 dark:border-neutral-800">
            {shownOperations.map(op => {
              const anchor = op.data?.anchor
              // A cancellation says what it takes back; it has no content of its own.
              const recorded = op.kind === 'cancel' && op.supersedes ? preview.superseded?.[op.supersedes] : undefined
              const content = recorded ? operationForEdit(recorded) : op
              const kind = t(operationKindLabel(operationKind(content)))
              const point = servicePayload(content)?.point
              return (
                <li key={op.id} className="grid gap-1 py-2 text-sm">
                  <p className="font-medium">
                    {recorded
                      ? t(`workshop.changes.preview.${serviceKind(recorded) ? 'deletes' : 'cancels'}`, { entry: kind })
                      : kind}
                    {named(op) && ` · ${op.data?.identity?.name ?? receiptName(op) ?? resolveTarget(op.target)}`}
                  </p>
                  <p className="flex flex-wrap gap-x-2 gap-y-1 text-neutral-600 dark:text-neutral-400">
                    <time dateTime={content.at}>
                      {formatChangeInstant(content.at, i18n.language, zone, { dayAtMidnight: true })}
                    </time>
                    {op.beforeId && <span>{t('workshop.changes.preview.earlierOrder')}</span>}
                    {op.supersedes && op.kind !== 'cancel' && <span>{t('workshop.changes.preview.correction')}</span>}
                    {anchor && (
                      <span>
                        {t(
                          anchor.boundary === 'start'
                            ? 'workshop.changes.time.modes.before'
                            : 'workshop.changes.time.modes.after',
                        )}
                        {' · '}
                        <ActivityLink
                          activityId={anchor.activityId}
                          title={preview.activityTitles?.[anchor.activityId]}
                        />
                      </span>
                    )}
                  </p>
                  <ServiceFacts operation={content} series={point && preview.names?.[point.seriesId]} />
                  {content.data?.reason && <p className="whitespace-pre-wrap">{content.data.reason}</p>}
                  {content.data?.state && <p>{t(statusLabel(content.data.state))}</p>}
                  <BalanceFacts data={content.data} />
                  {op.data?.zone && (
                    <p>
                      {t('workshop.changes.time.zone', {
                        zone: op.kind === 'zone' ? `${zone} → ${op.data.zone}` : op.data.zone,
                      })}
                    </p>
                  )}
                  {op.kind === 'zone' && (
                    <p className="text-neutral-600 dark:text-neutral-400">{t('workshop.equipment.zone.effect')}</p>
                  )}
                  {!!content.data?.actions?.length && (
                    <ul className="space-y-1">
                      {content.data.actions.map(action => (
                        <li key={`${action.kind}:${action.partId}`}>
                          {t(`workshop.history.actions.${action.kind}`)}
                          {' · '}
                          {resolveTarget({ kind: 'part', id: action.partId })}
                          {action.replacementPartId &&
                            ` → ${resolveTarget({ kind: 'part', id: action.replacementPartId })}`}
                          {action.volume !== undefined && (
                            <>
                              {' · '}
                              {t('workshop.history.event.volume', {
                                value: volume(action.volume),
                                unit: action.unit ?? 'ml',
                              })}
                            </>
                          )}
                          {action.count !== undefined &&
                            ` · ${t('workshop.history.event.pieces', { count: action.count })}`}
                          {action.note && <p className="whitespace-pre-wrap">{action.note}</p>}
                        </li>
                      ))}
                    </ul>
                  )}
                  {!!content.data?.moves?.length && (
                    <ul className="space-y-1">
                      {content.data.moves.map(move => {
                        const name = resolveTarget({ kind: 'part', id: move.partId })
                        const part = isNew(move.partId) ? t('workshop.changes.preview.newPart', { name }) : name
                        return (
                          <li key={move.partId}>
                            {moveSummary(move, part, { resolveTarget, rowByTarget, schema, language, t })}
                          </li>
                        )
                      })}
                    </ul>
                  )}
                </li>
              )
            })}
          </ol>
        </section>
      )}
      {!!impacts.length && (
        <section className="space-y-3">
          <h3 className="text-sm font-medium">{t('workshop.changes.preview.impact')}</h3>
          {impacts.map(impact => (
            <Impact
              key={targetKey(impact.target)}
              impact={impact}
              target={resolveTarget(impact.target)}
              titles={preview.activityTitles}
            />
          ))}
        </section>
      )}
    </>
  )
}

function moveSummary(
  move: WorkshopMove,
  part: string,
  {
    resolveTarget,
    rowByTarget,
    schema,
    language,
    t,
  }: {
    resolveTarget: (target: WorkshopTarget) => string
    rowByTarget: ReadonlyMap<string, WorkshopRow>
    schema: EffectiveGearSchema
    language: SupportedLanguage
    t: TFunction
  },
) {
  const holder = holderOf(move)
  if (!holder)
    return move.positionReason === 'storage'
      ? t('workshop.bike.choices.store', { name: part })
      : t('workshop.changes.preview.removeFrom', { part })
  const name = resolveTarget(holder)
  const carrier = rowByTarget.get(targetKey(holder))
  const position =
    move.bikePosition && bikeMountPositionLabel(move, carrier && layoutOf(schema, carrier), language, schema)
  const destination = position ? `${name} · ${position}` : name
  const reason = move.positionReason
  const bikeMove = reason === 'precision' || reason === 'pair' || reason === 'transfer'
  return t(bikeMove ? `workshop.bike.moves.${reason}` : 'workshop.changes.preview.moveTo', { part, destination })
}

/** The receipt a cost operation registers, if it registers one. */
function receiptOf(op: WorkshopOperation) {
  const cost = op.kind === 'cost' ? op.data?.cost : undefined
  if (!cost || typeof cost !== 'object' || !('receipt' in cost)) return undefined
  const receipt = cost.receipt
  return receipt && typeof receipt === 'object' && 'id' in receipt && typeof receipt.id === 'string'
    ? receipt.id
    : undefined
}

const serviceKinds: Partial<Record<NonNullable<ReturnType<typeof serviceKind>>, string>> = {
  task: 'maintenanceTask',
  series: 'measurementSeries',
  point: 'measurementPoint',
}

/** Kind label key of an operation; tasks, readings and measurement series travel as service operations. */
function operationKind(op: WorkshopOperation) {
  if (receiptOf(op)) return 'receipt'
  const service = serviceKind(op)
  if (service === 'removed') return 'serviceRemoved'
  return (service && serviceKinds[service]) ?? op.kind
}

/** Issues about one recorded entry. */
const entryIssues = new Set(['dependentOperation', 'mergeStatusHistory', 'mergeAssembly'])

/**
 * The recorded entry an issue names, e.g. "Mounting change · 3 May 2026, 10:00", when the server tells its kind and
 * time.
 */
function dependentEntry(issue: WorkshopIssue, zone: string, language: string, t: TFunction) {
  if (!entryIssues.has(issue.code)) return undefined
  const { kind, at } = issue.parameters ?? {}
  const label = typeof kind === 'string' ? t(operationKindLabel(kind)) : ''
  const time = typeof at === 'string' && Number.isFinite(Date.parse(at)) ? formatChangeInstant(at, language, zone) : ''
  return label || time ? [label, time].filter(Boolean).join(' · ') : undefined
}

function Issue({
  issue,
  target,
  targetLabel,
  zone,
  titles,
}: {
  issue: WorkshopIssue
  target: string
  targetLabel: (target: WorkshopTarget) => string | undefined
  zone: string
  titles: WorkshopPreview['activityTitles']
}) {
  const { t, i18n } = useTranslation()
  const mounting = issue.code.startsWith('mount')
    ? collidingMounting(issue, targetLabel, zone, i18n.language, t)
    : undefined
  const entry = mounting
    ? [(mounting.other || !mounting.place) && mounting.name, mounting.place, mounting.period]
        .filter(Boolean)
        .join(' · ')
    : dependentEntry(issue, zone, i18n.language, t)
  const blocked = issue.severity === 'blocking'
  const color = blocked
    ? 'border-rose-200 bg-rose-50 text-rose-800 dark:border-rose-800 dark:bg-rose-950/30 dark:text-rose-200'
    : 'border-amber-200 bg-amber-50 text-amber-800 dark:border-amber-800 dark:bg-amber-950/30 dark:text-amber-200'
  const { name, activityId, activityIds, id, conflict, speeds, driveSpeeds, field, metric, openingAt } =
    issue.parameters ?? {}
  const affected = Array.isArray(activityIds) ? activityIds.filter((id): id is string => typeof id === 'string') : []
  const counter = counterMetrics.find(value => value === metric)
  const linkedActivity =
    typeof activityId === 'string'
      ? activityId
      : (issue.code === 'conversionProcessing' || issue.code === 'conversionPendingAssignment') &&
          typeof id === 'string'
        ? id
        : conflict &&
            typeof conflict === 'object' &&
            'activityId' in conflict &&
            typeof conflict.activityId === 'string'
          ? conflict.activityId
          : undefined
  const outdated = issue.code.startsWith('conversionStale') || issue.code === 'conversionInvalidEventChoice'
  const code = outdated ? 'conversionEvidenceChanged' : issue.code

  return (
    <li className={`space-y-1 rounded-lg border px-3 py-2 text-sm ${color}`}>
      <p className="font-medium">
        {t(blocked ? 'workshop.changes.preview.blocked' : 'workshop.changes.preview.warning')} · {target}
      </p>
      <IssueSummary issue={issue} code={code} targetLabel={targetLabel} zone={zone} />
      {typeof speeds === 'number' && typeof driveSpeeds === 'number' && issue.code === 'incompatibleSpeed' && (
        <p>{t('workshop.changes.preview.speedMismatch', { speeds, drive: driveSpeeds })}</p>
      )}
      {typeof name === 'string' && <p>{name}</p>}
      {typeof field === 'string' && <FieldName field={field} />}
      {entry && <p>{t('workshop.changes.preview.dependentEntry', { entry })}</p>}
      {issue.code === 'mergeOpeningCoverage' && counter && typeof openingAt === 'string' && (
        <p>
          {t(usageMetricLabels[counter])} ·{' '}
          {formatChangeInstant(openingAt, i18n.language, zone, { dayAtMidnight: true })}
        </p>
      )}
      {mounting && issue.code === 'mountChanges' ? (
        <p>
          {mounting.none
            ? mounting.resumes
              ? t('workshop.changes.preview.changedFrom', { at: mounting.resumes })
              : t('workshop.changes.preview.changedNone')
            : !mounting.until
              ? t('workshop.changes.preview.changedOpen')
              : mounting.resumes
                ? t('workshop.changes.preview.changedGap', { until: mounting.until, at: mounting.resumes })
                : t('workshop.changes.preview.changedUntil', { at: mounting.until })}
        </p>
      ) : (
        mounting?.until && <p>{t('workshop.changes.preview.mountedUntil', { at: mounting.until })}</p>
      )}
      {linkedActivity && <ActivityLink activityId={linkedActivity} title={titles?.[linkedActivity]} />}
      {!!affected.length && (
        <ul className="space-y-1">
          {[...new Set(affected)].map(id => (
            <li key={id}>
              <ActivityLink activityId={id} title={titles?.[id]} />
            </li>
          ))}
        </ul>
      )}
    </li>
  )
}

function IssueSummary({
  issue,
  code,
  targetLabel,
  zone,
}: {
  issue: WorkshopIssue
  code: string
  targetLabel: (target: WorkshopTarget) => string | undefined
  zone: string
}) {
  const { t, i18n } = useTranslation()
  const bikeCode = bikeIssueCode(code)
  if (!bikeCode) return <p>{t([`workshop.changes.issues.${code}`, 'workshop.changes.issues.other'])}</p>
  const bike = previewBikeIssue(issue, targetLabel, zone, i18n.language, t)
  const partAt = (name: string, where?: string) => (where ? t('workshop.bike.partAt', { name, where }) : name)
  return (
    <>
      <p>{bike.singleArm ? t('workshop.bike.singleArm') : t(`workshop.bike.issues.${bikeCode}`)}</p>
      {bike.where && <p>{partAt(bike.name, bike.where)}</p>}
      {bike.outgoing && <p>{t('workshop.bike.outgoingCarrier', { name: bike.outgoing })}</p>}
      {bike.incoming && <p>{t('workshop.bike.incomingCarrier', { name: bike.incoming })}</p>}
      {bike.equipped && <p>{t('workshop.bike.alreadyMounted', { names: bike.equipped })}</p>}
      {bike.retiring && <p>{t('workshop.bike.retiringCarrier', { name: bike.retiring })}</p>}
      {bike.other && <p>{partAt(bike.other, bike.otherWhere)}</p>}
      {bike.position && <p>{t('workshop.bike.affectedPosition', { name: bike.position })}</p>}
      {bike.period && <p>{bike.period}</p>}
    </>
  )
}

/** The catalog field an issue is about. */
function FieldName({ field }: { field: string }) {
  const { i18n } = useTranslation()
  const attribute = useGearSchema().attributes.find(item => item.key === field)
  return attribute && <p>{gearSchemaLabel(attribute, supportedLanguageFrom(i18n.language))}</p>
}

function ActivityLink({ activityId, title }: { activityId: string; title?: string }) {
  const { t } = useTranslation()
  return (
    <a
      href={partActivityHref(activityId)}
      target="_blank"
      rel="noreferrer"
      className="break-all text-accent-DEFAULT underline focus-visible:outline-2 focus-visible:outline-accent-DEFAULT"
    >
      {title ?? t('workshop.review.openActivity')}
    </a>
  )
}

function Impact({
  impact,
  target,
  titles,
}: {
  impact: WorkshopImpact
  target: string
  titles: WorkshopPreview['activityTitles']
}) {
  const { t } = useTranslation()
  const units = useUnitFormatters()
  const [activitiesOpen, setActivitiesOpen] = useState(false)
  const metrics = counterMetrics.filter(metric => impact.before[metric] || impact.after[metric])
  return (
    <div className="space-y-2">
      <h4 className="text-sm font-medium">{target}</h4>
      {!!metrics.length && (
        <table className="w-full table-fixed text-start text-sm">
          <caption className="sr-only">{target}</caption>
          <thead className="text-neutral-600 dark:text-neutral-400">
            <tr>
              <th className="w-2/5 text-start font-medium" scope="col">
                {t('workshop.changes.preview.metric')}
              </th>
              <th className="text-end font-medium" scope="col">
                {t('workshop.changes.preview.before')}
              </th>
              <th className="text-end font-medium" scope="col">
                {t('workshop.changes.preview.after')}
              </th>
            </tr>
          </thead>
          <tbody>
            {metrics.map(metric => (
              <tr key={metric} className="border-t border-neutral-200 dark:border-neutral-800">
                <th scope="row" className="break-words py-1 pe-1 text-start font-normal">
                  {t(usageMetricLabels[metric])}
                </th>
                <td className="break-words py-1 text-end">{formatWorkshopTotal(metric, impact.before, units)}</td>
                <td className="break-words py-1 text-end">{formatWorkshopTotal(metric, impact.after, units)}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      {!!impact.activities?.length && (
        <details className="text-sm" onToggle={event => setActivitiesOpen(event.currentTarget.open)}>
          <summary
            tabIndex={0}
            className="cursor-pointer rounded focus-visible:outline-2 focus-visible:outline-accent-DEFAULT"
          >
            {t('workshop.changes.preview.affectedActivities', { count: impact.activities.length })}
          </summary>
          {activitiesOpen && (
            <ul className="mt-1 space-y-1 ps-4">
              {impact.activities.map(activityId => (
                <li key={activityId}>
                  <ActivityLink activityId={activityId} title={titles?.[activityId]} />
                </li>
              ))}
            </ul>
          )}
        </details>
      )}
    </div>
  )
}
