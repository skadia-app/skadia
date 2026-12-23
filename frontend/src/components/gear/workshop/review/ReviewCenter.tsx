import { useState } from 'react'
import { createPortal } from 'react-dom'
import { useTranslation } from 'react-i18next'
import {
  useWorkshopPages,
  type WorkshopIssue,
  type WorkshopLegacyConflict,
  type WorkshopTarget,
  type WorkshopRow,
} from '@/api/workshop'
import { WORKSHOP_PAGE_LIMIT } from '@/api/workshopGuard'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { useGearSchema } from '@/lib/gearSchema'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { anchorDrifts } from '../activityAnchors'
import { recordedTypeLabel, statusLabel } from '../partPresentation'
import { linkClass, secondaryClass } from '../controls'
import { partDate } from '../dates'
import { usageMetricLabels } from '@/lib/gearUsageMetrics'
import { confirmed } from '../rows'
import { ActivityName } from './ActivityName'
import { ConversionEditor } from './ConversionEditor'
import { MountingEditor } from './MountingEditor'
import { awaitsType, ProposalEditor } from './ProposalEditor'
import { ProposalGroups } from './ProposalGroups'
import { ReviewFactEditor, type ReviewFact } from './ReviewFactEditor'
import { legacyActionLabel, legacyGroups, legacyPointLink } from './legacyPoints'
import { reviewChange } from './reviewModel'
import { RestoreNotices } from './RestoreNotices'
import { RotationPoint } from './RotationPoint'
import { TakeoverReport } from './TakeoverReport'
import type { ReviewCenterProps, ReviewLinks } from './reviewTypes'
import { LoadFailed, Loading, LoadMore } from '../readState'
import { useAllPages } from '../useRecords'

const emptyInventory: readonly WorkshopRow[] = []

export function ReviewCenter({ view, inventory, onReview, moreCases, onChangeZone, ...links }: ReviewCenterProps) {
  const { t, i18n } = useTranslation()
  const schema = useGearSchema()
  const language = supportedLanguageFrom(i18n.language)
  const units = useUnitFormatters()
  // A page that already loads the complete inventory passes it in; the center
  // then reads only the head of the view for its counts and does not page again.
  const paging = inventory === undefined
  // Its editors offer the positions of the recorded layouts, which only the detailed rows carry.
  const items = useWorkshopPages(
    paging
      ? { view: 'inventory', section: 'items', detail: true, limit: WORKSHOP_PAGE_LIMIT }
      : { view: 'inventory', section: 'items', limit: 1 },
  )
  const live = items.data?.pages[0] ?? view
  const hasProposals = !!live?.counts.proposals
  const hasConflicts = !!live?.counts.conflicts
  const hasLegacy = !!live?.counts.legacyConflicts
  const proposals = useWorkshopPages({ view: 'inventory', section: 'proposals', limit: 200 }, hasProposals)
  const conflicts = useWorkshopPages({ view: 'inventory', section: 'conflicts' }, hasConflicts)
  const legacy = useWorkshopPages({ view: 'inventory', section: 'legacyConflicts' }, hasLegacy)
  const [conversion, setConversion] = useState<WorkshopRow>()
  const [fact, setFact] = useState<ReviewFact>()
  const [mounting, setMounting] = useState<WorkshopRow>()
  const [untyped, setUntyped] = useState<WorkshopRow>()
  const workshopZone = live?.zone ?? 'UTC'
  const active = live?.activated === true
  const rows = new Map(
    [
      ...(view?.items ?? []),
      ...(items.data?.pages.flatMap(page => page.items) ?? []),
      ...(inventory ?? emptyInventory),
    ].map((row: WorkshopRow) => [row.target.id, row]),
  )
  const gearReview = [...rows.values()].filter(
    row => !!row.classification && row.target.kind === 'gear' && confirmed(row),
  )
  const documents = [...rows.values()].filter(row => row.review === 'pending_review' && !awaitsType(row))
  const imports = [...rows.values()].filter(awaitsType)
  const proposalsList = hasProposals ? (proposals.data?.pages.flatMap(page => page.proposals ?? []) ?? []) : []
  const conflictsList = hasConflicts ? (conflicts.data?.pages.flatMap(page => page.conflicts) ?? []) : []
  const legacyList = hasLegacy ? (legacy.data?.pages.flatMap(page => page.legacyConflicts) ?? []) : []
  const anchors = live?.anchorIssues ?? []
  const restores = live?.restoreNotices ?? view?.restoreNotices ?? []
  // The center is shown only for accounts kept in the workshop; actions wait until its view has loaded.
  const guarded = !active
  const date = (value: string) => partDate(value, workshopZone, units.options.locale, true)
  const name = (id: string, kind: string) =>
    rows.get(id)?.name ?? t(kind === 'part' ? 'workshop.parts.unnamedPart' : 'workshop.review.gear')
  /** The equipment a target belongs to: itself, or the equipment the part is mounted on. */
  const gearOf = (target: WorkshopLegacyConflict['target']) => {
    if (target.kind === 'gear') return target.id
    if (target.kind !== 'part') return undefined
    const row = rows.get(target.id)
    return row?.today.gearId ?? row?.at.gearId ?? row?.today.presumedGearId
  }
  /** Names a target with the equipment it belongs to, e.g. "Rear tyre · Trail bike". */
  const placeLabel = (target: WorkshopLegacyConflict['target']) => {
    if (target.kind !== 'gear' && target.kind !== 'part') return undefined
    const gearId = target.kind === 'part' ? gearOf(target) : undefined
    return [name(target.id, target.kind), gearId && name(gearId, 'gear')].filter(Boolean).join(' · ')
  }

  useAllPages(items, paging)
  // A period is confirmed as a whole, with totals over every proposal in it.
  useAllPages(proposals, hasProposals)

  function approveDocument(row: WorkshopRow) {
    onReview([reviewChange('approve', row.target, { identity: { typeKey: row.typeKey, approveProposal: true } })])
  }
  /** The step that settles a point, here or on the page that holds it; undefined where only the item itself helps. */
  function settle(issue: WorkshopLegacyConflict) {
    const { target, metric, action } = issue
    if (action === 'status' || action === 'opening')
      return () => setFact({ target, mode: action as ReviewFact['mode'], metric })
    if (action === 'mount') {
      const row = target.kind === 'part' ? rows.get(target.id) : undefined
      return row && !awaitsType(row) ? () => setMounting(row) : undefined
    }
    const open = legacyPointLink(issue, gearOf(target), links)
    return open ?? (action === 'positions' ? () => openTarget(target, links) : undefined)
  }

  return (
    <section className="min-w-0 space-y-5" aria-label={t('workshop.review.title')}>
      <h2 className="text-lg font-semibold">{t('workshop.review.title')}</h2>
      {live?.takenOverAt && (
        <p className="text-sm text-neutral-600 dark:text-neutral-400">
          {t('workshop.review.takeover.completed', { date: date(live.takenOverAt), zone: workshopZone })}
          {onChangeZone && (
            <button type="button" className={`${linkClass} ml-3`} onClick={onChangeZone}>
              {t('workshop.review.takeover.changeZone')}
            </button>
          )}
        </p>
      )}
      {active && live?.takeover?.reconciliation && (
        <TakeoverReport
          record={live.takeover.reconciliation}
          open={live.counts.legacyConflicts}
          date={date}
          zone={workshopZone}
        />
      )}
      <RestoreNotices notices={restores} date={date} />
      {(items.isFetching ||
        (hasProposals && proposals.isPending) ||
        (hasConflicts && conflicts.isPending) ||
        (hasLegacy && legacy.isPending)) && <Loading text={t('workshop.review.loading')} />}
      {items.isError && <LoadFailed retryText={t('workshop.review.retry')} onRetry={items.refetch} />}
      {gearReview.length > 0 && (
        <ReviewList title={t('workshop.review.conversion.list')}>
          {gearReview.map(row => (
            <li className="flex flex-wrap items-center justify-between gap-2 py-2" key={row.target.id}>
              <div className="min-w-0">
                <p className="wrap-anywhere font-semibold">{row.name}</p>
                <p className="text-xs text-neutral-600 dark:text-neutral-400">
                  {t(`workshop.review.classification.${row.classification}`)} ·{' '}
                  {recordedTypeLabel(schema, row, language)}
                </p>
              </div>
              <div className="flex flex-wrap gap-2">
                {links.onGear && (
                  <button className={secondaryClass} type="button" onClick={() => links.onGear?.(row.target.id)}>
                    {t('workshop.review.openDetails')}
                  </button>
                )}
                <button
                  className={secondaryClass}
                  type="button"
                  disabled={guarded}
                  aria-label={t('workshop.review.conversion.reviewFor', { name: row.name })}
                  onClick={() => setConversion(row)}
                >
                  {t('workshop.review.conversion.review')}
                </button>
              </div>
            </li>
          ))}
        </ReviewList>
      )}
      {imports.length > 0 && (
        <ReviewList title={t('workshop.review.unproven.list')}>
          {imports.map(row => (
            <li className="flex flex-wrap items-center justify-between gap-2 py-2" key={row.target.id}>
              <div className="min-w-0 wrap-anywhere">
                <p className="font-semibold">{placeLabel(row.target)}</p>
                <p className="text-xs text-neutral-600 dark:text-neutral-400">
                  {t('workshop.review.unproven.unknownType', { text: row.typeKey })}
                </p>
              </div>
              <button type="button" className={secondaryClass} disabled={guarded} onClick={() => setUntyped(row)}>
                {t('workshop.review.unproven.chooseType')}
              </button>
            </li>
          ))}
        </ReviewList>
      )}
      {documents.length > 0 && (
        <ReviewList title={t('workshop.review.documents')}>
          {documents.map(row => (
            <li className="flex flex-wrap items-center justify-between gap-2 py-2" key={row.target.id}>
              <p className="wrap-anywhere">
                <strong>{row.name}</strong> · {recordedTypeLabel(schema, row, language)}
              </p>
              <div className="flex flex-wrap gap-2">
                <button
                  type="button"
                  className={secondaryClass}
                  disabled={guarded}
                  onClick={() => approveDocument(row)}
                >
                  {t('workshop.review.approveDocument')}
                </button>
                {links.onDocuments && (
                  <button type="button" className={secondaryClass} onClick={links.onDocuments}>
                    {t('workshop.review.openDocuments')}
                  </button>
                )}
              </div>
            </li>
          ))}
        </ReviewList>
      )}
      {(proposalsList.length > 0 || proposals.isError) && (
        <ReviewList title={t('workshop.review.proposals')}>
          <ProposalGroups
            proposals={proposalsList}
            zone={workshopZone}
            disabled={guarded}
            gearName={id => name(id, 'gear')}
            onActivity={links.onActivity}
            onStatus={proposal =>
              setFact({
                target: { kind: 'gear', id: proposal.gearId },
                mode: 'status',
                initialAt: proposal.startedAt,
                activityId: proposal.activityId,
              })
            }
            onReview={onReview}
          />
          <LoadReview state={proposals} />
        </ReviewList>
      )}
      {(conflictsList.length > 0 || conflicts.isError) && (
        <ReviewList title={t('workshop.review.assignmentConflicts')}>
          {conflictsList.map(conflict => (
            <li
              key={`${conflict.activityId}:${conflict.gearId}`}
              className="flex flex-wrap items-center justify-between gap-2 py-2"
            >
              <div>
                <ActivityName title={date(conflict.startedAt)} id={conflict.activityId} onActivity={links.onActivity} />
                <p className="text-xs text-neutral-600 dark:text-neutral-400">
                  {name(conflict.gearId, 'gear')} · {t(statusLabel(conflict.state))}
                </p>
              </div>
              <button
                type="button"
                className={secondaryClass}
                disabled={guarded}
                onClick={() =>
                  setFact({
                    target: { kind: 'gear', id: conflict.gearId },
                    mode: 'status',
                    initialAt: conflict.startedAt,
                  })
                }
              >
                {t('workshop.review.fact.status')}
              </button>
            </li>
          ))}
          <LoadReview state={conflicts} />
        </ReviewList>
      )}
      {(legacyList.length > 0 || anchors.length > 0 || legacy.isError) && (
        <ReviewList title={t('workshop.review.historyConflicts')}>
          {legacyGroups(legacyList, t).map(({ label, help, points }) => (
            <li key={label} className="space-y-1 py-2">
              <div>
                <p className="font-medium">
                  {label}
                  <span className="font-normal text-neutral-500 dark:text-neutral-400">
                    {` · ${t('workshop.review.legacyCount', { count: points.length })}`}
                  </span>
                </p>
                {help && <p className="text-xs text-neutral-600 dark:text-neutral-400">{help}</p>}
              </div>
              <ul className="divide-y divide-neutral-100 dark:divide-neutral-800">
                {points.map((issue, index) => (
                  <li
                    key={`${issue.target.id}:${issue.record.id}:${issue.metric ?? ''}:${index}`}
                    className="flex flex-wrap items-center justify-between gap-2 py-1.5"
                  >
                    {issue.subject === 'rotation' && issue.target.kind === 'gear' ? (
                      <RotationPoint
                        point={issue}
                        rows={rows}
                        rotations={live?.rotations ?? view?.rotations ?? []}
                        loading={paging && items.hasNextPage}
                        disabled={guarded}
                        onMount={setMounting}
                        onDetails={() => openTarget(issue.target, links)}
                        onReview={onReview}
                      />
                    ) : (
                      <>
                        <p className="min-w-0 wrap-anywhere text-sm">
                          {placeLabel(issue.target) ?? name(issue.target.id, issue.target.kind)}
                          {issue.metric && usageMetricLabels[issue.metric] && (
                            <span className="text-neutral-500 dark:text-neutral-400">{` · ${t(usageMetricLabels[issue.metric])}`}</span>
                          )}
                        </p>
                        <div className="flex flex-wrap gap-2">
                          <SettlePoint settle={settle(issue)} label={legacyActionLabel(issue, t)} disabled={guarded} />
                          {issue.action !== 'positions' && (
                            <button
                              type="button"
                              className={secondaryClass}
                              onClick={() => openTarget(issue.target, links)}
                            >
                              {t('workshop.review.openDetails')}
                            </button>
                          )}
                        </div>
                      </>
                    )}
                  </li>
                ))}
              </ul>
            </li>
          ))}
          {anchors.map(issue => (
            <AnchorRow key={issue.key} issue={issue} links={links} label={placeLabel(issue.target)} />
          ))}
          <LoadReview state={legacy} />
        </ReviewList>
      )}
      {active &&
        items.isSuccess &&
        (!hasProposals || proposals.isSuccess) &&
        (!hasConflicts || conflicts.isSuccess) &&
        (!hasLegacy || legacy.isSuccess) &&
        (!paging || !items.hasNextPage) &&
        !gearReview.length &&
        !documents.length &&
        !imports.length &&
        !proposalsList.length &&
        !conflictsList.length &&
        !legacyList.length &&
        !anchors.length &&
        !restores.length &&
        !moreCases && <p className="text-sm text-neutral-500 dark:text-neutral-400">{t('workshop.review.empty')}</p>}
      {conversion &&
        !guarded &&
        createPortal(
          <ConversionEditor
            source={conversion}
            inventory={[...rows.values()]}
            zone={workshopZone}
            onClose={() => setConversion(undefined)}
            onReview={onReview}
            onGear={links.onGear}
            onPart={links.onPart}
          />,
          document.body,
        )}
      {untyped &&
        !guarded &&
        createPortal(
          <ProposalEditor
            row={untyped}
            gearName={name(gearOf(untyped.target) ?? '', 'gear')}
            onClose={() => setUntyped(undefined)}
            onReview={onReview}
          />,
          document.body,
        )}
      {fact &&
        !guarded &&
        createPortal(
          <ReviewFactEditor
            fact={fact}
            row={rows.get(fact.target.id)}
            zone={workshopZone}
            onClose={() => setFact(undefined)}
            onReview={onReview}
          />,
          document.body,
        )}
      {mounting &&
        !guarded &&
        createPortal(
          <MountingEditor
            row={mounting}
            gearId={gearOf(mounting.target)}
            zone={workshopZone}
            inventory={[...rows.values()]}
            onClose={() => setMounting(undefined)}
            onReview={onReview}
          />,
          document.body,
        )}
    </section>
  )
}

function SettlePoint({ settle, label, disabled }: { settle?: () => void; label: string; disabled: boolean }) {
  return (
    settle && (
      <button type="button" className={secondaryClass} disabled={disabled} onClick={settle}>
        {label}
      </button>
    )
  )
}

function LoadReview({ state }: { state: ReturnType<typeof useWorkshopPages> }) {
  if (!state.isError && !state.hasNextPage) return null
  return (
    <li className="py-2">
      <LoadMore query={state} />
    </li>
  )
}

function ReviewList({ title, children }: { title: string; children: React.ReactNode }) {
  return (
    <section className="rounded-xl border border-neutral-200 p-4 dark:border-neutral-800">
      <h3 className="text-sm font-semibold">{title}</h3>
      <ul className="divide-y divide-neutral-200 text-sm dark:divide-neutral-800">{children}</ul>
    </section>
  )
}

function AnchorRow({ issue, links, label }: { issue: WorkshopIssue; links: ReviewLinks; label?: string }) {
  const { t } = useTranslation()
  const activity = typeof issue.parameters?.activityId === 'string' ? issue.parameters.activityId : undefined
  const operation = typeof issue.parameters?.operationId === 'string' ? issue.parameters.operationId : undefined
  const lost = anchorDrifts([issue]).some(drift => !drift.current)
  return (
    <li className="flex flex-wrap justify-between gap-2 py-2">
      <div className="min-w-0">
        {label && <p className="wrap-anywhere text-sm font-medium">{label}</p>}
        <p>{t(lost ? 'workshop.review.anchorLost' : 'workshop.review.anchorChanged')}</p>
      </div>
      <div className="flex flex-wrap gap-2">
        {activity && !lost && links.onActivity && (
          <button className={secondaryClass} type="button" onClick={() => links.onActivity?.(activity)}>
            {t('workshop.review.openActivity')}
          </button>
        )}
        {operation && links.onHistory && (issue.target.kind === 'gear' || issue.target.kind === 'part') && (
          <button
            className={secondaryClass}
            type="button"
            onClick={() => links.onHistory?.(issue.target.kind as 'gear' | 'part', issue.target.id, operation)}
          >
            {t('workshop.review.openHistory')}
          </button>
        )}
      </div>
    </li>
  )
}

function openTarget(target: WorkshopTarget, links: ReviewLinks) {
  if (target.kind === 'gear') links.onGear?.(target.id)
  else if (target.kind === 'part') links.onPart?.(target.id)
}

/** The totals an automatic takeover compared, read-only. */
