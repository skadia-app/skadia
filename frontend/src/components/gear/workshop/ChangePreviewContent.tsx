import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import type { WorkshopImpact, WorkshopOperation, WorkshopPreview, WorkshopTarget } from '@/api/workshop'
import { counterMetrics, usageMetricLabels } from '@/lib/gearUsageMetrics'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { compareChangeInstants } from './changeTimeValue'
import { formatChangeInstant } from './dates'
import { formatWorkshopTotal } from './format'
import { BalanceFacts } from './history/BalanceFacts'
import { ServiceFacts } from './history/HistoryFacts'
import { serviceKind, servicePayload } from './history/historyModel'
import { previewLabel } from './previewNames'
import { targetKey } from './rows'
import { partActivityHref, operationKindLabel, statusLabel, targetKindLabel } from './partPresentation'

interface PreviewContentProps {
  preview: WorkshopPreview
  zone: string
  targetLabel?: (target: WorkshopTarget) => string | undefined
}

export function ChangePreviewContent({ preview, zone, targetLabel }: PreviewContentProps) {
  const { t, i18n } = useTranslation()
  const volume = new Intl.NumberFormat(i18n.language, { maximumSignificantDigits: 12 })
  const impacts = preview.impact ?? []
  const operations = [...(preview.operations ?? [])].sort(
    (a, b) => compareChangeInstants(a.at, b.at) || a.order - b.order,
  )
  // Equipment and parts created in this preview are not known to the page yet; their create carries the name.
  const created = new Map<string, string>()
  for (const op of operations) {
    const name = op.data?.identity?.name
    if (op.kind === 'create' && name && op.target?.id) created.set(targetKey(op.target), name)
  }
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
  const resolveTarget = (target: WorkshopTarget) =>
    label(target) ?? created.get(targetKey(target)) ?? t(targetKindLabel(target.kind))

  return (
    <>
      {!!shownOperations.length && (
        <section>
          <h3 className="mb-1 text-sm font-medium">{t('workshop.changes.preview.operations')}</h3>
          <ol className="divide-y divide-neutral-200 border-y border-neutral-200 dark:divide-neutral-800 dark:border-neutral-800">
            {shownOperations.map(op => {
              const anchor = op.data?.anchor
              // A cancellation says what it takes back; it has no content of its own.
              const recorded = op.kind === 'cancel' && op.supersedes ? preview.superseded?.[op.supersedes] : undefined
              const content = recorded ?? op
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
                                value: volume.format(action.volume),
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
                        const destination = move.parentId
                          ? resolveTarget({ kind: 'part', id: move.parentId })
                          : move.gearId && resolveTarget({ kind: 'gear', id: move.gearId })
                        return (
                          <li key={move.partId}>
                            {destination
                              ? t('workshop.changes.preview.moveTo', { part, destination })
                              : t('workshop.changes.preview.removeFrom', { part })}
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
